package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/liodali/terraform-provider-openship/internal/client"
)

// backupPolicyResource manages one backup schedule: a project (or a single
// service of it) backed up to a destination on a cron schedule, with
// retention. At most one active policy per (project, service) — the
// service-less row is the project default. Deleting the resource disables
// and removes the policy; existing backup history stays at the destination.
type backupPolicyResource struct {
	client *client.Client
}

func NewBackupPolicyResource() resource.Resource {
	return &backupPolicyResource{}
}

func (r *backupPolicyResource) Metadata(_ context.Context, request resource.MetadataRequest, response *resource.MetadataResponse) {
	response.TypeName = request.ProviderTypeName + "_backup_policy"
}

func (r *backupPolicyResource) Schema(_ context.Context, _ resource.SchemaRequest, response *resource.SchemaResponse) {
	response.Schema = schema.Schema{
		Description: "A backup schedule for a project or one of its services: destination, cron, retention and payload. " +
			"At most one active policy per (project, service) — the platform enforces it. Deleting this resource removes " +
			"the policy but keeps backup history at the destination according to its retention.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"project_id": schema.StringAttribute{
				Required:    true,
				Description: "Parent openship_project.id.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"service_id": schema.StringAttribute{
				Optional: true,
				Description: "Back up only this service (a per-service override policy). Omit for the project-level default. " +
					"Immutable: a policy cannot move between services.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"destination_id": schema.StringAttribute{
				Required:    true,
				Description: "openship_backup_destination.id that receives the backups.",
			},
			"enabled": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Paused policies keep their schedule but run nothing.",
			},
			"cron_expression": schema.StringAttribute{
				Optional:    true,
				Description: "Standard 5-field cron expression. Omit for a manual-only policy (dashboard/run trigger).",
			},
			"trigger_on_pre_deploy": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
				Description: "Run a backup automatically before each new deployment lands.",
			},
			"retain_count": schema.Int64Attribute{
				Optional:    true,
				Description: "Keep at most this many successful runs (platform default: 7).",
			},
			"retain_days": schema.Int64Attribute{
				Optional:    true,
				Description: "Delete runs older than this many days.",
			},
			"payload_kind": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString("auto"),
				Description: "Backup producer: `auto` picks per workload (volume backups for compose services), or an explicit producer kind.",
			},
			"pre_hook": schema.StringAttribute{
				Optional:    true,
				Description: "Command to run inside the workload before snapshotting (e.g. a database dump/lock).",
			},
			"post_hook": schema.StringAttribute{
				Optional:    true,
				Description: "Command to run inside the workload after snapshotting.",
			},
			"webhook_token": schema.StringAttribute{
				Computed:    true,
				Description: "Token for the policy's webhook trigger (present when the policy was created with a webhook).",
			},
		},
	}
}

func (r *backupPolicyResource) Configure(_ context.Context, request resource.ConfigureRequest, response *resource.ConfigureResponse) {
	if request.ProviderData == nil {
		return
	}
	client, ok := request.ProviderData.(*client.Client)
	if !ok {
		response.Diagnostics.AddError(
			"Unexpected provider data type",
			fmt.Sprintf("Expected *client.Client, got %T — report this bug.", request.ProviderData),
		)
		return
	}
	r.client = client
}

type backupPolicyModel struct {
	ID                 types.String `tfsdk:"id"`
	ProjectID          types.String `tfsdk:"project_id"`
	ServiceID          types.String `tfsdk:"service_id"`
	DestinationID      types.String `tfsdk:"destination_id"`
	Enabled            types.Bool   `tfsdk:"enabled"`
	CronExpression     types.String `tfsdk:"cron_expression"`
	TriggerOnPreDeploy types.Bool   `tfsdk:"trigger_on_pre_deploy"`
	RetainCount        types.Int64  `tfsdk:"retain_count"`
	RetainDays         types.Int64  `tfsdk:"retain_days"`
	PayloadKind        types.String `tfsdk:"payload_kind"`
	PreHook            types.String `tfsdk:"pre_hook"`
	PostHook           types.String `tfsdk:"post_hook"`
	WebhookToken       types.String `tfsdk:"webhook_token"`
}

func policyBody(plan *backupPolicyModel, forCreate bool) *client.BackupPolicyWrite {
	body := &client.BackupPolicyWrite{}
	if forCreate && !plan.ServiceID.IsNull() {
		body.ServiceID = strPtr2(plan.ServiceID.ValueString())
	}
	if !plan.CronExpression.IsNull() {
		body.CronExpression = strPtr2(plan.CronExpression.ValueString())
	}
	if !plan.TriggerOnPreDeploy.IsNull() {
		v := plan.TriggerOnPreDeploy.ValueBool()
		body.TriggerOnPreDeploy = &v
	}
	if !plan.RetainCount.IsNull() {
		v := plan.RetainCount.ValueInt64()
		body.RetainCount = &v
	}
	if !plan.RetainDays.IsNull() {
		v := plan.RetainDays.ValueInt64()
		body.RetainDays = &v
	}
	if !plan.PayloadKind.IsNull() {
		body.PayloadKind = strPtr2(plan.PayloadKind.ValueString())
	}
	if !plan.PreHook.IsNull() {
		body.PreHook = strPtr2(plan.PreHook.ValueString())
	}
	if !plan.PostHook.IsNull() {
		body.PostHook = strPtr2(plan.PostHook.ValueString())
	}
	if !plan.Enabled.IsNull() {
		v := plan.Enabled.ValueBool()
		body.Enabled = &v
	}
	if !plan.DestinationID.IsNull() {
		body.DestinationID = strPtr2(plan.DestinationID.ValueString())
	}
	return body
}

func mirrorPolicy(model *backupPolicyModel, policy *client.BackupPolicy) {
	model.ID = types.StringValue(policy.ID)
	if policy.ServiceID != nil {
		model.ServiceID = types.StringValue(*policy.ServiceID)
	}
	model.DestinationID = types.StringValue(policy.DestinationID)
	model.Enabled = types.BoolValue(policy.Enabled)
	model.CronExpression = nullableString(policy.CronExpression)
	model.TriggerOnPreDeploy = types.BoolValue(policy.TriggerOnPreDeploy)
	model.RetainCount = nullableInt(policy.RetainCount)
	model.RetainDays = nullableInt(policy.RetainDays)
	model.PayloadKind = types.StringValue(policy.PayloadKind)
	model.PreHook = nullableString(policy.PreHook)
	model.PostHook = nullableString(policy.PostHook)
	model.WebhookToken = nullableString(policy.WebhookToken)
}

func nullableInt(value *int64) types.Int64 {
	if value == nil {
		return types.Int64Null()
	}
	return types.Int64Value(*value)
}

// findPolicyByID re-reads the project's policies and returns the matching
// one — the API has no policy-by-id read, only the project list.
func (r *backupPolicyResource) findPolicyByID(ctx context.Context, diagnostics *diag.Diagnostics, projectID, policyID string) *client.BackupPolicy {
	policies, err := r.client.ListBackupPolicies(ctx, projectID)
	if err != nil {
		diagnostics.AddError("Unable to list backup policies", err.Error())
		return nil
	}
	for i := range policies {
		if policies[i].ID == policyID {
			return &policies[i]
		}
	}
	return nil
}

func (r *backupPolicyResource) Create(ctx context.Context, request resource.CreateRequest, response *resource.CreateResponse) {
	var plan backupPolicyModel
	response.Diagnostics.Append(request.Plan.Get(ctx, &plan)...)
	if response.Diagnostics.HasError() {
		return
	}
	if !plan.RetainDays.IsNull() && !plan.RetainCount.IsNull() {
		// Legal upstream (prune by count OR age) but rarely intended: make
		// the operator pick one dimension explicitly. Both-at-once stays
		// reachable by editing the policy in the dashboard.
		response.Diagnostics.AddError(
			"Choose one retention dimension",
			"Set retain_count or retain_days, not both — pick the dimension you want the pruner to use. "+
				"(Setting both is a dashboard edit away if you truly want count-and-age.)",
		)
		return
	}
	created, err := r.client.CreateBackupPolicy(ctx, plan.ProjectID.ValueString(), policyBody(&plan, true))
	if err != nil {
		response.Diagnostics.AddError("Unable to create openship_backup_policy", err.Error())
		return
	}
	mirrorPolicy(&plan, created)
	response.Diagnostics.Append(response.State.Set(ctx, &plan)...)
}

func (r *backupPolicyResource) Read(ctx context.Context, request resource.ReadRequest, response *resource.ReadResponse) {
	var state backupPolicyModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}
	policy := r.findPolicyByID(ctx, &response.Diagnostics, state.ProjectID.ValueString(), state.ID.ValueString())
	if policy == nil {
		response.State.RemoveResource(ctx)
		return
	}
	mirrorPolicy(&state, policy)
	response.Diagnostics.Append(response.State.Set(ctx, &state)...)
}

func (r *backupPolicyResource) Update(ctx context.Context, request resource.UpdateRequest, response *resource.UpdateResponse) {
	var plan, state backupPolicyModel
	response.Diagnostics.Append(request.Plan.Get(ctx, &plan)...)
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}
	if !plan.RetainDays.IsNull() && !plan.RetainCount.IsNull() {
		response.Diagnostics.AddError(
			"Choose one retention dimension",
			"Set retain_count or retain_days, not both.",
		)
		return
	}
	updated, err := r.client.UpdateBackupPolicy(ctx, state.ID.ValueString(), policyBody(&plan, false))
	if err != nil {
		response.Diagnostics.AddError("Unable to update openship_backup_policy", err.Error())
		return
	}
	mirrorPolicy(&plan, updated)
	response.Diagnostics.Append(response.State.Set(ctx, &plan)...)
}

func (r *backupPolicyResource) Delete(ctx context.Context, request resource.DeleteRequest, response *resource.DeleteResponse) {
	var state backupPolicyModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteBackupPolicy(ctx, state.ID.ValueString()); err != nil {
		response.Diagnostics.AddError("Unable to delete openship_backup_policy", err.Error())
	}
}

// ImportState imports as `<project_id>/<policy_id>`: reading a policy needs
// its project (the API has no policy-by-id read).
func (r *backupPolicyResource) ImportState(ctx context.Context, request resource.ImportStateRequest, response *resource.ImportStateResponse) {
	parts := strings.Split(request.ID, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		response.Diagnostics.AddError(
			"Unexpected import identifier",
			fmt.Sprintf("Expected <project_id>/<policy_id> (e.g. prj_1/bkp_2), got %q.", request.ID),
		)
		return
	}
	response.Diagnostics.Append(response.State.SetAttribute(ctx, path.Root("project_id"), parts[0])...)
	response.Diagnostics.Append(response.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
}
