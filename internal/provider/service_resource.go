package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/liodali/terraform-provider-openship/internal/client"
)

// Interfaces the resource satisfies.
var (
	_ resource.Resource                = (*serviceResource)(nil)
	_ resource.ResourceWithConfigure   = (*serviceResource)(nil)
	_ resource.ResourceWithImportState = (*serviceResource)(nil)
)

// deploymentWaitBudget bounds admission + readiness polling. The framework
// (v1.19) no longer exposes resource-level HCL `timeouts {}` support; when it
// returns, this constant becomes the default and the block becomes settable.
const deploymentWaitBudget = 15 * time.Minute

// maskedEnvSentinel is what the API returns for environment values it masks
// on read. When a configured value reads back masked, the provider keeps the
// configured value in state instead of treating the mask as drift.
const maskedEnvSentinel = "••••••••"

// NewServiceResource returns the openship_service resource.
func NewServiceResource() resource.Resource {
	return &serviceResource{}
}

type serviceResource struct {
	client *client.Client
}

type readinessModel struct {
	Enabled              types.Bool   `tfsdk:"enabled"`
	Path                 types.String `tfsdk:"path"`
	Port                 types.Int64  `tfsdk:"port"`
	TimeoutSeconds       types.Int64  `tfsdk:"timeout_seconds"`
	Stabilization        types.Bool   `tfsdk:"stabilization"`
	StabilizationSeconds types.Int64  `tfsdk:"stabilization_seconds"`
	OnFailure            types.String `tfsdk:"on_failure"`
}

// publicEndpointModel is one additional public route: a container port and
// the hostname served on it.
type publicEndpointModel struct {
	Port         types.Int64  `tfsdk:"port"`
	CustomDomain types.String `tfsdk:"custom_domain"`
}

type serviceResourceModel struct {
	ID          types.String `tfsdk:"id"`
	ProjectID   types.String `tfsdk:"project_id"`
	Name        types.String `tfsdk:"name"`
	Image       types.String `tfsdk:"image"`
	Ports       types.List   `tfsdk:"ports"`
	Volumes     types.List   `tfsdk:"volumes"`
	Command     types.String `tfsdk:"command"`
	CommandArgv types.List   `tfsdk:"command_argv"`
	Environment types.Map    `tfsdk:"environment"`
	// Pointer, not a value: the block is optional, so it is null in the plan
	// when omitted and null in the state a refresh or an import starts from.
	// A value type cannot hold null — the framework refuses to load it
	// ("Value Conversion Error"), which made every import of a service fail.
	Readiness *readinessModel `tfsdk:"readiness"`

	// Routing. custom_domain is owned only while it is configured: a domain
	// set in the dashboard is neither adopted into state nor cleared.
	CustomDomain types.String `tfsdk:"custom_domain"`
	ExposedPort  types.Int64  `tfsdk:"exposed_port"`

	// Additional public routes (one per container port). Owned while
	// configured, like the primary domain; routes on ports this attribute
	// never named are left alone.
	PublicEndpoints types.List `tfsdk:"public_endpoints"`

	// Observed from the platform, never planned.
	DomainStatus   types.String `tfsdk:"domain_status"`
	DomainVerified types.Bool   `tfsdk:"domain_verified"`
	SSLStatus      types.String `tfsdk:"ssl_status"`
	SSLIssuer      types.String `tfsdk:"ssl_issuer"`
	SSLExpiresAt   types.String `tfsdk:"ssl_expires_at"`
}

// Metadata sets the resource type name: `resource "openship_service"`.
func (r *serviceResource) Metadata(_ context.Context, request resource.MetadataRequest, response *resource.MetadataResponse) {
	response.TypeName = request.ProviderTypeName + "_service"
}

// Schema declares OpenTofu-owned service fields. Deliberately absent: replica
// count/scaling (Openship runs one container per compose service and the
// cluster workload config is dashboard-owned — plan §4) and volatile
// observations such as container IDs (they would turn out-of-band dashboard
// activity into permanent plans).
//
// Routing fields that are owned while configured: the primary custom_domain
// and the additional public routes in public_endpoints. The platform's free
// managed subdomains stay dashboard-owned (self-hosted deployments gate free
// routes behind an edge this provider does not manage).
//
// NOTE: plan §3's sketch used `container_port = 3000`; the implemented
// attribute is `ports` in compose syntax ("3000:80"), matching the upstream
// contract exactly. Attribute names were finalized here per plan §3's note.
func (r *serviceResource) Schema(_ context.Context, _ resource.SchemaRequest, response *resource.SchemaResponse) {
	response.Schema = schema.Schema{
		Description: "A container service inside an openship_project, deployed from a prebuilt image. " +
			"Configuration writes persist through the API; a scoped deployment (serviceIds=[this service]) " +
			"is admitted afterwards and polled to terminal status. Sibling services carry forward untouched. " +
			"Prefer digest-pinned image references: an unchanged mutable tag does not produce a plan diff " +
			"and the provider cannot detect changed registry bytes behind an unchanged tag (plan §3).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:    true,
				Description: "Stable Openship service ID.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"project_id": schema.StringAttribute{
				Required:    true,
				Description: "Parent openship_project.id. Immutable: services cannot move between projects.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Service name, unique per project (names are the deploy-time identity on the project network).",
			},
			"image": schema.StringAttribute{
				Required:    true,
				Description: "Prebuilt container image reference. Prefer digest-pinned refs (repo@sha256:…) or immutable tags.",
			},
			"ports": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Compose-style port mappings (e.g. \"3000:80\"). Replaced on update; send [] to clear.",
			},
			"volumes": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Persistent storage as compose-style mounts of named volumes, e.g. \"data:/var/lib/mysql\". " +
					"The platform namespaces each name per project, so the data survives every redeploy of the service. Only named volumes: " +
					"host bind mounts are disabled on the platform. Replaced on update; send [] to unmount them all. Unmounting never deletes the data.",
			},
			"command": schema.StringAttribute{
				Optional:    true,
				Description: "Shell-string command. Prefer command_argv, which passes an exact argv without shell-word splitting.",
			},
			"command_argv": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Exact container argv (docker-compose Cmd semantics). Wins over `command` upstream; [] clears the image CMD.",
			},
			"environment": schema.MapAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Explicitly NON-secret environment variables. Merged per key: only keys declared here are written or " +
					"removed; dashboard-set variables and secrets are never touched. Never put secrets here — use the dashboard " +
					"(write-only secret references are a plan follow-up, §2).",
			},
			"custom_domain": schema.StringAttribute{
				Optional: true,
				Description: "Public hostname to serve this service on. Its DNS must already point at the server: the platform verifies that, " +
					"requests a Let's Encrypt certificate and routes the hostname to exposed_port. Requires exposed_port. " +
					"A domain configured outside OpenTofu is left alone; this attribute owns the domain only while it is set.",
			},
			"exposed_port": schema.Int64Attribute{
				Optional:    true,
				Description: "Container port the hostname routes to. Required together with custom_domain.",
			},
			"public_endpoints": schema.ListNestedAttribute{
				Optional: true,
				Description: "Additional public routes beyond the primary custom_domain — one entry per container port, each served " +
					"on its own hostname (multi-domain apps). Requires custom_domain/exposed_port (the primary route); an entry's port " +
					"must differ from exposed_port. Routes configured here are owned by this resource — routes configured elsewhere " +
					"on other ports are left alone, and each hostname gets its own certificate at deploy time.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"port": schema.Int64Attribute{
							Required:    true,
							Description: "Container port this route serves.",
						},
						"custom_domain": schema.StringAttribute{
							Required:    true,
							Description: "Full hostname bound to this port. Its DNS must point at the server; a certificate is requested at deploy.",
						},
					},
				},
			},
			"domain_status": schema.StringAttribute{
				Computed:    true,
				Description: "Platform status of custom_domain: `pending` until verified, then `active`; `missing` when the platform has no record of it. Null without custom_domain.",
			},
			"domain_verified": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether the platform verified that the hostname resolves to this server.",
			},
			"ssl_status": schema.StringAttribute{
				Computed:    true,
				Description: "Certificate state for custom_domain; `active` once issued.",
			},
			"ssl_issuer": schema.StringAttribute{
				Computed:    true,
				Description: "Issuer of the certificate for custom_domain.",
			},
			"ssl_expires_at": schema.StringAttribute{
				Computed:    true,
				Description: "Expiry timestamp of the certificate for custom_domain.",
			},
		},
		Blocks: map[string]schema.Block{
			"readiness": schema.SingleNestedBlock{
				Description: "Deploy-time readiness gate. Omitted: inherits the project's, and with neither the deploy " +
					"does no post-start waiting (a service row existing is NOT success — the provider waits for this gate).",
				Attributes: map[string]schema.Attribute{
					"enabled": schema.BoolAttribute{Optional: true, Description: "Turn the gate on (a bare {} stays off)."},
					"path": schema.StringAttribute{
						Optional:    true,
						Description: "HTTP path probed after start, e.g. /health.",
					},
					"port": schema.Int64Attribute{Optional: true, Description: "Port the probe targets."},
					"timeout_seconds": schema.Int64Attribute{
						Optional:    true,
						Description: "Probe budget in seconds (1–600). A gate failure FAILS the deployment when on_failure is fail.",
					},
					"stabilization": schema.BoolAttribute{Optional: true, Description: "Wait for replica stabilization after the probe passes."},
					"stabilization_seconds": schema.Int64Attribute{
						Optional:    true,
						Description: "Stabilization window in seconds (1–600).",
					},
					"on_failure": schema.StringAttribute{
						Optional:    true,
						Description: "\"warn\" (advisory) or \"fail\" (the provider-recommended default for gated deploys).",
					},
				},
			},
		},
	}
}

// Timeouts: the framework (v1.19) no longer supports HCL `timeouts {}` on
// resources; deployment polling is bounded by deploymentWaitBudget instead.

// Configure receives the shared API client from provider.Configure.
func (r *serviceResource) Configure(_ context.Context, request resource.ConfigureRequest, response *resource.ConfigureResponse) {
	if request.ProviderData == nil {
		return
	}
	client, ok := request.ProviderData.(*client.Client)
	if !ok {
		response.Diagnostics.AddError(
			"Unexpected resource configuration",
			fmt.Sprintf("Expected *client.Client, got %T", request.ProviderData),
		)
		return
	}
	r.client = client
}

// Create persists the service row, then admits a scoped deployment and waits
// for the configured readiness gate to pass (plan §7 create/update steps).
//
// The framework cannot persist state between the service row existing and the
// deployment succeeding. Recovery is server-side: a retried apply finds the
// row by name, adopts it only when OpenTofu-owned fields match, and the
// deployment itself is durable and re-derivable (findings Q4/Q5).
func (r *serviceResource) Create(ctx context.Context, request resource.CreateRequest, response *resource.CreateResponse) {
	var plan serviceResourceModel
	response.Diagnostics.Append(request.Plan.Get(ctx, &plan)...)
	if response.Diagnostics.HasError() {
		return
	}
	if !routingConfigured(&plan) {
		response.Diagnostics.AddError(
			"Invalid domain configuration",
			"custom_domain and exposed_port must be set together: the platform needs the container port to route the hostname to.",
		)
		return
	}
	if problem := volumesProblem(&plan); problem != "" {
		response.Diagnostics.AddError("Invalid volume configuration", problem)
		return
	}
	planEPs, d := endpointsFromModel(ctx, plan.PublicEndpoints)
	response.Diagnostics.Append(d...)
	if response.Diagnostics.HasError() {
		return
	}
	if problem := endpointsProblem(&plan, planEPs); problem != "" {
		response.Diagnostics.AddError("Invalid public_endpoints configuration", problem)
		return
	}

	body := serviceRequestBody(&plan)
	existing, err := r.findServiceByName(ctx, plan.ProjectID.ValueString(), plan.Name.ValueString())
	if err != nil {
		response.Diagnostics.AddError("Unable to check existing services", err.Error())
		return
	}
	if existing != nil {
		if !serviceMatchesPlan(existing, &plan) {
			response.Diagnostics.AddError(
				"Service already exists",
				fmt.Sprintf("Project %s already has a service named %q (id %s) with different configuration. "+
					"Import it instead:\n\n  tofu import openship_service.<address> %s/%s\n\n"+
					"Then align the configuration with its current state.",
					plan.ProjectID.ValueString(), plan.Name.ValueString(), existing.ID,
					plan.ProjectID.ValueString(), existing.ID),
			)
			return
		}
		// Crash recovery: the same service this apply just failed to record.
		// The row may predate this configuration's domain, so bring its
		// routing up to date before deploying. It may set the configured
		// domain but never clear one: without prior state, nothing proves a
		// recorded domain is this configuration's to remove.
		plan.ID = types.StringValue(existing.ID)
		if patch, needed := routingPatch(&plan, existing, false); needed {
			if _, err := r.client.UpdateService(ctx, plan.ProjectID.ValueString(), existing.ID, patch); err != nil {
				response.Diagnostics.AddError("Unable to update openship_service routing", err.Error())
				return
			}
		}
		// Additional public routes: upsert only — without prior state,
		// nothing proves any other route is this configuration's to remove.
		if set, changed, d := endpointsPatch(&plan, nil, existing); d.HasError() {
			response.Diagnostics.Append(d...)
			return
		} else if changed {
			p := client.UpdateServiceBody{PublicEndpoints: set}
			if _, err := r.client.UpdateService(ctx, plan.ProjectID.ValueString(), existing.ID, p); err != nil {
				response.Diagnostics.AddError("Unable to update openship_service public endpoints", err.Error())
				return
			}
		}
	} else {
		created, err := r.client.CreateService(ctx, plan.ProjectID.ValueString(), *body)
		if err != nil {
			response.Diagnostics.AddError("Unable to create openship_service", err.Error())
			return
		}
		plan.ID = types.StringValue(created.ID)
		// Additional public routes: written before the deploy so the rollout
		// registers every hostname with its certificate.
		if !plan.PublicEndpoints.IsNull() {
			live, err := r.client.GetService(ctx, plan.ProjectID.ValueString(), created.ID)
			if err != nil {
				response.Diagnostics.AddError("Unable to refresh openship_service", err.Error())
				return
			}
			if set, changed, d := endpointsPatch(&plan, nil, live); d.HasError() {
				response.Diagnostics.Append(d...)
				return
			} else if changed {
				p := client.UpdateServiceBody{PublicEndpoints: set}
				if _, err := r.client.UpdateService(ctx, plan.ProjectID.ValueString(), created.ID, p); err != nil {
					response.Diagnostics.AddError("Unable to update openship_service public endpoints", err.Error())
					return
				}
			}
		}
	}

	// Persist-then-converge: the row exists; the deployment must now succeed
	// for the apply to succeed. Failures keep the identity recoverable.
	r.deployAndConverge(ctx, &response.Diagnostics, &plan, nil)
	if response.Diagnostics.HasError() {
		return
	}

	r.ensureDomainActive(ctx, &response.Diagnostics, &plan)
	if response.Diagnostics.HasError() {
		return
	}
	response.Diagnostics.Append(response.State.Set(ctx, &plan)...)
}

// Read refreshes state, side-effect-free (plan §4). Authorized absence (404)
// removes the resource; permission and network errors never do. Environment
// values that read back masked keep their configured value — the sentinel is
// not drift.
func (r *serviceResource) Read(ctx context.Context, request resource.ReadRequest, response *resource.ReadResponse) {
	var state serviceResourceModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}

	service, err := r.client.GetService(ctx, state.ProjectID.ValueString(), state.ID.ValueString())
	if err != nil {
		if errors.Is(err, client.ErrNotFound) {
			response.State.RemoveResource(ctx)
			return
		}
		response.Diagnostics.AddError("Unable to refresh openship_service", err.Error())
		return
	}

	applyService(&state, service)
	r.observeDomain(ctx, &response.Diagnostics, &state)
	response.Diagnostics.Append(response.State.Set(ctx, &state)...)
}

// Update patches only OpenTofu-owned fields, then re-admits a scoped
// deployment so the running container actually converges (a service row
// change alone is not a deployment — findings Q2).
func (r *serviceResource) Update(ctx context.Context, request resource.UpdateRequest, response *resource.UpdateResponse) {
	var plan, state serviceResourceModel
	response.Diagnostics.Append(request.Plan.Get(ctx, &plan)...)
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}
	if !routingConfigured(&plan) {
		response.Diagnostics.AddError(
			"Invalid domain configuration",
			"custom_domain and exposed_port must be set together: the platform needs the container port to route the hostname to.",
		)
		return
	}
	if problem := volumesProblem(&plan); problem != "" {
		response.Diagnostics.AddError("Invalid volume configuration", problem)
		return
	}
	planEPs, d := endpointsFromModel(ctx, plan.PublicEndpoints)
	response.Diagnostics.Append(d...)
	if response.Diagnostics.HasError() {
		return
	}
	if problem := endpointsProblem(&plan, planEPs); problem != "" {
		response.Diagnostics.AddError("Invalid public_endpoints configuration", problem)
		return
	}

	// The first write. deployAndConverge then deploys, and writes again if a
	// rollout of a sibling service has meanwhile replayed an older row over
	// this one — which happens when one apply updates several services of
	// the same project.
	desired := plan
	patch := ownedPatch(&desired)
	// Environment: upsert configured keys, remove previously-owned keys that
	// left the configuration. Never touches keys this configuration never owned.
	patch.Environment = environmentPatch(&desired, &state)
	// Routing: written only when the configured domain was added, changed or
	// removed. Never touches a domain this configuration never owns.
	if routing, needed := routingPatch(&desired, &state, true); needed {
		applyRouting(&patch, routing)
	}

	// Route-set maintenance: additional public routes (multi-route services)
	// and the set subtraction a primary clear requires. A route set overrides
	// the scalar routing columns from its FIRST entry, so whenever one is
	// written it carries the configured primary as entry [0].
	if endpointsActive(&desired, &state) {
		live, err := r.client.GetService(ctx, state.ProjectID.ValueString(), state.ID.ValueString())
		if err != nil {
			response.Diagnostics.AddError("Unable to refresh openship_service", err.Error())
			return
		}
		set, changed, d := endpointsPatch(&desired, &state, live)
		response.Diagnostics.Append(d...)
		if response.Diagnostics.HasError() {
			return
		}
		if changed {
			patch.PublicEndpoints = set
		}
	}

	if _, err := r.client.UpdateService(ctx, state.ProjectID.ValueString(), state.ID.ValueString(), patch); err != nil {
		response.Diagnostics.AddError("Unable to update openship_service", err.Error())
		return
	}

	r.deployAndConverge(ctx, &response.Diagnostics, &desired, &state)
	if response.Diagnostics.HasError() {
		return
	}
	r.ensureDomainActive(ctx, &response.Diagnostics, &desired)
	if response.Diagnostics.HasError() {
		return
	}
	response.Diagnostics.Append(response.State.Set(ctx, &desired)...)
}

// Delete removes the service. Upstream tears down the container and routes;
// persistent volumes are NOT removed (plan §7). A 404 (already gone) is a
// successful delete; other failures keep state for retry.
func (r *serviceResource) Delete(ctx context.Context, request resource.DeleteRequest, response *resource.DeleteResponse) {
	var state serviceResourceModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}

	err := r.client.DeleteService(ctx, state.ProjectID.ValueString(), state.ID.ValueString())
	if err != nil && !errors.Is(err, client.ErrNotFound) {
		response.Diagnostics.AddError("Unable to delete openship_service", err.Error())
	}
}

// ImportState accepts the plan §3 identifier format `project_id/service_id`.
// The subsequent Read refreshes every attribute; import never deploys.
func (r *serviceResource) ImportState(ctx context.Context, request resource.ImportStateRequest, response *resource.ImportStateResponse) {
	parts := strings.Split(request.ID, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		response.Diagnostics.AddError(
			"Unexpected import identifier",
			fmt.Sprintf("Expected the import identifier to be project_id/service_id (e.g. prj_1/svc_2), got %q.", request.ID),
		)
		return
	}
	response.Diagnostics.Append(response.State.SetAttribute(ctx, path.Root("project_id"), parts[0])...)
	response.Diagnostics.Append(response.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
}

// ─── Deployment convergence ──────────────────────────────────────────────────

const (
	pollInterval = 3 * time.Second
)

// deployAndAwait admits a scoped deployment and polls persisted status until
// a terminal outcome. A 409 DEPLOYMENT_IN_PROGRESS is reconciled: whichever
// rollout of the project is in flight is polled to completion, then the
// scoped admission is retried — repeatedly, until the apply deadline. One
// reconcile is not enough when several services of the same project change
// in a single apply: their rollouts run concurrently, and each finished one
// can expose the next still-in-flight rollout to the retry. All failures
// keep the resource identity recoverable and name the deployment handle.
func (r *serviceResource) deployAndAwait(ctx context.Context, diagnostics *diag.Diagnostics, projectID, serviceID string, timeout time.Duration) string {
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	deadline := time.Now().Add(timeout)

	for {
		if time.Now().After(deadline) {
			diagnostics.AddError(
				"Deployment not admitted within the deadline",
				fmt.Sprintf("The project had rollouts in flight for the whole apply window, so this service's own deployment was never admitted. "+
					"Apply again once the project is quiet, or raise the deployment timeout."),
			)
			return ""
		}
		result, err := r.client.CreateDeployment(ctx, client.CreateDeploymentBody{
			ProjectID:  projectID,
			ServiceIDs: []string{serviceID},
		})
		if client.IsCode(err, "DEPLOYMENT_IN_PROGRESS") {
			if inFlight := r.findInFlightDeployment(ctx, diagnostics, projectID); inFlight != "" {
				// A scoped admission is refused while ANY rollout of the
				// project is in flight, and that rollout may be deploying
				// other services. Say so, or a failure read as this
				// service's own.
				diagnostics.AddWarning(
					"Waiting for an in-flight rollout",
					fmt.Sprintf("A deployment of this project is already in progress (%s), so this service's own deployment has not been admitted yet. "+
						"That rollout is awaited first; if it fails, the error below is about it and may concern other services.", inFlight),
				)
				if !awaitDeployment(ctx, diagnostics, r.client, inFlight, deadline) {
					return inFlight
				}
				continue // blocked rollout finished; admit the scoped deploy now
			}
			diagnostics.AddError(
				"A deployment is already in progress",
				"The project has an in-flight deployment the provider could not identify. "+
					"Wait for it to finish (or cancel it in the dashboard), then apply again; "+
					"this apply made no deployment and changed no running state.",
			)
			return ""
		}
		if err != nil {
			diagnostics.AddError("Unable to admit openship_service deployment", err.Error())
			return ""
		}
		if !awaitDeployment(ctx, diagnostics, r.client, result.DeploymentID, deadline) {
			return result.DeploymentID
		}
		return result.DeploymentID
	}
}

// findInFlightDeployment re-derives the project's active rollout (queued,
// building, or deploying) from durable history.
func (r *serviceResource) findInFlightDeployment(ctx context.Context, diagnostics *diag.Diagnostics, projectID string) string {
	page, err := r.client.ListProjectDeployments(ctx, projectID)
	if err != nil {
		diagnostics.AddError("Unable to list project deployments during reconcile", err.Error())
		return ""
	}
	inFlight := map[string]bool{"queued": true, "building": true, "deploying": true}
	for _, deployment := range page.Data {
		if inFlight[deployment.Status] {
			return deployment.ID
		}
	}
	return ""
}

// awaitDeployment polls GET /deployments/:id/build until a terminal status.
// Returns true only for ready/no_changes. action_required, failures, and
// timeouts become diagnostics that keep the deployment handle visible.
func awaitDeployment(ctx context.Context, diagnostics *diag.Diagnostics, apiClient *client.Client, deploymentID string, deadline time.Time) bool {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		status, err := apiClient.GetDeploymentBuild(ctx, deploymentID)
		if err != nil {
			diagnostics.AddError("Unable to poll deployment status", err.Error())
			return false
		}
		terminal := client.TerminalDeploymentStatuses()[status.DeploymentStatus]
		// completionPending/cancellationPending keep a "terminal" status
		// un-final until the server finishes teardown bookkeeping (the same
		// rule the TypeScript SDK's waitForDeployment applies).
		if terminal && !status.CompletionPending && !status.CancellationPending {
			switch status.DeploymentStatus {
			case "ready", "no_changes":
				return true
			case "action_required":
				message := fmt.Sprintf(
					"Deployment %s is waiting on a build-gate decision (%s). Resolve it in the dashboard, then apply again; "+
						"the provider never responds to gates automatically. Service configuration is persisted.",
					deploymentID, promptTitle(status.PendingPrompt))
				if status.DecisionPending {
					message = fmt.Sprintf(
						"Deployment %s is waiting on a decision (pending prompt). Resolve it in the dashboard, then apply again; "+
							"the provider never responds to gates automatically. Service configuration is persisted.",
						deploymentID)
				}
				diagnostics.AddError("Deployment requires a manual decision", message)
				return false
			default: // failed, cancelled, partial_failure, rejected
				message := deploymentFailureMessage(ctx, apiClient, deploymentID, status.DeploymentStatus)
				diagnostics.AddError(
					fmt.Sprintf("Deployment %s ended with status %s", deploymentID, status.DeploymentStatus),
					message,
				)
				return false
			}
		}
		if time.Now().After(deadline) {
			diagnostics.AddError(
				"Timeout waiting for deployment",
				fmt.Sprintf("Deployment %s did not reach terminal status within the resource timeout. "+
					"A timeout is NOT proof the deployment stopped: it may still be running. "+
					"The next apply reconciles it instead of starting a duplicate rollout.", deploymentID),
			)
			return false
		}

		select {
		case <-ctx.Done():
			diagnostics.AddError(
				"Apply interrupted while waiting for deployment",
				fmt.Sprintf("Deployment %s keeps running server-side; the next apply reconciles it (durable status, findings Q5).", deploymentID),
			)
			return false
		case <-ticker.C:
		}
	}
}

// promptTitle renders a pending build gate for diagnostics.
func promptTitle(prompt *client.PendingPrompt) string {
	if prompt == nil {
		return "unknown gate"
	}
	return fmt.Sprintf("%s: %s", prompt.Title, prompt.Message)
}

// deploymentFailureMessage explains why a deployment failed, not just that.
// The durable record often carries no error at all — on a readiness failure
// or a partial rollout the reason is only in the deployment's log — so the
// lines that state it are quoted instead of sending the user to find them.
func deploymentFailureMessage(ctx context.Context, apiClient *client.Client, deploymentID, status string) string {
	reason := ""
	if deployment, err := apiClient.GetDeployment(ctx, deploymentID); err == nil && deployment.ErrorMessage != nil && *deployment.ErrorMessage != "" {
		reason = *deployment.ErrorMessage
		if deployment.ErrorCode != nil && *deployment.ErrorCode != "" {
			reason = fmt.Sprintf("[%s] %s", *deployment.ErrorCode, reason)
		}
	}
	if reason == "" {
		if entries, err := apiClient.GetDeploymentLog(ctx, deploymentID, 300); err == nil {
			reason = strings.Join(failureLines(entries), "\n")
		}
	}
	if reason == "" {
		reason = "The deployment log states no reason; review it in the dashboard."
	}
	return fmt.Sprintf(
		"%s\n\nDeployment %s ended with status %s. The service row remains: the next apply reuses this identity instead of recreating the application.",
		reason, deploymentID, status,
	)
}
