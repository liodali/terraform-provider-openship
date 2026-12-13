package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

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
	_ resource.Resource                = (*projectResource)(nil)
	_ resource.ResourceWithConfigure   = (*projectResource)(nil)
	_ resource.ResourceWithImportState = (*projectResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*projectResource)(nil)
)

// NewProjectResource returns the openship_project resource.
func NewProjectResource() resource.Resource {
	return &projectResource{}
}

type projectResource struct {
	client *client.Client
}

// projectResourceModel maps the openship_project resource.
type projectResourceModel struct {
	ID                 types.String `tfsdk:"id"`
	Name               types.String `tfsdk:"name"`
	Slug               types.String `tfsdk:"slug"`
	ServerID           types.String `tfsdk:"server_id"`
	CreatedAt          types.String `tfsdk:"created_at"`
	ActiveDeploymentID types.String `tfsdk:"active_deployment_id"`
}

// Metadata sets the resource type name: `resource "openship_project"`.
func (r *projectResource) Metadata(_ context.Context, request resource.MetadataRequest, response *resource.MetadataResponse) {
	response.TypeName = request.ProviderTypeName + "_project"
}

// Schema declares OpenTofu-owned project fields. Attributes Openship or the
// dashboard own (scale, deployments, domains) are deliberately absent —
// field ownership is defined in plan §4.
func (r *projectResource) Schema(_ context.Context, _ resource.SchemaRequest, response *resource.SchemaResponse) {
	response.Schema = schema.Schema{
		Description: "A project on an existing Openship-connected server. Created through the idempotent " +
			"`POST /projects/ensure` operation; the destination server is immutable once created.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:    true,
				Description: "Stable Openship project ID.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Project name (unique per organization, drives the free subdomain slug).",
			},
			"slug": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Override the auto-generated slug (the free subdomain label). Read back from the server when omitted.",
			},
			"server_id": schema.StringAttribute{
				Required:    true,
				Description: "Existing connected server (data.openship_server.id). Immutable: changing it is refused at plan time (plan §7).",
			},
			"created_at": schema.StringAttribute{
				Computed:    true,
				Description: "Creation timestamp reported by Openship.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"active_deployment_id": schema.StringAttribute{
				Computed:    true,
				Description: "Currently active deployment, when one exists (observation only).",
			},
		},
	}
}

// Configure receives the shared API client from provider.Configure.
func (r *projectResource) Configure(_ context.Context, request resource.ConfigureRequest, response *resource.ConfigureResponse) {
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

// ModifyPlan refuses a destination change at plan time instead of silently
// forcing replacement (which would destroy the application). Migration is a
// separately designed feature (plan §7 refresh/import rules).
func (r *projectResource) ModifyPlan(ctx context.Context, request resource.ModifyPlanRequest, response *resource.ModifyPlanResponse) {
	if request.State.Raw.IsNull() || request.Config.Raw.IsNull() {
		return
	}
	var config, state projectResourceModel
	response.Diagnostics.Append(request.Config.Get(ctx, &config)...)
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}
	if config.ServerID.IsNull() || state.ServerID.IsNull() {
		return
	}
	if !config.ServerID.Equal(state.ServerID) {
		response.Diagnostics.AddError(
			"Changing server_id is not supported",
			fmt.Sprintf("The destination of project %q (id %s) cannot change from %s to %s. "+
				"Create a new openship_project on the target server and migrate the application instead; "+
				"this provider will never destroy an application to satisfy a plan.",
				state.Name.ValueString(), state.ID.ValueString(), state.ServerID.ValueString(), config.ServerID.ValueString()),
		)
	}
}

// Create persists the project through the idempotent ensure operation. A
// retried create converges on the same project instead of creating a
// duplicate (findings Q4). Silent adoption of an unexpected existing project
// is REFUSED: the user must import it explicitly.
func (r *projectResource) Create(ctx context.Context, request resource.CreateRequest, response *resource.CreateResponse) {
	var plan projectResourceModel
	response.Diagnostics.Append(request.Plan.Get(ctx, &plan)...)
	if response.Diagnostics.HasError() {
		return
	}

	body := client.EnsureProjectBody{
		Name:     plan.Name.ValueString(),
		ServerID: plan.ServerID.ValueString(),
	}
	if !plan.Slug.IsNull() {
		body.Slug = plan.Slug.ValueString()
	}

	result, err := r.client.EnsureProject(ctx, body)
	if err != nil {
		response.Diagnostics.AddError("Unable to create openship_project", err.Error())
		return
	}
	if !result.Created {
		response.Diagnostics.AddError(
			"Project already exists",
			fmt.Sprintf("A project named %q already exists (id %s). Import it instead of adopting silently:\n\n"+
				"  tofu import openship_project.<address> %s\n\n"+
				"Then align the configuration with its current state and review the first plan.",
				plan.Name.ValueString(), result.ProjectID, result.ProjectID),
		)
		return
	}

	plan.ID = types.StringValue(result.ProjectID)
	r.refreshModel(ctx, &response.Diagnostics, &plan)
	if response.Diagnostics.HasError() {
		return
	}
	response.Diagnostics.Append(response.State.Set(ctx, &plan)...)
}

// Read refreshes state. It is side-effect-free: it never deploys, accepts
// drift, or repairs anything (plan §4). Authorized absence (404) removes the
// resource from state; permission and network errors NEVER do.
func (r *projectResource) Read(ctx context.Context, request resource.ReadRequest, response *resource.ReadResponse) {
	var state projectResourceModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}

	project, err := r.client.GetProject(ctx, state.ID.ValueString())
	if err != nil {
		if errors.Is(err, client.ErrNotFound) {
			response.State.RemoveResource(ctx)
			return
		}
		response.Diagnostics.AddError("Unable to refresh openship_project", err.Error())
		return
	}
	if project.DeletionInProgress {
		response.Diagnostics.AddWarning(
			"Project deletion in progress",
			fmt.Sprintf("Project %s is currently being deleted outside this apply; the next plan will reflect the outcome.", project.ID),
		)
	}

	applyProject(&state, project)
	response.Diagnostics.Append(response.State.Set(ctx, &state)...)
}

// Update patches ONLY OpenTofu-owned fields (name, slug). The upstream PATCH
// merges per field, so dashboard-owned settings are never sent or cleared.
// server_id never changes (ModifyPlan refuses it; the upstream PATCH would
// reject it too — it is create-only).
func (r *projectResource) Update(ctx context.Context, request resource.UpdateRequest, response *resource.UpdateResponse) {
	var plan, state projectResourceModel
	response.Diagnostics.Append(request.Plan.Get(ctx, &plan)...)
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}

	body := client.UpdateProjectBody{Name: plan.Name.ValueStringPointer()}
	if !plan.Slug.IsNull() {
		body.Slug = plan.Slug.ValueStringPointer()
	}

	if _, err := r.client.UpdateProject(ctx, state.ID.ValueString(), body); err != nil {
		response.Diagnostics.AddError("Unable to update openship_project", err.Error())
		return
	}

	r.refreshModel(ctx, &response.Diagnostics, &plan)
	if response.Diagnostics.HasError() {
		return
	}
	response.Diagnostics.Append(response.State.Set(ctx, &plan)...)
}

// Delete refuses while ANY service row still exists under the project — rows
// OpenTofu manages are deleted first by the graph, so any remainder is
// unmanaged (dashboard-created) and must never cascade (plan §7; findings Q6).
// Persistent data is preserved by default: wipeVolumes is never sent.
func (r *projectResource) Delete(ctx context.Context, request resource.DeleteRequest, response *resource.DeleteResponse) {
	var state projectResourceModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}

	services, err := r.client.ListProjectServices(ctx, state.ID.ValueString())
	if err != nil && !errors.Is(err, client.ErrNotFound) {
		// A permission or network failure must NOT be interpreted as
		// permission to delete (plan §7).
		response.Diagnostics.AddError("Unable to verify openship_project children before delete", err.Error())
		return
	}
	if len(services) > 0 {
		names := make([]string, 0, len(services))
		for _, service := range services {
			names = append(names, service.Name)
		}
		response.Diagnostics.AddError(
			"Project still has services",
			fmt.Sprintf("openship_project %q (id %s) still contains services managed outside this configuration: %s.\n"+
				"Delete or import them first (openship_service resources, or the dashboard), then retry the destroy. "+
				"This provider refuses cascading deletion of services it does not manage.",
				state.Name.ValueString(), state.ID.ValueString(), strings.Join(names, ", ")),
		)
		return
	}

	result, err := r.client.DeleteProject(ctx, state.ID.ValueString())
	if err != nil {
		if errors.Is(err, client.ErrNotFound) {
			// Already deleted (the upstream delete is idempotent); state can go.
			return
		}
		response.Diagnostics.AddError("Unable to delete openship_project", err.Error())
		return
	}
	if !result.OK {
		// e.g. PROJECT_HAS_ACTIVE_WORK: state is kept so nothing is orphaned.
		response.Diagnostics.AddError(
			"Openship refused the project deletion",
			fmt.Sprintf("%s\nResolve the reported active work and retry the destroy; nothing was deleted.", result.Message),
		)
	}
}

// ImportState adopts an existing project by its stable ID. The subsequent
// Read refreshes every attribute; importing never triggers a deployment
// (plan §7 refresh/import rules).
func (r *projectResource) ImportState(ctx context.Context, request resource.ImportStateRequest, response *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), request, response)
}

// refreshModel re-reads the project and applies computed values to the model.
func (r *projectResource) refreshModel(ctx context.Context, diagnostics *diag.Diagnostics, model *projectResourceModel) {
	project, err := r.client.GetProject(ctx, model.ID.ValueString())
	if err != nil {
		diagnostics.AddError("Unable to refresh openship_project after write", err.Error())
		return
	}
	applyProject(model, project)
}

// applyProject copies the API projection onto the model (shared by Read and
// post-write refresh).
func applyProject(model *projectResourceModel, project *client.Project) {
	model.Name = types.StringValue(project.Name)
	model.Slug = types.StringValue(project.Slug)
	if project.ServerID != nil {
		model.ServerID = types.StringValue(*project.ServerID)
	}
	model.CreatedAt = types.StringValue(project.CreatedAt)
	model.ActiveDeploymentID = stringOrNull(project.ActiveDeploymentID)
}
