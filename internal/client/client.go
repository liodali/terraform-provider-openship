// Package client is a small typed REST client for the Openship public API.
//
// It speaks the exact wire contract the TypeScript SDK
// (packages/sdk in the openship repository) speaks, so request/response drift
// is caught by the fixture tests in this package, never by users. The provider
// must never shell out to any CLI or import server internals: everything goes
// through these HTTP calls, mirroring docs/opentofu-provider-phase1-findings.md.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrNotFound is returned when the API answers 404 for a resource lookup.
// OpenTofu refresh treats it as "removed from the server", never as an
// authorization failure (permission problems are APIError with 401/403).
var ErrNotFound = errors.New("openship: resource not found")

// APIError carries the API's diagnostic surface: status, machine-readable
// code (e.g. DEPLOYMENT_IN_PROGRESS), message, and the X-Request-ID the
// server echoed for support.
type APIError struct {
	Status    int    `json:"-"`
	Code      string `json:"code,omitempty"`
	Message   string `json:"message,omitempty"`
	RequestID string `json:"-"`
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("openship api: %s (%s, status %d)", e.Message, e.Code, e.Status)
	}
	return fmt.Sprintf("openship api: %s (status %d)", e.Message, e.Status)
}

// IsCode reports whether the error carries the given API error code
// (e.g. "DEPLOYMENT_IN_PROGRESS").
func IsCode(err error, code string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == code
}

// Client calls one Openship instance with one scoped bearer credential.
// The zero value is not usable; use New.
type Client struct {
	base           string // endpoint including the /api suffix
	token          string
	organizationID string
	http           *http.Client
}

// New normalizes the instance endpoint (an optional trailing /api is fine)
// and returns a client. Redirects are refused entirely, mirroring the SDK:
// credentials must never cross origins (plan §6 authentication rules).
func New(endpoint, token, organizationID string) (*Client, error) {
	if endpoint == "" {
		return nil, errors.New("openship: endpoint is required")
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("openship: invalid endpoint: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New("openship: endpoint must be an http(s) URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("openship: endpoint must not contain credentials, query, or fragment")
	}
	base := strings.TrimRight(parsed.String(), "/")
	base = strings.TrimSuffix(base, "/api")

	return &Client{
		base:           base + "/api",
		token:          token,
		organizationID: organizationID,
		http: &http.Client{
			Timeout: 60 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return errors.New("openship: refusing to follow a redirect (credentials must not cross origins)")
			},
		},
	}, nil
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("openship: encode request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}

	request, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return fmt.Errorf("openship: build request: %w", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.organizationID != "" {
		// Fixed tenant scope, identical to the TypeScript SDK's contract
		// (X-Organization-Id + X-Openship-Scope: fixed, validated against
		// GET /api/health sdk.fixedOrganizationScope).
		request.Header.Set("X-Organization-Id", c.organizationID)
		request.Header.Set("X-Openship-Scope", "fixed")
	}

	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("openship: request %s %s: %w", method, path, err)
	}
	defer response.Body.Close()

	payload, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("openship: read response: %w", err)
	}

	if response.StatusCode >= 300 {
		apiErr := &APIError{
			Status:    response.StatusCode,
			Message:   strings.TrimSpace(string(payload)),
			RequestID: response.Header.Get("X-Request-ID"),
		}
		var decoded struct {
			Error   string `json:"error"`
			Message string `json:"message"`
			Code    string `json:"code"`
		}
		if json.Unmarshal(payload, &decoded) == nil {
			switch {
			case decoded.Error != "":
				apiErr.Message = decoded.Error
			case decoded.Message != "":
				apiErr.Message = decoded.Message
			}
			apiErr.Code = decoded.Code
		}
		if response.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w: %s: %s", ErrNotFound, path, apiErr.Message)
		}
		return apiErr
	}

	if out != nil {
		if err := json.Unmarshal(payload, out); err != nil {
			return fmt.Errorf("openship: decode response from %s %s: %w", method, path, err)
		}
	}
	return nil
}

// envelope mirrors the API's { data: ... } response wrapping.
type envelope[T any] struct {
	Data T `json:"data"`
}

// ─── Health ──────────────────────────────────────────────────────────────────

// HealthResult is the subset of GET /health the provider validates
// (organization-scope support) before running operations.
type HealthResult struct {
	SDK struct {
		Protocol               int  `json:"protocol"`
		FixedOrganizationScope bool `json:"fixedOrganizationScope"`
	} `json:"sdk"`
}

// Health fetches the instance health document.
func (c *Client) Health(ctx context.Context) (*HealthResult, error) {
	var result HealthResult
	if err := c.do(ctx, http.MethodGet, "/health", nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ─── Servers ─────────────────────────────────────────────────────────────────

// Server is the subset of the server contract the provider consumes
// (a lookup target only — servers are never managed by this provider).
type Server struct {
	ID        string  `json:"id"`
	Name      *string `json:"name"`
	IsLocal   bool    `json:"isLocal"`
	SSHHost   *string `json:"sshHost"`
	CreatedAt string  `json:"createdAt"`
}

// GetServer resolves one server by its stable ID, scoped to the organization.
// Servers are a system resource: they live under /system/servers, not
// /servers (which does not exist and answers 404). Unlike most routes, this
// one returns the server record bare — there is no {data: …} envelope.
func (c *Client) GetServer(ctx context.Context, id string) (*Server, error) {
	var server Server
	if err := c.do(ctx, http.MethodGet, "/system/servers/"+url.PathEscape(id), nil, &server); err != nil {
		return nil, err
	}
	return &server, nil
}

// ─── Projects ────────────────────────────────────────────────────────────────

// EnsureProjectBody is the create/update payload for POST /projects/ensure.
//
// DELIBERATELY has no `services` field: EnsureProjectBody.services is a
// whole-set replace ("services not listed are removed") and this provider
// converges services one at a time. See findings §1 and §8 rule 1.
type EnsureProjectBody struct {
	Name     string `json:"name"`
	ServerID string `json:"serverId,omitempty"`
	Slug     string `json:"slug,omitempty"`
}

// EnsureProjectResult is the POST /projects/ensure response: idempotent
// upsert keyed by explicit projectId or org-scoped slugified name.
type EnsureProjectResult struct {
	Success   bool   `json:"success"`
	ProjectID string `json:"project_id"`
	Created   bool   `json:"created"`
}

// EnsureProject creates the project once and returns the SAME project on
// retried calls (blocking question 4: the idempotent create path).
func (c *Client) EnsureProject(ctx context.Context, body EnsureProjectBody) (*EnsureProjectResult, error) {
	var result EnsureProjectResult
	if err := c.do(ctx, http.MethodPost, "/projects/ensure", body, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Project is the subset of the project contract the provider owns.
// serverId is create-only upstream: PATCH cannot retarget a project, so the
// resource marks it immutable (RequiresReplace) rather than silently failing.
type Project struct {
	ID                 string  `json:"id"`
	OrganizationID     string  `json:"organizationId"`
	Name               string  `json:"name"`
	Slug               string  `json:"slug"`
	CreatedAt          string  `json:"createdAt"`
	UpdatedAt          string  `json:"updatedAt"`
	ServerID           *string `json:"serverId"`
	ActiveDeploymentID *string `json:"activeDeploymentId"`
	DeletionInProgress bool    `json:"deletionInProgress"`
}

// GetProject reads one project. 404 maps to ErrNotFound.
func (c *Client) GetProject(ctx context.Context, id string) (*Project, error) {
	var wrapped envelope[Project]
	if err := c.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(id), nil, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Data, nil
}

// UpdateProjectBody is the generic project PATCH. It deliberately omits
// serverId (create-only upstream; a target change is a deploy operation) and
// every other field the provider does not own. PATCH merges per field:
// only fields OpenTofu owns are ever sent.
type UpdateProjectBody struct {
	Name *string `json:"name,omitempty"`
	Slug *string `json:"slug,omitempty"`
}

// UpdateProject patches only OpenTofu-owned fields (findings §4: never a
// broad replacement payload).
func (c *Client) UpdateProject(ctx context.Context, id string, body UpdateProjectBody) (*Project, error) {
	var wrapped envelope[Project]
	if err := c.do(ctx, http.MethodPatch, "/projects/"+url.PathEscape(id), body, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Data, nil
}

// RemoveProjectResult is the DELETE /projects/:id response.
type RemoveProjectResult struct {
	OK      bool         `json:"ok"`
	Message string       `json:"message"`
	Steps   []RemoveStep `json:"steps"`
}

// RemoveStep is one teardown step the server performed or refused.
type RemoveStep struct {
	Step    string `json:"step"`
	Status  string `json:"status,omitempty"`
	Details string `json:"details,omitempty"`
}

// DeleteProject removes the project with default options: volumes are
// PRESERVED unless the API is explicitly asked to wipe them — this provider
// never sends wipeVolumes (plan §7 delete rules).
func (c *Client) DeleteProject(ctx context.Context, id string) (*RemoveProjectResult, error) {
	var result RemoveProjectResult
	if err := c.do(ctx, http.MethodDelete, "/projects/"+url.PathEscape(id), nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ─── Services ────────────────────────────────────────────────────────────────

// ListProjectServices returns the project's service rows (full contract
// shape, so Create can detect a name collision from the same read the
// dashboard uses). The project Delete pre-check uses it to refuse destroying
// a project that still has services OpenTofu does not manage (findings Q6).
func (c *Client) ListProjectServices(ctx context.Context, projectID string) ([]Service, error) {
	var wrapped struct {
		Services []Service `json:"services"`
	}
	if err := c.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(projectID)+"/services", nil, &wrapped); err != nil {
		return nil, err
	}
	return wrapped.Services, nil
}

// ─── Services ────────────────────────────────────────────────────────────────

// Service is the subset of the service contract this provider owns. Both
// compose services and monorepo sub-apps share this row (discriminated by
// kind); an image-backed OpenTofu service is a compose-kind row whose image
// is the deployable artifact.
type Service struct {
	ID          string            `json:"id"`
	ProjectID   string            `json:"projectId"`
	Kind        string            `json:"kind"`
	Name        string            `json:"name"`
	Image       *string           `json:"image"`
	Ports       []*string         `json:"ports"`
	Command     *string           `json:"command"`
	CommandArgv []*string         `json:"commandArgv"`
	Environment map[string]string `json:"environment"`
	Enabled     bool              `json:"enabled"`
	Advanced    map[string]any    `json:"advanced"`
	// Routing as stored. Read for comparison only: the provider owns the
	// domain while custom_domain is configured and never adopts one set
	// elsewhere.
	Exposed      bool    `json:"exposed"`
	ExposedPort  *string `json:"exposedPort"`
	CustomDomain *string `json:"customDomain"`
	DomainType   *string `json:"domainType"`
	// The route set as stored (the scalar fields above are its primary,
	// projected by the API). Read verbatim so a clear can write the set
	// back minus the provider's own route, preserving routes configured
	// elsewhere.
	PublicEndpoints json.RawMessage `json:"publicEndpoints"`
	Volumes         []*string       `json:"volumes"`
}

// CreateServiceBody is the POST /projects/:projectId/services payload.
// Only fields the provider owns are ever sent (additionalProperties: false
// upstream rejects the rest). exposed is true exactly when the configuration
// declares a custom_domain; the routing fields are sent only in that case.
type CreateServiceBody struct {
	Name         string            `json:"name"`
	Image        string            `json:"image"`
	Ports        []string          `json:"ports,omitempty"`
	Command      *string           `json:"command,omitempty"`
	CommandArgv  []string          `json:"commandArgv,omitempty"`
	Environment  map[string]string `json:"environment,omitempty"`
	Advanced     map[string]any    `json:"advanced,omitempty"`
	Volumes      []string          `json:"volumes,omitempty"`
	Exposed      bool              `json:"exposed"`
	DomainType   string            `json:"domainType,omitempty"`
	CustomDomain *string           `json:"customDomain,omitempty"`
	ExposedPort  *string           `json:"exposedPort,omitempty"`
}

// serviceEnvelope mirrors the service routes' { service: ... } response
// wrapping (unlike projects/servers, which wrap in data).
type serviceEnvelope struct {
	Service Service `json:"service"`
}

// CreateService persists a service row. It never deploys by itself
// (findings Q2: config writes never deploy).
func (c *Client) CreateService(ctx context.Context, projectID string, body CreateServiceBody) (*Service, error) {
	var wrapped serviceEnvelope
	if err := c.do(ctx, http.MethodPost, "/projects/"+url.PathEscape(projectID)+"/services", body, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Service, nil
}

// GetService reads one service row. 404 maps to ErrNotFound.
func (c *Client) GetService(ctx context.Context, projectID, id string) (*Service, error) {
	var wrapped serviceEnvelope
	path := "/projects/" + url.PathEscape(projectID) + "/services/" + url.PathEscape(id)
	if err := c.do(ctx, http.MethodGet, path, nil, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Service, nil
}

// StringList is an optional list on an update payload. nil leaves the stored
// value alone; anything else replaces it — including by an empty list.
//
// An ordinary slice with omitempty cannot express that second case: an empty
// slice is omitted exactly like an absent one, so "clear it" never reached the
// API. Build one with StringListOf.
type StringList *[]string

// StringListOf returns a StringList that replaces the stored list with a copy
// of values. values may be empty: the result is never nil, and always encodes
// as a JSON array — an empty one for an empty input, never null.
func StringListOf(values []string) StringList {
	replacement := make([]string, 0, len(values))
	replacement = append(replacement, values...)
	return &replacement
}

// UpdateServiceBody is the PATCH /services/:sid payload — every field
// optional, merged per field upstream. environment is special: MERGED onto
// the stored map (a key mapped to null removes exactly that key), so the
// provider can delete only the keys it owns (findings Q6/§4).
type UpdateServiceBody struct {
	Name        *string            `json:"name,omitempty"`
	Image       *string            `json:"image,omitempty"`
	Ports       StringList         `json:"ports,omitempty"`
	Command     *string            `json:"command,omitempty"`
	CommandArgv StringList         `json:"commandArgv,omitempty"`
	Environment map[string]*string `json:"environment,omitempty"`
	Advanced    map[string]any     `json:"advanced,omitempty"`
	Volumes     StringList         `json:"volumes,omitempty"`
	// Routing, sent only when the configuration changes the service's domain.
	// On this endpoint absent means "keep" and JSON null means "clear", which
	// an ordinary pointer with omitempty cannot express; an empty RawMessage
	// is omitted and a non-empty one is sent verbatim.
	Exposed      json.RawMessage `json:"exposed,omitempty"`
	DomainType   json.RawMessage `json:"domainType,omitempty"`
	CustomDomain json.RawMessage `json:"customDomain,omitempty"`
	ExposedPort  json.RawMessage `json:"exposedPort,omitempty"`
	// The route set. An explicit array wins outright upstream and is the
	// one write that removes a route without declaring a replacement (a
	// scalar clear is refused: every named route must carry a hostname).
	PublicEndpoints json.RawMessage `json:"publicEndpoints,omitempty"`
}

// UpdateService patches only OpenTofu-owned fields. A list the configuration
// sets is always sent, empty or not: an empty list clears it upstream, which
// is why these fields are StringLists rather than plain slices.
func (c *Client) UpdateService(ctx context.Context, projectID, id string, body UpdateServiceBody) (*Service, error) {
	var wrapped serviceEnvelope
	path := "/projects/" + url.PathEscape(projectID) + "/services/" + url.PathEscape(id)
	if err := c.do(ctx, http.MethodPatch, path, body, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Service, nil
}

// DeleteService removes the service. Upstream tears down the service's
// container, image artifact, and routes; persistent volumes are NOT removed
// (findings Q6). It refuses while a project deletion holds the fence.
func (c *Client) DeleteService(ctx context.Context, projectID, id string) error {
	path := "/projects/" + url.PathEscape(projectID) + "/services/" + url.PathEscape(id)
	return c.do(ctx, http.MethodDelete, path, nil, nil)
}

// ─── Domains ────────────────────────────────────────────────────────────────

// Domain is the subset of the domain contract the provider observes for a
// service's custom domain.
type Domain struct {
	ID              string  `json:"id"`
	ProjectID       *string `json:"projectId"`
	ServiceID       *string `json:"serviceId"`
	Hostname        string  `json:"hostname"`
	Status          string  `json:"status"`
	Verified        bool    `json:"verified"`
	LastVerifyError *string `json:"lastVerifyError"`
	SSLStatus       string  `json:"sslStatus"`
	SSLIssuer       *string `json:"sslIssuer"`
	SSLExpiresAt    *string `json:"sslExpiresAt"`
}

// DomainVerification is the result of POST /domains/:id/verify.
type DomainVerification struct {
	Verified  bool   `json:"verified"`
	SSLStatus string `json:"sslStatus"`
	Message   string `json:"message"`
}

// ListProjectDomains returns the project's domain rows.
func (c *Client) ListProjectDomains(ctx context.Context, projectID string) ([]Domain, error) {
	var wrapped envelope[[]Domain]
	path := "/domains?projectId=" + url.QueryEscape(projectID)
	if err := c.do(ctx, http.MethodGet, path, nil, &wrapped); err != nil {
		return nil, err
	}
	return wrapped.Data, nil
}

// VerifyDomain asks the platform to verify a domain: it checks that the
// hostname resolves to this server and requests a certificate. The call is
// synchronous and slow — tens of seconds when it succeeds.
func (c *Client) VerifyDomain(ctx context.Context, domainID string) (*DomainVerification, error) {
	var result DomainVerification
	path := "/domains/" + url.PathEscape(domainID) + "/verify"
	if err := c.do(ctx, http.MethodPost, path, nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ─── Deployments (read-only in this scaffold) ────────────────────────────────

// Deployment is the subset of the deployment contract the provider polls.
// status is the persisted enum: queued | building | deploying | ready |
// failed | cancelled | partial_failure | action_required | rejected |
// no_changes (plus reconciling). It is durable and survives provider
// restarts (findings Q5).
type Deployment struct {
	ID           string  `json:"id"`
	ProjectID    string  `json:"projectId"`
	Status       string  `json:"status"`
	ErrorMessage *string `json:"errorMessage"`
	ErrorCode    *string `json:"errorCode"`
	CreatedAt    string  `json:"createdAt"`
	IsActive     bool    `json:"isActive"`
}

// DeploymentPage is the paginated deployment history.
type DeploymentPage struct {
	Data  []Deployment `json:"data"`
	Total int          `json:"total"`
}

// ListProjectDeployments returns the project's deployment history, newest
// first. The provider uses it to re-derive an in-flight deployment after a
// lost post-admission state (findings §5 recovery path).
func (c *Client) ListProjectDeployments(ctx context.Context, projectID string) (*DeploymentPage, error) {
	var page DeploymentPage
	if err := c.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(projectID)+"/deployments?perPage=20", nil, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// CreateDeploymentBody is POST /deployments — the authoritative deployment
// admission operation (findings Q2). serviceIds scopes the rollout: every
// other service carries forward on its existing container, untouched.
type CreateDeploymentBody struct {
	ProjectID  string   `json:"projectId"`
	ServiceIDs []string `json:"serviceIds,omitempty"`
}

// CreateDeploymentResult is the 202 response. skipped=true means the server
// returned an existing deployment instead of admitting a new one (dedupe
// paths only; manual callers normally get a fresh deployment).
type CreateDeploymentResult struct {
	DeploymentID string `json:"deployment_id"`
	ProjectID    string `json:"project_id"`
	Skipped      bool   `json:"skipped"`
}

// CreateDeployment admits a scoped deployment. It returns 202 with a durable
// deployment_id — the recovery handle if the provider crashes before saving
// state (findings Q5).
func (c *Client) CreateDeployment(ctx context.Context, body CreateDeploymentBody) (*CreateDeploymentResult, error) {
	var wrapped envelope[CreateDeploymentResult]
	if err := c.do(ctx, http.MethodPost, "/deployments", body, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Data, nil
}

// DeploymentBuildStatus is GET /deployments/:id/build — DB-first when no
// live session exists, so any fresh process can poll a deployment created by
// a previous process. deploymentStatus is the persisted status enum.
type DeploymentBuildStatus struct {
	Success             bool           `json:"success"`
	DeploymentID        string         `json:"deployment_id"`
	ProjectID           string         `json:"project_id"`
	Status              string         `json:"status"`
	DeploymentStatus    string         `json:"deploymentStatus"`
	IsActive            bool           `json:"is_active"`
	CompletionPending   bool           `json:"completionPending"`
	CancellationPending bool           `json:"cancellationPending"`
	DecisionPending     bool           `json:"decisionPending"`
	PendingPrompt       *PendingPrompt `json:"pendingPrompt"`
}

// PendingPrompt is a build gate awaiting an operator decision. The provider
// surfaces it as an error and never auto-responds.
type PendingPrompt struct {
	PromptID  string `json:"promptId"`
	Title     string `json:"title"`
	Message   string `json:"message"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

// TerminalDeploymentStatuses are the deployment states a poller can stop on.
func TerminalDeploymentStatuses() map[string]bool {
	return map[string]bool{
		"ready":           true,
		"failed":          true,
		"cancelled":       true,
		"partial_failure": true,
		"action_required": true,
		"rejected":        true,
		"no_changes":      true,
	}
}

// GetDeploymentBuild polls the live-or-persisted deployment status.
func (c *Client) GetDeploymentBuild(ctx context.Context, id string) (*DeploymentBuildStatus, error) {
	var status DeploymentBuildStatus
	if err := c.do(ctx, http.MethodGet, "/deployments/"+url.PathEscape(id)+"/build", nil, &status); err != nil {
		return nil, err
	}
	return &status, nil
}

// GetDeployment fetches the durable deployment record (errorMessage,
// errorCode, timestamps) used to explain failures in diagnostics.
func (c *Client) GetDeployment(ctx context.Context, id string) (*Deployment, error) {
	var wrapped envelope[Deployment]
	if err := c.do(ctx, http.MethodGet, "/deployments/"+url.PathEscape(id), nil, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Data, nil
}

// DeploymentLogEntry is one line of a deployment's log.
type DeploymentLogEntry struct {
	Level     string `json:"level"`
	Message   string `json:"message"`
	Timestamp string `json:"timestamp"`
}

// GetDeploymentLog returns a deployment's log, oldest first. The durable
// record frequently carries no error at all; the reason a rollout failed is
// only in these lines. tail > 0 asks the server for only the last n entries.
func (c *Client) GetDeploymentLog(ctx context.Context, id string, tail int) ([]DeploymentLogEntry, error) {
	var wrapped envelope[[]DeploymentLogEntry]
	path := "/deployments/" + url.PathEscape(id) + "/logs"
	if tail > 0 {
		path += fmt.Sprintf("?tail=%d", tail)
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &wrapped); err != nil {
		return nil, err
	}
	return wrapped.Data, nil
}

// ─── Backups ─────────────────────────────────────────────────────────────────
//
// Destinations are org-owned and hold credentials the API never returns
// (presence flags only): credential fields are write-only and live in the
// provider's state, which is why they are sensitive attributes. Policies are
// project-owned; at most one active policy per (project, service) — the
// serviceId-less row is the project default.

type BackupDestination struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	Endpoint        *string  `json:"endpoint"`
	Region          *string  `json:"region"`
	Bucket          *string  `json:"bucket"`
	PathPrefix      *string  `json:"pathPrefix"`
	SSHHost         *string  `json:"sshHost"`
	SSHPort         *float64 `json:"sshPort"`
	SSHUser         *string  `json:"sshUser"`
	ServerID        *string  `json:"serverId"`
	LastVerifiedAt  *string  `json:"lastVerifiedAt"`
	LastVerifyError *string  `json:"lastVerifyError"`
	IsDefault       bool     `json:"isDefault"`
	CreatedAt       string   `json:"createdAt"`
	UpdatedAt       string   `json:"updatedAt"`
}

// BackupDestinationWrite carries destination fields. Nil fields are omitted:
// on PATCH the platform preserves omitted credentials and settings, and
// rejects unknown fields — which is why `kind` exists only on create (it is
// immutable).
type BackupDestinationWrite struct {
	Kind              *string `json:"kind,omitempty"`
	Name              *string `json:"name,omitempty"`
	Endpoint          *string `json:"endpoint,omitempty"`
	Region            *string `json:"region,omitempty"`
	Bucket            *string `json:"bucket,omitempty"`
	PathPrefix        *string `json:"pathPrefix,omitempty"`
	SSHHost           *string `json:"sshHost,omitempty"`
	SSHPort           *int64  `json:"sshPort,omitempty"`
	SSHUser           *string `json:"sshUser,omitempty"`
	ServerID          *string `json:"serverId,omitempty"`
	AccessKeyID       *string `json:"accessKeyId,omitempty"`
	SecretAccessKey   *string `json:"secretAccessKey,omitempty"`
	SFTPPassword      *string `json:"sftpPassword,omitempty"`
	SFTPPrivateKey    *string `json:"sftpPrivateKey,omitempty"`
	SFTPKeyPassphrase *string `json:"sftpKeyPassphrase,omitempty"`
	IsDefault         *bool   `json:"isDefault,omitempty"`
}

func (c *Client) CreateBackupDestination(ctx context.Context, body *BackupDestinationWrite) (*BackupDestination, error) {
	var wrapped envelope[BackupDestination]
	if err := c.do(ctx, http.MethodPost, "/backup-destinations", body, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Data, nil
}

func (c *Client) GetBackupDestination(ctx context.Context, id string) (*BackupDestination, error) {
	var wrapped envelope[BackupDestination]
	if err := c.do(ctx, http.MethodGet, "/backup-destinations/"+url.PathEscape(id), nil, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Data, nil
}

func (c *Client) UpdateBackupDestination(ctx context.Context, id string, body *BackupDestinationWrite) (*BackupDestination, error) {
	var wrapped envelope[BackupDestination]
	if err := c.do(ctx, http.MethodPatch, "/backup-destinations/"+url.PathEscape(id), body, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Data, nil
}

func (c *Client) DeleteBackupDestination(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/backup-destinations/"+url.PathEscape(id), nil, nil)
}

type BackupPolicy struct {
	ID                 string          `json:"id"`
	SourceKind         string          `json:"sourceKind"`
	ProjectID          *string         `json:"projectId"`
	ServiceID          *string         `json:"serviceId"`
	DestinationID      string          `json:"destinationId"`
	Enabled            bool            `json:"enabled"`
	CronExpression     *string         `json:"cronExpression"`
	TriggerOnPreDeploy bool            `json:"triggerOnPreDeploy"`
	RetainCount        *int64          `json:"retainCount"`
	RetainDays         *int64          `json:"retainDays"`
	PayloadKind        string          `json:"payloadKind"`
	PayloadConfig      *map[string]any `json:"payloadConfig"`
	PreHook            *string         `json:"preHook"`
	PostHook           *string         `json:"postHook"`
	WebhookToken       *string         `json:"webhookToken"`
	CreatedAt          string          `json:"createdAt"`
	UpdatedAt          string          `json:"updatedAt"`
}

// BackupPolicyWrite carries policy fields. Nil fields are omitted: PATCH
// preserves omitted settings. serviceId exists on CREATE only — a policy
// cannot move between services.
type BackupPolicyWrite struct {
	ServiceID          *string        `json:"serviceId,omitempty"`
	CronExpression     *string        `json:"cronExpression,omitempty"`
	TriggerOnPreDeploy *bool          `json:"triggerOnPreDeploy,omitempty"`
	RetainCount        *int64         `json:"retainCount,omitempty"`
	RetainDays         *int64         `json:"retainDays,omitempty"`
	PayloadKind        *string        `json:"payloadKind,omitempty"`
	PayloadConfig      map[string]any `json:"payloadConfig,omitempty"`
	PreHook            *string        `json:"preHook,omitempty"`
	PostHook           *string        `json:"postHook,omitempty"`
	Enabled            *bool          `json:"enabled,omitempty"`
	DestinationID      *string        `json:"destinationId,omitempty"`
}

func (c *Client) CreateBackupPolicy(ctx context.Context, projectID string, body *BackupPolicyWrite) (*BackupPolicy, error) {
	var wrapped envelope[BackupPolicy]
	if err := c.do(ctx, http.MethodPost, "/projects/"+url.PathEscape(projectID)+"/backup-policies", body, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Data, nil
}

func (c *Client) ListBackupPolicies(ctx context.Context, projectID string) ([]BackupPolicy, error) {
	var wrapped envelope[[]BackupPolicy]
	if err := c.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(projectID)+"/backup-policies", nil, &wrapped); err != nil {
		return nil, err
	}
	return wrapped.Data, nil
}

func (c *Client) UpdateBackupPolicy(ctx context.Context, policyID string, body *BackupPolicyWrite) (*BackupPolicy, error) {
	var wrapped envelope[BackupPolicy]
	if err := c.do(ctx, http.MethodPatch, "/backup-policies/"+url.PathEscape(policyID), body, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Data, nil
}

func (c *Client) DeleteBackupPolicy(ctx context.Context, policyID string) error {
	return c.do(ctx, http.MethodDelete, "/backup-policies/"+url.PathEscape(policyID), nil, nil)
}

type BackupRun struct {
	ID           string  `json:"id"`
	PolicyID     *string `json:"policyId"`
	ServiceID    *string `json:"serviceId"`
	Status       string  `json:"status"`
	StartedAt    *string `json:"startedAt"`
	FinishedAt   *string `json:"finishedAt"`
	ErrorMessage *string `json:"errorMessage"`
}

// TriggerBackupPolicyRun starts an on-demand run and returns its run ID.
// Accepted is not completed: poll GetBackupRun until a terminal status.
func (c *Client) TriggerBackupPolicyRun(ctx context.Context, policyID string, serviceID *string) (string, error) {
	body := struct {
		ServiceID *string `json:"serviceId,omitempty"`
	}{ServiceID: serviceID}
	var wrapped envelope[struct {
		RunID  string   `json:"runId"`
		RunIDs []string `json:"runIds"`
	}]
	if err := c.do(ctx, http.MethodPost, "/backup-policies/"+url.PathEscape(policyID)+"/run", body, &wrapped); err != nil {
		return "", err
	}
	if wrapped.Data.RunID != "" {
		return wrapped.Data.RunID, nil
	}
	if len(wrapped.Data.RunIDs) > 0 {
		return wrapped.Data.RunIDs[0], nil
	}
	return "", fmt.Errorf("the backup run was accepted but no run id came back")
}

// TerminalBackupRunStatuses mirrors the orchestrator's terminal set.
func TerminalBackupRunStatuses() map[string]bool {
	return map[string]bool{
		"succeeded": true, "failed": true, "cancelled": true, "server_error": true,
	}
}

func (c *Client) GetBackupRun(ctx context.Context, runID string) (*BackupRun, error) {
	var wrapped envelope[BackupRun]
	if err := c.do(ctx, http.MethodGet, "/backup-runs/"+url.PathEscape(runID), nil, &wrapped); err != nil {
		return nil, err
	}
	return &wrapped.Data, nil
}
