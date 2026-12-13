package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestAccServerDataSource resolves the configured disposable server through
// the real CLI. Reachability is not asserted as true: an unreachable
// destination still returns a valid record, which is itself contract behavior
// (data sources never mutate anything).
func TestAccServerDataSource(t *testing.T) {
	acceptancePreCheck(t)
	env := acceptanceEnvironment(t)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { acceptancePreCheck(t) },
		ProtoV6ProviderFactories: nil, // dev_overrides via TF_CLI_CONFIG_FILE (TestMain)
		Steps: []resource.TestStep{
			{
				Config: providerConfig(env) + serverConfig(env),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.openship_server.test", "id", env.ServerID),
					resource.TestCheckResourceAttrSet("data.openship_server.test", "created_at"),
				),
			},
		},
	})
}
