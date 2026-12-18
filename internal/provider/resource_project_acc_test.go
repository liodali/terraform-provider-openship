package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccProjectResourceBasic covers the create → import → refresh cycle on a
// disposable instance. The destination server is never touched: the resource
// only records the project binding.
func TestAccProjectResourceBasic(t *testing.T) {
	acceptancePreCheck(t)
	env := acceptanceEnvironment(t)
	name := accSlug("tfacc-proj")

	config := providerConfig(env) + serverConfig(env) + fmt.Sprintf(`
resource "openship_project" "test" {
  name      = %[1]q
  server_id = data.openship_server.test.id
}
`, name)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { acceptancePreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("openship_project.test", "name", name),
					resource.TestCheckResourceAttr("openship_project.test", "server_id", env.ServerID),
					resource.TestCheckResourceAttrSet("openship_project.test", "id"),
					resource.TestCheckResourceAttrSet("openship_project.test", "slug"),
					resource.TestCheckResourceAttrSet("openship_project.test", "created_at"),
				),
			},
			{
				// Import by project ID (plan §3); import never deploys, and
				// the refreshed state must match the managed state.
				ResourceName:      "openship_project.test",
				ImportState:       true,
				ImportStateIdFunc: attrID("openship_project.test"),
				ImportStateVerify: true,
			},
			// A second identical plan must produce no diff (plan §10).
			{
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
		},
	})
}

// attrID reads the resource's `id` attribute as an import identifier.
func attrID(name string) resource.ImportStateIdFunc {
	return func(state *terraform.State) (string, error) {
		resourceState, ok := state.RootModule().Resources[name]
		if !ok {
			return "", fmt.Errorf("resource %s not found in state", name)
		}
		return resourceState.Primary.ID, nil
	}
}
