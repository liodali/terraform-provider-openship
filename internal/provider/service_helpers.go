package provider

import (
	"context"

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
		Exposed:     false, // routing/domains are a separately scoped follow-up (plan §8)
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
	if !plan.Environment.IsNull() {
		body.Environment = environmentMapValue(plan.Environment)
	}
	if advanced := readinessAdvanced(plan.Readiness); advanced != nil {
		body.Advanced = advanced
	}
	if len(body.Environment) == 0 {
		body.Environment = nil
	}
	return body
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
	if len(service.Ports) > 0 {
		model.Ports = stringListOrNull(service.Ports)
	}
	if service.Command != nil {
		model.Command = types.StringValue(*service.Command)
	}
	if len(service.CommandArgv) > 0 {
		model.CommandArgv = stringListOrNull(service.CommandArgv)
	}
	model.Readiness = applyReadiness(service.Advanced)
}

// refreshModel re-reads the service and applies computed values to the model.
func (r *serviceResource) refreshModel(ctx context.Context, diagnostics *diag.Diagnostics, model *serviceResourceModel) {
	service, err := r.client.GetService(ctx, model.ProjectID.ValueString(), model.ID.ValueString())
	if err != nil {
		diagnostics.AddError("Unable to refresh openship_service after write", err.Error())
		return
	}
	applyService(model, service)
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
