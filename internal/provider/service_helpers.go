package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"

	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/liodali/terraform-provider-openship/internal/client"
)

// This file maps the framework model onto the API contract for the
// openship_service resource: request bodies, plan matching for crash
// recovery, masked-aware environment application, and readiness blocks.

// serviceRequestBody builds the create payload from the plan.
func serviceRequestBody(plan *serviceResourceModel) *client.CreateServiceBody {
	body := &client.CreateServiceBody{
		Name:        plan.Name.ValueString(),
		Image:       plan.Image.ValueString(),
		Environment: map[string]string{},
	}
	if !plan.Ports.IsNull() {
		body.Ports = stringListValue(plan.Ports)
	}
	if !plan.Command.IsNull() {
		command := plan.Command.ValueString()
		body.Command = &command
	}
	if !plan.CommandArgv.IsNull() {
		body.CommandArgv = stringListValue(plan.CommandArgv)
	}
	if !plan.Volumes.IsNull() {
		body.Volumes = stringListValue(plan.Volumes)
	}
	if !plan.Environment.IsNull() {
		body.Environment = environmentMapValue(plan.Environment)
	}
	if advanced := readinessAdvanced(plan.Readiness); advanced != nil {
		body.Advanced = advanced
	}
	if len(body.Environment) == 0 {
		body.Environment = nil
	}
	// Routing: the platform routes a hostname to this service only when it is
	// exposed for a custom domain. With no custom_domain nothing is routed.
	body.Exposed = !plan.CustomDomain.IsNull()
	if body.Exposed {
		body.DomainType = "custom"
		body.CustomDomain = plan.CustomDomain.ValueStringPointer()
		body.ExposedPort = exposedPortString(plan)
	}
	return body
}

// ─── Custom domain ───────────────────────────────────────────────────────────

// domainVerifyBudget bounds the wait for a certificate whose issuing the
// provider did not see finish (the verify request failed or was cut off by
// the client's timeout while the platform was still working on it).
const (
	domainVerifyBudget = 5 * time.Minute
	domainPollInterval = 5 * time.Second
)

// routingConfigured reports whether the domain attributes are consistent:
// both set, or neither.
func routingConfigured(model *serviceResourceModel) bool {
	return model.CustomDomain.IsNull() == model.ExposedPort.IsNull()
}

// volumeProblem explains why a mount is not acceptable, or returns "".
//
// Only named volumes are supported. The platform disables host bind mounts
// unless its operator opts in, and a relative source only means something for
// a service built from a repository; refusing either here, with the reason,
// beats a 403 from the deploy after the service row already exists.
func volumeProblem(mount string) string {
	source, target, _ := strings.Cut(mount, ":")
	switch {
	case source == "" || strings.HasPrefix(source, "/") || strings.HasPrefix(source, "."):
		return fmt.Sprintf("%q is not a named volume. Write it as \"name:/container/path\", for example \"data:/var/lib/mysql\": host bind mounts are disabled on the platform.", mount)
	case !strings.HasPrefix(target, "/"):
		return fmt.Sprintf("%q does not name a container path. Write it as \"name:/container/path\", for example \"data:/var/lib/mysql\".", mount)
	}
	return ""
}

// volumesProblem returns the first problem among the configured volumes, or "".
func volumesProblem(model *serviceResourceModel) string {
	for _, mount := range stringListValue(model.Volumes) {
		if problem := volumeProblem(mount); problem != "" {
			return problem
		}
	}
	return ""
}

// exposedPortString renders exposed_port the way the API stores it.
func exposedPortString(model *serviceResourceModel) *string {
	if model.ExposedPort.IsNull() {
		return nil
	}
	value := strconv.FormatInt(model.ExposedPort.ValueInt64(), 10)
	return &value
}

// routingState is a service's routing as currently recorded: on the API row
// when a create adopts one, in the prior state on an update.
type routingState struct {
	domain  *string
	port    *string
	exposed bool
}

// routingOf reads the recorded routing from the API row or from prior state.
func routingOf(current any) routingState {
	switch source := current.(type) {
	case *client.Service:
		return routingState{domain: source.CustomDomain, port: source.ExposedPort, exposed: source.Exposed}
	case *serviceResourceModel:
		return routingState{
			domain:  source.CustomDomain.ValueStringPointer(),
			port:    exposedPortString(source),
			exposed: !source.CustomDomain.IsNull(),
		}
	}
	panic(fmt.Sprintf("openship: unsupported routing source %T", current))
}

// routingPatch returns the routing fields to write so that the service's
// domain matches the configuration, and whether anything must be written.
//
// Only the domain the configuration declares is ever written or cleared. With
// no custom_domain the patch is empty, even when the platform has a domain
// for the service: that one was configured elsewhere and is not ours to
// remove. mayClear is therefore true only where the caller compares against
// prior state — the one case that proves the domain being removed is the one
// this configuration previously owned.
func routingPatch(plan *serviceResourceModel, current any, mayClear bool) (client.UpdateServiceBody, bool) {
	have := routingOf(current)
	var patch client.UpdateServiceBody

	if plan.CustomDomain.IsNull() {
		if !mayClear || have.domain == nil || *have.domain == "" {
			return patch, false
		}
		// The route set (attached by the caller from the live row) is what
		// actually removes the route; this clears the scalar primary so the
		// row's routing state says "no route" even where the set is not
		// consulted. Sending a replacement type (e.g. free) is refused —
		// every named route must carry a hostname.
		patch.Exposed = jsonBool(false)
		patch.CustomDomain = jsonNull
		return patch, true
	}

	sameDomain := have.domain != nil && *have.domain == plan.CustomDomain.ValueString()
	samePort := have.port != nil && exposedPortString(plan) != nil && *have.port == *exposedPortString(plan)
	if have.exposed && sameDomain && samePort {
		return patch, false
	}
	patch.Exposed = jsonBool(true)
	patch.DomainType = jsonString("custom")
	patch.CustomDomain = jsonString(plan.CustomDomain.ValueString())
	patch.ExposedPort = jsonString(*exposedPortString(plan))
	return patch, true
}

// JSON fragments for UpdateServiceBody's routing fields. An empty
// json.RawMessage is omitted; these are always sent verbatim.
var jsonNull = json.RawMessage(`null`)

func jsonString(value string) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

func jsonBool(value bool) json.RawMessage {
	if value {
		return json.RawMessage(`true`)
	}
	return json.RawMessage(`false`)
}

// findDomain returns the project's domain row for a hostname, or nil.
func (r *serviceResource) findDomain(ctx context.Context, projectID, hostname string) (*client.Domain, error) {
	domains, err := r.client.ListProjectDomains(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range domains {
		if strings.EqualFold(domains[i].Hostname, hostname) {
			return &domains[i], nil
		}
	}
	return nil, nil
}

// domainActive reports whether a hostname is serving: DNS verified and the
// certificate issued.
func domainActive(domain *client.Domain) bool {
	return domain.Verified && domain.SSLStatus == "active"
}

func applyDomain(model *serviceResourceModel, domain *client.Domain) {
	model.DomainStatus = types.StringValue(domain.Status)
	model.DomainVerified = types.BoolValue(domain.Verified)
	model.SSLStatus = types.StringValue(domain.SSLStatus)
	model.SSLIssuer = types.StringPointerValue(domain.SSLIssuer)
	model.SSLExpiresAt = types.StringPointerValue(domain.SSLExpiresAt)
}

func clearDomainObservation(model *serviceResourceModel) {
	model.DomainStatus = types.StringNull()
	model.DomainVerified = types.BoolNull()
	model.SSLStatus = types.StringNull()
	model.SSLIssuer = types.StringNull()
	model.SSLExpiresAt = types.StringNull()
}

// ensureDomainActive makes sure the configured domain is serving: the
// platform must have verified that the hostname resolves to this server and
// have issued a certificate for it. An active domain costs a single read.
// With no custom_domain there is nothing to observe.
//
// It runs after the service is written and deployed, so on any failure below
// the service itself is up and reachable on its published port; only the
// hostname is missing.
func (r *serviceResource) ensureDomainActive(ctx context.Context, diagnostics *diag.Diagnostics, model *serviceResourceModel) {
	if model.CustomDomain.IsNull() {
		clearDomainObservation(model)
		return
	}
	projectID := model.ProjectID.ValueString()
	hostname := model.CustomDomain.ValueString()

	domain, err := r.findDomain(ctx, projectID, hostname)
	if err != nil {
		diagnostics.AddError("Unable to read the domain", err.Error())
		return
	}
	if domain == nil {
		diagnostics.AddError(
			"The platform did not record the domain",
			fmt.Sprintf("The service is saved with custom_domain %q, but the platform has no domain record for it. Apply again; if this persists, check the service's domain settings in the dashboard.", hostname),
		)
		return
	}
	if domainActive(domain) {
		applyDomain(model, domain)
		return
	}

	// Ask the platform to verify it: it checks that the hostname resolves to
	// this server and requests the certificate. Tens of seconds when it works.
	result, verifyErr := r.client.VerifyDomain(ctx, domain.ID)

	if verifyErr != nil {
		var apiErr *client.APIError
		if errors.As(verifyErr, &apiErr) && apiErr.Status == http.StatusUnprocessableEntity {
			// The platform checked, and the answer is no. Asking again would
			// only repeat it within the same apply.
			domainVerificationFailed(diagnostics, hostname, apiErr.Message)
			return
		}
		// Unknown outcome: typically the request outlived the client's
		// timeout while the certificate was still being issued. Do not ask
		// again (that could start a second issuance); watch the record for
		// the rest of the budget instead.
		if watched := r.awaitDomainActive(ctx, diagnostics, projectID, hostname); watched != nil {
			applyDomain(model, watched)
		}
		return
	}

	// Refresh for the fields the verify result does not carry (issuer,
	// expiry).
	if refreshed, err := r.findDomain(ctx, projectID, hostname); err == nil && refreshed != nil {
		domain = refreshed
	}
	if !result.Verified || result.SSLStatus != "active" {
		if domainActive(domain) {
			applyDomain(model, domain)
			return
		}
		domainVerificationFailed(diagnostics, hostname, result.Message)
		return
	}
	applyDomain(model, domain)
}

func domainVerificationFailed(diagnostics *diag.Diagnostics, hostname, message string) {
	diagnostics.AddError(
		"Domain verification failed",
		fmt.Sprintf("The platform could not verify %q: %s\n"+
			"Make sure the hostname's DNS points at this server, then apply again. "+
			"The service itself is deployed and reachable on its published port.", hostname, message),
	)
}

// awaitDomainActive polls the domain record until it is active, the budget
// runs out, or the context is cancelled. Returns nil once a diagnostic has
// been added.
func (r *serviceResource) awaitDomainActive(ctx context.Context, diagnostics *diag.Diagnostics, projectID, hostname string) *client.Domain {
	deadline := time.Now().Add(domainVerifyBudget)
	ticker := time.NewTicker(domainPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			diagnostics.AddError(
				"Interrupted while waiting for the domain",
				fmt.Sprintf("The platform may still be issuing a certificate for %q; the next apply picks up the result.", hostname),
			)
			return nil
		case <-ticker.C:
		}

		domain, err := r.findDomain(ctx, projectID, hostname)
		if err != nil {
			diagnostics.AddError("Unable to read the domain", err.Error())
			return nil
		}
		if domain == nil {
			diagnostics.AddError(
				"The platform did not record the domain",
				fmt.Sprintf("There is no domain record for %q.", hostname),
			)
			return nil
		}
		if domainActive(domain) {
			return domain
		}
		if time.Now().After(deadline) {
			lastError := ""
			if domain.LastVerifyError != nil {
				lastError = *domain.LastVerifyError
			}
			diagnostics.AddError(
				"Domain verification timed out",
				fmt.Sprintf("%q is still not serving after %s (status %s, certificate %s). %s\n"+
					"The service itself is deployed. Fix the cause, then apply again.",
					hostname, domainVerifyBudget, domain.Status, domain.SSLStatus, lastError),
			)
			return nil
		}
	}
}

// observeDomain refreshes the computed domain attributes. Read must stay
// free of side effects, so this never verifies anything and never fails a
// plan: when the platform cannot answer, the previous values are kept and a
// warning says so.
func (r *serviceResource) observeDomain(ctx context.Context, diagnostics *diag.Diagnostics, model *serviceResourceModel) {
	if model.CustomDomain.IsNull() {
		clearDomainObservation(model)
		return
	}
	domain, err := r.findDomain(ctx, model.ProjectID.ValueString(), model.CustomDomain.ValueString())
	if err != nil {
		diagnostics.AddWarning("Unable to refresh the domain", err.Error())
		return
	}
	if domain == nil {
		clearDomainObservation(model)
		model.DomainStatus = types.StringValue("missing")
		return
	}
	applyDomain(model, domain)
}

// ─── Failure diagnostics ─────────────────────────────────────────────────────

var (
	ansiEscape     = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	failurePattern = regexp.MustCompile(`(?i)\b(fail(?:ed|ure|s|ing)?|error|never answered|refused|denied|timed out|unhealthy|cannot|unable to|not reachable|did not)\b`)
)

// failureLines extracts the lines of a deployment log that state why it
// failed, oldest first. The platform repeats some lines and colours others;
// both are removed. At most the last maxFailureLines are kept, so a long
// rollout cannot bury the summary that follows them.
func failureLines(entries []client.DeploymentLogEntry) []string {
	const (
		maxFailureLines = 6
		maxLineRunes    = 400
	)
	seen := map[string]bool{}
	lines := []string{}
	for _, entry := range entries {
		line := strings.TrimSpace(ansiEscape.ReplaceAllString(entry.Message, ""))
		if line == "" || seen[line] || !failurePattern.MatchString(line) {
			continue
		}
		seen[line] = true
		if runes := []rune(line); len(runes) > maxLineRunes {
			line = string(runes[:maxLineRunes]) + "…"
		}
		lines = append(lines, line)
	}
	if len(lines) > maxFailureLines {
		lines = lines[len(lines)-maxFailureLines:]
	}
	return lines
}

// findServiceByName returns the project's service with the given name, or
// nil. Names are unique per project, so a hit identifies the row a retried
// apply previously created.
func (r *serviceResource) findServiceByName(ctx context.Context, projectID, name string) (*client.Service, error) {
	services, err := r.client.ListProjectServices(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range services {
		if services[i].Name == name {
			return &services[i], nil
		}
	}
	return nil, nil
}

// serviceMatchesPlan reports whether an existing row's OpenTofu-owned fields
// match the plan, which makes adoption on retry safe: the row is the one this
// apply created before the state could be saved, not an unrelated service.
func serviceMatchesPlan(service *client.Service, plan *serviceResourceModel) bool {
	if service.Image == nil || *service.Image != plan.Image.ValueString() {
		return false
	}
	if planPorts := stringListValue(plan.Ports); planPorts != nil {
		if !nullableStringsEqual(service.Ports, planPorts) {
			return false
		}
	} else if len(service.Ports) > 0 {
		return false
	}
	if planCommand := plan.Command.ValueString(); !plan.Command.IsNull() {
		if service.Command == nil || *service.Command != planCommand {
			return false
		}
	}
	if planArgv := stringListValue(plan.CommandArgv); planArgv != nil {
		if !nullableStringsEqual(service.CommandArgv, planArgv) {
			return false
		}
	}
	return true
}

// applyService copies the API projection onto the model (shared by Read and
// post-write refresh).
func applyService(model *serviceResourceModel, service *client.Service) {
	model.ID = types.StringValue(service.ID)
	model.ProjectID = types.StringValue(service.ProjectID)
	model.Name = types.StringValue(service.Name)

	// Masked-aware environment: values the API masks on read are NOT drift —
	// keep what the configuration says instead of storing the sentinel.
	env := map[string]string{}
	if !model.Environment.IsNull() {
		for key, value := range environmentMapValue(model.Environment) {
			env[key] = value
		}
	}
	for key, value := range service.Environment {
		if value == maskedEnvSentinel {
			continue // keep the configured value already in env
		}
		if _, owned := env[key]; owned {
			env[key] = value
		}
	}
	if len(env) > 0 {
		mapped, diags := types.MapValueFrom(context.Background(), types.StringType, env)
		model.Environment = mapped
		_ = diags
	}

	if service.Image != nil {
		model.Image = types.StringValue(*service.Image)
	}
	if len(service.Ports) > 0 || !model.Ports.IsNull() {
		model.Ports = mirrorList(model.Ports, service.Ports)
	}
	if len(service.Volumes) > 0 || !model.Volumes.IsNull() {
		model.Volumes = mirrorList(model.Volumes, service.Volumes)
	}
	if service.Command != nil {
		model.Command = types.StringValue(*service.Command)
	}
	if len(service.CommandArgv) > 0 || !model.CommandArgv.IsNull() {
		model.CommandArgv = mirrorList(model.CommandArgv, service.CommandArgv)
	}
	// Additional public routes: mirror the live hostnames of the ports this
	// configuration owns — drift becomes visible, and a route the platform
	// dropped disappears from state so the next plan re-adds it. Ports this
	// configuration never named are not adopted.
	if !model.PublicEndpoints.IsNull() {
		list, diags := mirrorOwnedEndpoints(context.Background(), model.PublicEndpoints, service.PublicEndpoints)
		if !diags.HasError() {
			model.PublicEndpoints = list
		}
		// On an unreadable route set, keep the configured value unchanged:
		// fabricating null would plan a spurious removal of owned routes.
	}
	model.Readiness = applyReadiness(service.Advanced)
}

// refreshModel re-reads the service and applies the platform's view of it to
// the model. It returns the service row, or nil once a diagnostic was added.
func (r *serviceResource) refreshModel(ctx context.Context, diagnostics *diag.Diagnostics, model *serviceResourceModel) *client.Service {
	service, err := r.client.GetService(ctx, model.ProjectID.ValueString(), model.ID.ValueString())
	if err != nil {
		diagnostics.AddError("Unable to refresh openship_service after write", err.Error())
		return nil
	}
	applyService(model, service)
	return service
}

// ─── Additional public routes (multi-route services) ─────────────────────────

var publicEndpointAttrTypes = map[string]attr.Type{
	"port":          types.Int64Type,
	"custom_domain": types.StringType,
}

// endpointsFromModel reads the configured public_endpoints list into route
// configs. Null ⇒ nil.
func endpointsFromModel(ctx context.Context, list types.List) ([]publicEndpointConfig, diag.Diagnostics) {
	if list.IsNull() || list.IsUnknown() {
		return nil, nil
	}
	var models []publicEndpointModel
	diags := list.ElementsAs(ctx, &models, false)
	if diags.HasError() {
		return nil, diags
	}
	configs := make([]publicEndpointConfig, 0, len(models))
	for _, m := range models {
		configs = append(configs, publicEndpointConfig{
			Port:         m.Port.ValueInt64(),
			CustomDomain: m.CustomDomain.ValueString(),
		})
	}
	return configs, nil
}

// endpointsProblem returns the plan-time validation message for a
// public_endpoints configuration, or "" when it is valid.
func endpointsProblem(plan *serviceResourceModel, configs []publicEndpointConfig) string {
	if len(configs) == 0 {
		return ""
	}
	if !routingConfigured(plan) {
		return "public_endpoints requires the primary route: set custom_domain and exposed_port too."
	}
	for _, ep := range configs {
		if plan.ExposedPort.ValueInt64() == ep.Port {
			return fmt.Sprintf("public_endpoints port %d is the primary route's port — the primary is custom_domain/exposed_port; public_endpoints is for additional ports.", ep.Port)
		}
	}
	for i := range configs {
		for j := i + 1; j < len(configs); j++ {
			if configs[i].Port == configs[j].Port {
				return fmt.Sprintf("public_endpoints has two routes on port %d — one route per port.", configs[i].Port)
			}
		}
	}
	return ""
}

// endpointsActive reports whether this apply involves the route set at all:
// configured endpoints (either side), or a primary clear whose set entry
// must be subtracted.
func endpointsActive(plan, state *serviceResourceModel) bool {
	return !plan.PublicEndpoints.IsNull() || !state.PublicEndpoints.IsNull() ||
		(plan.CustomDomain.IsNull() && !state.CustomDomain.IsNull())
}

// mirrorOwnedEndpoints refreshes the configured routes' hostnames from the
// live set: same port → the live hostname (drift becomes visible); a route
// the platform dropped disappears from state, so the next plan re-adds it —
// drift that repairs itself.
func mirrorOwnedEndpoints(ctx context.Context, configList types.List, liveRaw json.RawMessage) (types.List, diag.Diagnostics) {
	if configList.IsNull() || configList.IsUnknown() {
		return configList, nil
	}
	var diags diag.Diagnostics
	configs, d := endpointsFromModel(ctx, configList)
	diags.Append(d...)
	if diags.HasError() {
		return configList, diags
	}
	live, err := parseEndpointSet(liveRaw)
	if err != nil {
		diags.AddError("Unable to read the service's route set", err.Error())
		return configList, diags
	}
	models := make([]publicEndpointModel, 0, len(configs))
	for _, cfg := range configs {
		for _, entry := range live {
			port, ok := entryPort(entry)
			if ok && port == cfg.Port {
				models = append(models, publicEndpointModel{
					Port:         types.Int64Value(cfg.Port),
					CustomDomain: types.StringValue(stringField(entry, "customDomain")),
				})
				break
			}
		}
	}
	list, d := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: publicEndpointAttrTypes}, models)
	diags.Append(d...)
	return list, diags
}

// endpointsPatch builds the route set this apply must write, given the plan,
// the prior state, and the live row.
//
//   - the configured primary is always upsert first (its values project over
//     the scalar columns — ordering is the whole game with route sets);
//   - configured secondary routes are upserted;
//   - routes the prior state owned but the plan no longer has are removed;
//   - the live primary's entry is removed when the plan moves or clears the
//     primary (the upsert above re-adds it at the new address);
//   - every other live entry is preserved verbatim.
//
// Returns (nil, false, nil) when the live set already matches — no write.
func endpointsPatch(
	plan *serviceResourceModel,
	state *serviceResourceModel, // nil on create: no prior state owns anything
	live *client.Service,
) (json.RawMessage, bool, diag.Diagnostics) {
	ctx := context.Background()
	var diags diag.Diagnostics
	planEPs, d := endpointsFromModel(ctx, plan.PublicEndpoints)
	diags.Append(d...)
	var stateEPs []publicEndpointConfig
	if state != nil {
		var d2 diag.Diagnostics
		stateEPs, d2 = endpointsFromModel(ctx, state.PublicEndpoints)
		diags.Append(d2...)
	}
	if diags.HasError() {
		return nil, false, diags
	}

	removePorts := map[int64]bool{}
	for _, ep := range stateEPs {
		removePorts[ep.Port] = true
	}
	upserts := make([]map[string]any, 0, 1+len(planEPs))
	if routingConfigured(plan) {
		upserts = append(upserts, entryJSON(plan.ExposedPort.ValueInt64(), plan.CustomDomain.ValueString()))
	} else if live.ExposedPort != nil {
		// The primary is being cleared: its live entry must leave the set
		// with everything else this configuration owned.
		if port, err := strconv.ParseInt(*live.ExposedPort, 10, 64); err == nil {
			removePorts[port] = true
		}
	}
	for _, ep := range planEPs {
		upserts = append(upserts, entryJSON(ep.Port, ep.CustomDomain))
	}

	set, changed, err := mergeEndpointSet(live.PublicEndpoints, removePorts, upserts)
	if err != nil {
		diags.AddError("Unable to merge the service's route set", err.Error())
		return nil, false, diags
	}
	return set, changed, diags
}

// ─── Convergence after a write ───────────────────────────────────────────────

// maxWriteAttempts bounds how often the provider writes the same
// configuration before it gives up and lets OpenTofu report the mismatch.
const maxWriteAttempts = 2

// ownedPatch is everything the configuration owns except the environment and
// the routing, which follow their own ownership rules and are added by the
// caller.
//
// A list the configuration sets is always sent, empty or not: an empty list
// clears the field upstream. A field the configuration omits is not sent at
// all, so a value set elsewhere is left alone.
func ownedPatch(desired *serviceResourceModel) client.UpdateServiceBody {
	patch := client.UpdateServiceBody{
		Name:  desired.Name.ValueStringPointer(),
		Image: desired.Image.ValueStringPointer(),
	}
	if !desired.Ports.IsNull() {
		patch.Ports = client.StringListOf(stringListValue(desired.Ports))
	}
	if !desired.Command.IsNull() {
		patch.Command = desired.Command.ValueStringPointer()
	}
	if !desired.CommandArgv.IsNull() {
		patch.CommandArgv = client.StringListOf(stringListValue(desired.CommandArgv))
	}
	if !desired.Volumes.IsNull() {
		patch.Volumes = client.StringListOf(stringListValue(desired.Volumes))
	}
	// Readiness: merged into the advanced blob; null clears this one key.
	patch.Advanced = map[string]any{"readiness": readinessPayload(desired)}
	return patch
}

func applyRouting(patch *client.UpdateServiceBody, routing client.UpdateServiceBody) {
	patch.Exposed = routing.Exposed
	patch.DomainType = routing.DomainType
	patch.CustomDomain = routing.CustomDomain
	patch.ExposedPort = routing.ExposedPort
	patch.PublicEndpoints = routing.PublicEndpoints
}

// ownedFieldsDiffer names the fields the configuration sets on which the
// platform's view does not match it. A field the configuration leaves unset
// is never a difference, whatever the platform holds: it belongs to someone
// else.
func ownedFieldsDiffer(current, desired *serviceResourceModel) []string {
	var differences []string
	if !desired.Image.IsNull() && !current.Image.Equal(desired.Image) {
		differences = append(differences, "image")
	}
	if !desired.Ports.IsNull() && !current.Ports.Equal(desired.Ports) {
		differences = append(differences, "ports")
	}
	if !desired.CommandArgv.IsNull() && !current.CommandArgv.Equal(desired.CommandArgv) {
		differences = append(differences, "command_argv")
	}
	if !desired.Volumes.IsNull() && !current.Volumes.Equal(desired.Volumes) {
		differences = append(differences, "volumes")
	}
	// Additional public routes: `current` was already mirrored to carry the
	// live values of the ports this configuration owns, so a plain equality
	// is exactly the convergence question. Routes on other ports never
	// entered `current` and can never cause a difference.
	if !desired.PublicEndpoints.IsNull() && !current.PublicEndpoints.Equal(desired.PublicEndpoints) {
		differences = append(differences, "public_endpoints")
	}
	if !desired.Command.IsNull() && !current.Command.Equal(desired.Command) {
		differences = append(differences, "command")
	}
	return differences
}

// deployAndConverge deploys the service and makes sure the platform's row
// says what the configuration says.
//
// On entry model holds the intended configuration; on return it holds the
// platform's view of the service. priorState is the resource's state before
// the apply, which is what proves a key or a domain is ours to remove, or nil
// on create.
//
// This is a loop for one reason. A deployment of a project writes every
// service row of that project back from the snapshot taken when the
// deployment was admitted, so when one apply updates several services, a
// sibling's rollout can overwrite this service's fresh write with the value
// it had a moment earlier. Once that rollout is over nothing is left in
// flight to do it again, so the write is repeated and the service redeployed.
//
// If the row still does not match after the last attempt, model is left
// holding the platform's view. OpenTofu then refuses the result, which is the
// outcome that is wanted: a write the platform did not keep must never be
// recorded as if it had been.
func (r *serviceResource) deployAndConverge(ctx context.Context, diagnostics *diag.Diagnostics, model *serviceResourceModel, priorState *serviceResourceModel) {
	intended := *model
	service := r.deployAndRefresh(ctx, diagnostics, model)
	if service == nil {
		return
	}

	for attempt := 1; ; attempt++ {
		differences := ownedFieldsDiffer(model, &intended)
		if len(differences) == 0 {
			return
		}
		if attempt >= maxWriteAttempts {
			diagnostics.AddWarning(
				"The platform did not keep this configuration",
				fmt.Sprintf("After %d attempts the platform still reports different values for %s. This apply is reported as failed; applying again repeats the write.", attempt, strings.Join(differences, ", ")),
			)
			return
		}

		diagnostics.AddWarning(
			"Rewriting a change another rollout overwrote",
			fmt.Sprintf("A deployment of this project was admitted before this service's change was saved, and wrote the older value back over it (%s). "+
				"The change is written again and the service redeployed.", strings.Join(differences, ", ")),
		)

		patch := ownedPatch(&intended)
		if priorState != nil {
			patch.Environment = environmentPatch(&intended, priorState)
			if routing, needed := routingPatch(&intended, priorState, true); needed {
				applyRouting(&patch, routing)
			}
		} else if routing, needed := routingPatch(&intended, service, false); needed {
			applyRouting(&patch, routing)
		}
		if _, err := r.client.UpdateService(ctx, intended.ProjectID.ValueString(), intended.ID.ValueString(), patch); err != nil {
			diagnostics.AddError("Unable to rewrite openship_service", err.Error())
			return
		}

		service = r.deployAndRefresh(ctx, diagnostics, model)
		if service == nil {
			return
		}
	}
}

// deployAndRefresh runs one rollout and re-reads the row into model.
func (r *serviceResource) deployAndRefresh(ctx context.Context, diagnostics *diag.Diagnostics, model *serviceResourceModel) *client.Service {
	r.deployAndAwait(ctx, diagnostics, model.ProjectID.ValueString(), model.ID.ValueString(), deploymentWaitBudget)
	if diagnostics.HasError() {
		return nil
	}
	return r.refreshModel(ctx, diagnostics, model)
}

// environmentPatch builds the merge payload: configured keys upserted,
// previously-owned keys removed with null. Keys this configuration never
// owned are absent from the payload and therefore untouched upstream.
func environmentPatch(plan, state *serviceResourceModel) map[string]*string {
	patch := map[string]*string{}
	for key, value := range environmentMapValue(plan.Environment) {
		valueCopy := value
		patch[key] = &valueCopy
	}
	if !state.Environment.IsNull() {
		for key := range environmentMapValue(state.Environment) {
			if _, stillConfigured := patch[key]; !stillConfigured {
				patch[key] = nil // remove exactly this owned key
			}
		}
	}
	if len(patch) == 0 {
		return nil
	}
	return patch
}

// readinessAdvanced renders the advanced blob for a create payload (nil when
// the readiness block is absent so nothing compose-owned is disturbed).
func readinessAdvanced(readiness *readinessModel) map[string]any {
	if readiness == nil || readiness.Port.IsNull() && readiness.Path.IsNull() && readiness.Enabled.IsNull() && readiness.TimeoutSeconds.IsNull() && readiness.Stabilization.IsNull() && readiness.StabilizationSeconds.IsNull() && readiness.OnFailure.IsNull() {
		return nil
	}
	block := map[string]any{}
	if !readiness.Enabled.IsNull() {
		block["enabled"] = readiness.Enabled.ValueBool()
	}
	if !readiness.Path.IsNull() {
		block["path"] = readiness.Path.ValueString()
	}
	if !readiness.Port.IsNull() {
		block["port"] = readiness.Port.ValueInt64()
	}
	if !readiness.TimeoutSeconds.IsNull() {
		block["timeoutSeconds"] = readiness.TimeoutSeconds.ValueInt64()
	}
	if !readiness.Stabilization.IsNull() {
		block["stabilization"] = readiness.Stabilization.ValueBool()
	}
	if !readiness.StabilizationSeconds.IsNull() {
		block["stabilizationSeconds"] = readiness.StabilizationSeconds.ValueInt64()
	}
	if !readiness.OnFailure.IsNull() {
		block["onFailure"] = readiness.OnFailure.ValueString()
	}
	return map[string]any{"readiness": block}
}

// readinessPayload renders the advanced blob for an update: the readiness
// sub-object, or null when the block left the configuration (advanced merges
// per key; null removes exactly this key).
func readinessPayload(plan *serviceResourceModel) any {
	if advanced := readinessAdvanced(plan.Readiness); advanced != nil {
		return advanced["readiness"]
	}
	return nil
}

// applyReadiness parses the API's advanced blob back into the model. It
// returns nil when the service carries no readiness gate, so the state holds
// null for the block — the same value a configuration without the block
// plans, which keeps a refresh and an import free of spurious diffs.
func applyReadiness(advanced map[string]any) *readinessModel {
	raw, ok := advanced["readiness"].(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	model := &readinessModel{
		Enabled:              types.BoolNull(),
		Path:                 types.StringNull(),
		Port:                 types.Int64Null(),
		TimeoutSeconds:       types.Int64Null(),
		Stabilization:        types.BoolNull(),
		StabilizationSeconds: types.Int64Null(),
		OnFailure:            types.StringNull(),
	}
	if v, ok := raw["enabled"].(bool); ok {
		model.Enabled = types.BoolValue(v)
	}
	if v, ok := raw["path"].(string); ok {
		model.Path = types.StringValue(v)
	}
	if v, ok := raw["port"].(float64); ok {
		model.Port = types.Int64Value(int64(v))
	}
	if v, ok := raw["timeoutSeconds"].(float64); ok {
		model.TimeoutSeconds = types.Int64Value(int64(v))
	}
	if v, ok := raw["stabilization"].(bool); ok {
		model.Stabilization = types.BoolValue(v)
	}
	if v, ok := raw["stabilizationSeconds"].(float64); ok {
		model.StabilizationSeconds = types.Int64Value(int64(v))
	}
	if v, ok := raw["onFailure"].(string); ok {
		model.OnFailure = types.StringValue(v)
	}
	return model
}

// environmentMapValue materializes a types.Map into a plain map. Unknown
// values are skipped (they cannot be sent).
func environmentMapValue(value types.Map) map[string]string {
	result := map[string]string{}
	if value.IsNull() || value.IsUnknown() {
		return result
	}
	for key, element := range value.Elements() {
		if stringVal, ok := element.(types.String); ok && !stringVal.IsUnknown() {
			result[key] = stringVal.ValueString()
		}
	}
	return result
}

// stringListValue materializes a types.List of strings; nil when null.
func stringListValue(value types.List) []string {
	if value.IsNull() || value.IsUnknown() {
		return nil
	}
	var result []string
	for _, element := range value.Elements() {
		if stringVal, ok := element.(types.String); ok && !stringVal.IsUnknown() {
			result = append(result, stringVal.ValueString())
		}
	}
	return result
}

// mirrorList records what the platform reports for a list the provider owns.
//
// The report is authoritative. If the platform says the list is empty, the
// state says so too, even when the configuration asked for something else:
// OpenTofu then fails the apply ("inconsistent result") or shows the
// difference on the next plan, and the next apply repairs it. Keeping the
// configured value here instead once hid a write the platform had not kept,
// and the plan reported no changes while the running service differed.
//
// An empty report keeps the shape the resource already had: an empty list
// when it had a list, null when it never had one (a fresh import). Turning an
// explicit [] into null would itself read as a difference.
func mirrorList(current types.List, reported []*string) types.List {
	if len(reported) > 0 {
		return stringListOrNull(reported)
	}
	if current.IsNull() {
		return types.ListNull(types.StringType)
	}
	return stringListOrNull(nil) // an empty list, which is what was reported
}

// stringListOrNull wraps plain strings back into a framework list.
func stringListOrNull(values []*string) types.List {
	elements := make([]types.String, 0, len(values))
	for _, value := range values {
		if value != nil {
			elements = append(elements, types.StringValue(*value))
		}
	}
	list, diags := types.ListValueFrom(context.Background(), types.StringType, elements)
	if diags.HasError() {
		return types.ListNull(types.StringType)
	}
	return list
}

// nullableStringsEqual compares API nullable string arrays with plain arrays.
func nullableStringsEqual(actual []*string, expected []string) bool {
	if len(actual) != len(expected) {
		return false
	}
	for i, value := range actual {
		if value == nil || *value != expected[i] {
			return false
		}
	}
	return true
}
