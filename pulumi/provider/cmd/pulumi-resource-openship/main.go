package main

import (
	"context"
	_ "embed"

	pf "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/pf/tfbridge"

	pulumiopenship "github.com/liodali/terraform-provider-openship/pulumi/provider"
)

// version is injected at build time (-ldflags "-X main.version=vX.Y.Z").
var version = "dev"

//go:embed schema.json
var schema []byte

func main() {
	meta := pf.ProviderMetadata{
		PackageSchema: schema,
	}
	pf.Main(context.Background(), "openship", pulumiopenship.Info(version), meta)
}
