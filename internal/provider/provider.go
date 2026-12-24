// Package provider implements the Openship OpenTofu provider.
//
// OpenTofu owns application configuration through the Openship public API;
// Openship continues to execute deployments, operate containers, and manage
// routing and TLS (plan §1). Dashboard-managed scaling is never written by
// this provider.
package provider

import (
	"context"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/liodali/terraform-provider-openship/internal/client"
)

// Ensure the provider satisfies the framework interfaces.
var (
	_ provider.Provider = (*OpenshipProvider)(nil)
)

// OpenshipProvider implements provider.Provider.
type OpenshipProvider struct {
	// version is set at build time; OpenTofu reports it in telemetry.
	version string
}

// New returns a provider constructor for providerserver.Serve.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &OpenshipProvider{version: version}
	}
}

// providerModel maps the `provider "openship" {}` block.
type providerModel struct {
	Endpoint       types.String `tfsdk:"endpoint"`
	OrganizationID types.String `tfsdk:"organization_id"`
	Token          types.String `tfsdk:"token"`
}

// Metadata returns the provider type name. Examples use `provider "openship"`.
func (p *OpenshipProvider) Metadata(_ context.Context, _ provider.MetadataRequest, response *provider.MetadataResponse) {
	response.TypeName = "openship"
	response.Version = p.version
}

// Schema declares the provider configuration. The token is read from
// OPENSHIP_TOKEN when omitted (plan §6: never in examples, never in outputs).
func (p *OpenshipProvider) Schema(_ context.Context, _ provider.SchemaRequest, response *provider.SchemaResponse) {
	response.Schema = schema.Schema{
		Description: "Authenticate to one Openship instance and organization (plan §3). " +
			"The provider never touches servers, only applications on servers already connected.",
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				Required:    true,
				Description: "Openship instance base URL, e.g. https://openship.example.com (an optional /api suffix is normalized).",
			},
			"organization_id": schema.StringAttribute{
				Required:    true,
				Description: "Openship organization the token is scoped to; sent as a fixed tenant scope on every request.",
			},
			"token": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "Scoped bearer token. Prefer omitting and exporting OPENSHIP_TOKEN in the runner environment instead.",
			},
		},
	}
}

// Configure builds the shared API client for every data source and resource.
func (p *OpenshipProvider) Configure(ctx context.Context, request provider.ConfigureRequest, response *provider.ConfigureResponse) {
	var config providerModel
	response.Diagnostics.Append(request.Config.Get(ctx, &config)...)
	if response.Diagnostics.HasError() {
		return
	}

	if config.Endpoint.IsNull() || config.Endpoint.ValueString() == "" {
		response.Diagnostics.AddError(
			"Missing endpoint",
			"The provider requires `endpoint` — the Openship instance base URL, e.g. https://openship.example.com",
		)
		return
	}
	if config.OrganizationID.IsNull() || config.OrganizationID.ValueString() == "" {
		response.Diagnostics.AddError(
			"Missing organization_id",
			"The provider requires `organization_id` — the Openship organization the token is scoped to.",
		)
		return
	}

	token := ""
	if !config.Token.IsNull() {
		token = config.Token.ValueString()
	}
	if token == "" {
		// Preferred path: the runner environment (plan §6 authentication).
		token = os.Getenv("OPENSHIP_TOKEN")
	}
	if token == "" {
		response.Diagnostics.AddAttributeError(
			path.Root("token"),
			"Missing API token",
			"Set `token` in the provider block or export OPENSHIP_TOKEN in the OpenTofu runner environment.",
		)
		return
	}

	apiClient, err := client.New(config.Endpoint.ValueString(), token, config.OrganizationID.ValueString())
	if err != nil {
		response.Diagnostics.AddError("Invalid provider configuration", err.Error())
		return
	}

	// Fail fast on an instance that cannot honor the fixed tenant scope the
	// client sends with every request.
	health, err := apiClient.Health(ctx)
	if err != nil {
		response.Diagnostics.AddError("Openship instance unreachable", err.Error())
		return
	}
	if !health.SDK.FixedOrganizationScope {
		response.Diagnostics.AddError(
			"Unsupported Openship version",
			"The instance does not advertise fixed SDK organization scope; upgrade the instance before using this provider.",
		)
		return
	}

	response.DataSourceData = apiClient
	response.ResourceData = apiClient
}

// DataSources returns the provider's data sources.
func (p *OpenshipProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewServerDataSource,
	}
}

// Resources returns the provider's managed resources. Domains are follow-up
// (plan §8).
func (p *OpenshipProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewProjectResource,
		NewServiceResource,
		NewBackupDestinationResource,
		NewBackupPolicyResource,
	}
}
