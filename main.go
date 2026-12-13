package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/liodali/terraform-provider-openship/internal/provider"
)

// version is set at build time (-ldflags "-X main.version=v0.1.0").
// OpenTofu uses it for provider telemetry/logs, not for protocol negotiation.
var version = "dev"

func main() {
	var debug bool

	flag.BoolVar(&debug, "debug", false, "set to true to run the provider with support for debuggers like delve")
	flag.Parse()

	opts := providerserver.ServeOpts{
		// OpenTofu is the supported CLI and registry target. This address is
		// proposed (docs/opentofu-provider-plan.md §3); finalize the namespace
		// with the OpenTofu Registry submission before publishing (plan §9
		// Phase 4). Development overrides and filesystem mirrors do not use it.
		Address: "registry.opentofu.org/liodali/openship",
		Debug:   debug,
	}

	err := providerserver.Serve(context.Background(), provider.New(version), opts)

	if err != nil {
		log.Fatal(err.Error())
	}
}
