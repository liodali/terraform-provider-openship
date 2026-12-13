package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/liodali/terraform-provider-openship/internal/client"
)

// Interfaces the data source satisfies.
var (
	_ datasource.DataSource              = (*serverDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*serverDataSource)(nil)
)

// NewServerDataSource returns the openship_server data source. The server is
// a LOOKUP only: no managed openship_server resource exists, so destroying an
// application can never delete its host or registration (plan §3).
func NewServerDataSource() datasource.DataSource {
	return &serverDataSource{}
}

type serverDataSource struct {
	client *client.Client
}

type serverDataSourceModel struct {
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	IsLocal   types.Bool   `tfsdk:"is_local"`
	SSHHost   types.String `tfsdk:"ssh_host"`
	CreatedAt types.String `tfsdk:"created_at"`
}

// Metadata sets the data source type name: `data "openship_server"`.
func (d *serverDataSource) Metadata(_ context.Context, request datasource.MetadataRequest, response *datasource.MetadataResponse) {
	response.TypeName = request.ProviderTypeName + "_server"
}

// Schema declares `id` as the only input: lookups use stable IDs, never
// names (names can change and are not unique — plan §3).
func (d *serverDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, response *datasource.SchemaResponse) {
	response.Schema = schema.Schema{
		Description: "Resolve and validate an existing Openship-connected server by its stable ID. " +
			"The provider never creates, registers, or destroys servers.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Required:    true,
				Description: "Stable Openship server ID.",
			},
			"name": schema.StringAttribute{
				Computed:    true,
				Description: "Server display name (may be null for the local server).",
			},
			"is_local": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether this is the instance's local server.",
			},
			"ssh_host": schema.StringAttribute{
				Computed:    true,
				Description: "SSH host of the connected server (null for local).",
			},
			"created_at": schema.StringAttribute{
				Computed:    true,
				Description: "Registration timestamp.",
			},
		},
	}
}

// Configure receives the shared API client from provider.Configure.
func (d *serverDataSource) Configure(_ context.Context, request datasource.ConfigureRequest, response *datasource.ConfigureResponse) {
	if request.ProviderData == nil {
		return
	}
	client, ok := request.ProviderData.(*client.Client)
	if !ok {
		response.Diagnostics.AddError(
			"Unexpected data source configuration",
			fmt.Sprintf("Expected *client.Client, got %T", request.ProviderData),
		)
		return
	}
	d.client = client
}

// Read refreshes the data source. Cross-organization or inaccessible servers
// fail with the API's authorization diagnostic — no mutation, no guessing.
func (d *serverDataSource) Read(ctx context.Context, request datasource.ReadRequest, response *datasource.ReadResponse) {
	var model serverDataSourceModel
	response.Diagnostics.Append(request.Config.Get(ctx, &model)...)
	if response.Diagnostics.HasError() {
		return
	}

	server, err := d.client.GetServer(ctx, model.ID.ValueString())
	if err != nil {
		response.Diagnostics.AddError("Unable to read openship_server", err.Error())
		return
	}

	model.Name = stringOrNull(server.Name)
	model.IsLocal = types.BoolValue(server.IsLocal)
	model.SSHHost = stringOrNull(server.SSHHost)
	model.CreatedAt = types.StringValue(server.CreatedAt)

	response.Diagnostics.Append(response.State.Set(ctx, &model)...)
}
