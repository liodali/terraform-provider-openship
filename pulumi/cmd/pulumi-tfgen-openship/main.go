// pulumi-tfgen-openship emits the Pulumi schema (schema.json) and the bridge
// metadata (bridge-metadata.json) for the bridged Openship provider. Run it
// from pulumi/provider/ so the //go:embed directives in info.go and the
// plugin main find the files in place.
package main

import (
	pftfgen "github.com/pulumi/pulumi-terraform-bridge/v3/pkg/pf/tfgen"

	pulumiopenship "github.com/liodali/terraform-provider-openship/pulumi/provider"
)

func main() {
	pftfgen.Main("openship", pulumiopenship.Info(version))
}

// version is injected at build time (-ldflags "-X main.version=vX.Y.Z").
var version = "dev"
