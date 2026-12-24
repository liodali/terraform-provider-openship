package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/liodali/terraform-provider-openship/internal/client"
)

// backupDestinationResource manages an org-level backup destination. The
// platform stores credentials encrypted and never returns them, so
// credential attributes are write-only in practice: they live in state
// (marked sensitive), are sent only when they change, and the read never
// overwrites them.
type backupDestinationResource struct {
	client *client.Client
}

func NewBackupDestinationResource() resource.Resource {
	return &backupDestinationResource{}
}

func (r *backupDestinationResource) Metadata(_ context.Context, request resource.MetadataRequest, response *resource.MetadataResponse) {
	response.TypeName = request.ProviderTypeName + "_backup_destination"
}

var backupDestinationKinds = []string{"s3_compatible", "sftp", "openship_server", "local", "http_upload"}

func (r *backupDestinationResource) Schema(_ context.Context, _ resource.SchemaRequest, response *resource.SchemaResponse) {
	response.Schema = schema.Schema{
		Description: "A backup destination (org-level): where backups are stored. Credentials are write-only — " +
			"the platform stores them encrypted and never returns them, so they live in state (marked sensitive) " +
			"and are sent only when changed. Name is unique per organization. Deleting a destination is refused " +
			"by the platform while policies reference it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Display name, unique per organization.",
			},
			"kind": schema.StringAttribute{
				Required:    true,
				Description: "One of: s3_compatible, sftp, openship_server, local, http_upload. Immutable — changing it replaces the destination.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"endpoint": schema.StringAttribute{
				Optional:    true,
				Description: "S3 endpoint URL (s3_compatible), e.g. https://s3.example.com.",
			},
			"region": schema.StringAttribute{
				Optional:    true,
				Description: "S3 region label (s3_compatible).",
			},
			"bucket": schema.StringAttribute{
				Optional:    true,
				Description: "S3 bucket name (s3_compatible).",
			},
			"path_prefix": schema.StringAttribute{
				Optional:    true,
				Description: "Key prefix under which backups are stored.",
			},
			"ssh_host": schema.StringAttribute{
				Optional:    true,
				Description: "SFTP host (sftp).",
			},
			"ssh_port": schema.Int64Attribute{
				Optional:    true,
				Computed:    true,
				Default:     int64default.StaticInt64(22),
				Description: "SFTP port (sftp).",
			},
			"ssh_user": schema.StringAttribute{
				Optional:    true,
				Description: "SFTP user (sftp).",
			},
			"server_id": schema.StringAttribute{
				Optional:    true,
				Description: "Openship server id (openship_server kind): the destination reuses that server's SSH credentials.",
			},
			"access_key_id": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "S3 access key id (s3_compatible). Write-only: never returned by the API.",
			},
			"secret_access_key": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "S3 secret access key (s3_compatible). Write-only: never returned by the API.",
			},
			"sftp_password": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "SFTP password (sftp). Write-only: never returned by the API.",
			},
			"sftp_private_key": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "SFTP private key (sftp). Write-only: never returned by the API.",
			},
			"sftp_key_passphrase": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "SFTP private key passphrase (sftp). Write-only: never returned by the API.",
			},
			"is_default": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
				Description: "Surface as the default one-click target in the dashboard.",
			},
			"last_verified_at": schema.StringAttribute{
				Computed:    true,
				Description: "When the platform last verified connectivity to this destination (RFC3339), if ever.",
			},
		},
	}
}

func (r *backupDestinationResource) Configure(_ context.Context, request resource.ConfigureRequest, response *resource.ConfigureResponse) {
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

type backupDestinationModel struct {
	ID                types.String `tfsdk:"id"`
	Name              types.String `tfsdk:"name"`
	Kind              types.String `tfsdk:"kind"`
	Endpoint          types.String `tfsdk:"endpoint"`
	Region            types.String `tfsdk:"region"`
	Bucket            types.String `tfsdk:"bucket"`
	PathPrefix        types.String `tfsdk:"path_prefix"`
	SSHHost           types.String `tfsdk:"ssh_host"`
	SSHPort           types.Int64  `tfsdk:"ssh_port"`
	SSHUser           types.String `tfsdk:"ssh_user"`
	ServerID          types.String `tfsdk:"server_id"`
	AccessKeyID       types.String `tfsdk:"access_key_id"`
	SecretAccessKey   types.String `tfsdk:"secret_access_key"`
	SFTPPassword      types.String `tfsdk:"sftp_password"`
	SFTPPrivateKey    types.String `tfsdk:"sftp_private_key"`
	SFTPKeyPassphrase types.String `tfsdk:"sftp_key_passphrase"`
	IsDefault         types.Bool   `tfsdk:"is_default"`
	LastVerifiedAt    types.String `tfsdk:"last_verified_at"`
}

// kindProblem returns a plan-time message for unsupported kinds.
func kindProblem(kind types.String) string {
	for _, supported := range backupDestinationKinds {
		if kind.ValueString() == supported {
			return ""
		}
	}
	return fmt.Sprintf("kind must be one of: %v.", backupDestinationKinds)
}

// writeBody converts the plan into the write payload. Credential fields are
// sent ONLY when their value changed against prior state — the API preserves
// omitted credentials, and re-sending unchanged values would defeat the
// write-only design (the platform never echoes them back for comparison).
// includeKind: create requires it, PATCH rejects it (kind is immutable).
func writeBody(plan, state *backupDestinationModel, withCredentials bool, includeKind bool) *client.BackupDestinationWrite {
	body := &client.BackupDestinationWrite{}
	if includeKind && !plan.Kind.IsNull() {
		body.Kind = strPtr2(plan.Kind.ValueString())
	}
	if !plan.Name.IsNull() {
		body.Name = strPtr2(plan.Name.ValueString())
	}
	if !plan.Endpoint.IsNull() {
		body.Endpoint = strPtr2(plan.Endpoint.ValueString())
	}
	if !plan.Region.IsNull() {
		body.Region = strPtr2(plan.Region.ValueString())
	}
	if !plan.Bucket.IsNull() {
		body.Bucket = strPtr2(plan.Bucket.ValueString())
	}
	if !plan.PathPrefix.IsNull() {
		body.PathPrefix = strPtr2(plan.PathPrefix.ValueString())
	}
	if !plan.SSHHost.IsNull() {
		body.SSHHost = strPtr2(plan.SSHHost.ValueString())
	}
	if !plan.SSHPort.IsNull() {
		port := plan.SSHPort.ValueInt64()
		body.SSHPort = &port
	}
	if !plan.SSHUser.IsNull() {
		body.SSHUser = strPtr2(plan.SSHUser.ValueString())
	}
	if !plan.ServerID.IsNull() {
		body.ServerID = strPtr2(plan.ServerID.ValueString())
	}
	if !plan.IsDefault.IsNull() {
		def := plan.IsDefault.ValueBool()
		body.IsDefault = &def
	}
	if !withCredentials {
		return body
	}
	// Credential change detection: differ from prior state (or no prior
	// state) ⇒ send. Identical ⇒ omit (the platform keeps what it has).
	credentialChanged := func(planned types.String, prior types.String) bool {
		if planned.IsNull() || planned.IsUnknown() {
			return false
		}
		return prior.IsNull() || !planned.Equal(prior)
	}
	if credentialChanged(plan.AccessKeyID, state.AccessKeyID) {
		body.AccessKeyID = strPtr2(plan.AccessKeyID.ValueString())
	}
	if credentialChanged(plan.SecretAccessKey, state.SecretAccessKey) {
		body.SecretAccessKey = strPtr2(plan.SecretAccessKey.ValueString())
	}
	if credentialChanged(plan.SFTPPassword, state.SFTPPassword) {
		body.SFTPPassword = strPtr2(plan.SFTPPassword.ValueString())
	}
	if credentialChanged(plan.SFTPPrivateKey, state.SFTPPrivateKey) {
		body.SFTPPrivateKey = strPtr2(plan.SFTPPrivateKey.ValueString())
	}
	if credentialChanged(plan.SFTPKeyPassphrase, state.SFTPKeyPassphrase) {
		body.SFTPKeyPassphrase = strPtr2(plan.SFTPKeyPassphrase.ValueString())
	}
	return body
}

func strPtr2(value string) *string { return &value }

// mirrorDestination writes the platform's non-sensitive view into the model.
// Credential attributes are never touched: the API returns presence flags
// only, and the state's values are the source of truth for what to send.
func mirrorDestination(model *backupDestinationModel, destination *client.BackupDestination) {
	model.ID = types.StringValue(destination.ID)
	model.Name = types.StringValue(destination.Name)
	model.Kind = types.StringValue(destination.Kind)
	model.Endpoint = nullableString(destination.Endpoint)
	model.Region = nullableString(destination.Region)
	model.Bucket = nullableString(destination.Bucket)
	model.PathPrefix = nullableString(destination.PathPrefix)
	model.SSHHost = nullableString(destination.SSHHost)
	if destination.SSHPort != nil {
		model.SSHPort = types.Int64Value(int64(*destination.SSHPort))
	}
	model.SSHUser = nullableString(destination.SSHUser)
	model.ServerID = nullableString(destination.ServerID)
	model.IsDefault = types.BoolValue(destination.IsDefault)
	model.LastVerifiedAt = nullableString(destination.LastVerifiedAt)
}

func nullableString(value *string) types.String {
	if value == nil {
		return types.StringNull()
	}
	return types.StringValue(*value)
}

func (r *backupDestinationResource) Create(ctx context.Context, request resource.CreateRequest, response *resource.CreateResponse) {
	var plan backupDestinationModel
	response.Diagnostics.Append(request.Plan.Get(ctx, &plan)...)
	if response.Diagnostics.HasError() {
		return
	}
	if problem := kindProblem(plan.Kind); problem != "" {
		response.Diagnostics.AddError("Invalid backup destination kind", problem)
		return
	}

	var empty backupDestinationModel // no prior state: send everything configured
	created, err := r.client.CreateBackupDestination(ctx, writeBody(&plan, &empty, true, true))
	if err != nil {
		response.Diagnostics.AddError("Unable to create openship_backup_destination", err.Error())
		return
	}
	mirrorDestination(&plan, created)
	response.Diagnostics.Append(response.State.Set(ctx, &plan)...)
}

func (r *backupDestinationResource) Read(ctx context.Context, request resource.ReadRequest, response *resource.ReadResponse) {
	var state backupDestinationModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}
	destination, err := r.client.GetBackupDestination(ctx, state.ID.ValueString())
	if err != nil {
		response.State.RemoveResource(ctx)
		return
	}
	mirrorDestination(&state, destination)
	response.Diagnostics.Append(response.State.Set(ctx, &state)...)
}

func (r *backupDestinationResource) Update(ctx context.Context, request resource.UpdateRequest, response *resource.UpdateResponse) {
	var plan, state backupDestinationModel
	response.Diagnostics.Append(request.Plan.Get(ctx, &plan)...)
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}
	if problem := kindProblem(plan.Kind); problem != "" {
		response.Diagnostics.AddError("Invalid backup destination kind", problem)
		return
	}

	updated, err := r.client.UpdateBackupDestination(ctx, state.ID.ValueString(), writeBody(&plan, &state, true, false))
	if err != nil {
		response.Diagnostics.AddError("Unable to update openship_backup_destination", err.Error())
		return
	}
	mirrorDestination(&plan, updated)
	response.Diagnostics.Append(response.State.Set(ctx, &plan)...)
}

func (r *backupDestinationResource) Delete(ctx context.Context, request resource.DeleteRequest, response *resource.DeleteResponse) {
	var state backupDestinationModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}
	// The platform refuses deletion while policies reference the destination
	// (RESTRICTive FK) — that refusal surfaces as an error for the operator
	// to resolve, exactly as intended.
	if err := r.client.DeleteBackupDestination(ctx, state.ID.ValueString()); err != nil {
		response.Diagnostics.AddError("Unable to delete openship_backup_destination", err.Error())
	}
}

func (r *backupDestinationResource) ImportState(ctx context.Context, request resource.ImportStateRequest, response *resource.ImportStateResponse) {
	// Credentials never come back: an imported destination has no credential
	// values in state, and the first plan offers to set the ones the
	// configuration declares.
	response.Diagnostics.Append(response.State.SetAttribute(ctx, path.Root("id"), request.ID)...)
}
