// Package pulumiopenship bridges the existing Terraform/OpenTofu provider to
// Pulumi. This is packaging only: every resource's behavior lives in
// internal/provider — the bridge calls into it at runtime, so the two tools
// cannot drift. See docs/pulumi-integration-plan.md §2 (path B).
package pulumiopenship

import (
	_ "embed"

	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge"
	pf "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/pf/tfbridge"

	openship "github.com/liodali/terraform-provider-openship/internal/provider"
)

//go:embed cmd/pulumi-resource-openship/bridge-metadata.json
var bridgeMetadata []byte

// Secret marks a field as secret so Pulumi encrypts it in state. The OpenTofu
// schema deliberately keeps `environment` non-secret (masked-merge semantics,
// see service_resource.go), but Pulumi state is a JSON file on a backend —
// there the values must be encrypted.
func secret() *bool {
	v := true
	return &v
}

// Info wraps the provider for Pulumi. `version` is the plugin version,
// injected at build time (-ldflags "-X ...version=vX.Y.Z").
func Info(version string) tfbridge.ProviderInfo {
	return tfbridge.ProviderInfo{
		P:       pf.ShimProvider(openship.New(version)()),
		Name:    "openship",
		Version: version,
		GitHubOrg: "liodali", // our fork hosts the docs; do not look in hashicorp/terraform-providers

		Description: "A Pulumi provider for Openship: projects, services and backups on servers already connected to an Openship instance.",
		License:     "Apache-2.0",

		// Plugins download from this repository's GitHub releases — the same
		// channel the OpenTofu binary uses, GPG-signed. Mirrors the private
		// registry story (docs/registry-shim.md); no Pulumi Cloud registry.
		PluginDownloadURL: "github://api.github.com/liodali/terraform-provider-openship",

		JavaScript: &tfbridge.JavaScriptInfo{
			PackageName: "@liodali/pulumi-openship",
		},
		Python: &tfbridge.PythonInfo{
			PackageName: "pulumi_openship",
		},
		Golang: &tfbridge.GolangInfo{
			ImportBasePath: "github.com/liodali/terraform-provider-openship/pulumi/sdk/go/openship",
			// ModulePath makes tfgen emit sdk/go/go.mod with the release
			// version in the require line; without it the SDK has no module.
			ModulePath: "github.com/liodali/terraform-provider-openship/pulumi/sdk/go",
			// The generated registration selects the plugin version from the
			// schema — matching the release — instead of a default 1.0.0.
			RespectSchemaVersion: true,
		},

		Resources: map[string]*tfbridge.ResourceInfo{
			"openship_project": {
				Tok: "openship:index/Project:Project",
				// server_id is immutable upstream (PATCH cannot retarget a
				// project). The provider marks it RequiresReplace, so a change
				// REPLACES here too — the bridge derives that automatically.
			},
			"openship_service": {
				Tok: "openship:index/Service:Service",
				Fields: map[string]*tfbridge.SchemaInfo{
					"environment": {Secret: secret()},
				},
			},
			"openship_backup_destination": {
				Tok: "openship:index/BackupDestination:BackupDestination",
			},
			"openship_backup_policy": {
				Tok: "openship:index/BackupPolicy:BackupPolicy",
			},
		},

		DataSources: map[string]*tfbridge.DataSourceInfo{
			"openship_server": {
				Tok: "openship:index/getServer:getServer",
			},
		},

		MetadataInfo: tfbridge.NewProviderMetadata(bridgeMetadata),
	}
}
