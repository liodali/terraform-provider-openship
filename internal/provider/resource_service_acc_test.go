package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccServiceResourceLifecycle is the Phase 3 acceptance gate (plan §10):
// create an image service with a readiness gate (apply completes only when
// the deployment is ready), update the image (scoped redeploy — sibling
// untouched), then import and destroy through the real CLI.
func TestAccServiceResourceLifecycle(t *testing.T) {
	acceptancePreCheck(t)
	env := acceptanceEnvironment(t)
	projectName := accSlug("tfacc-svc")
	serviceName := "app"

	base := providerConfig(env) + serverConfig(env) + fmt.Sprintf(`
resource "openship_project" "test" {
  name      = %[1]q
  server_id = data.openship_server.test.id
}
`, projectName)

	serviceConfig := func(image string) string {
		return base + fmt.Sprintf(`
resource "openship_service" "test" {
  project_id = openship_project.test.id
  name       = %[1]q
  image      = %[2]q

  ports        = ["%[3]s:80"]
  command_argv = ["nginx", "-g", "daemon off;"]

  environment = {
    NODE_ENV = "production"
  }

  readiness {
    enabled         = true
    path            = "/"
    port            = 80
    timeout_seconds = 60
    on_failure      = "fail"
  }
}
`, serviceName, image, env.HostPort)
	}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { acceptancePreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories(t),
		Steps: []resource.TestStep{
			{
				// First deploy: whole stack, readiness gate must pass.
				// Run with `go test -timeout 45m` — deploys take minutes.
				Config: serviceConfig(env.ImageA),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("openship_service.test", "name", serviceName),
					resource.TestCheckResourceAttr("openship_service.test", "image", env.ImageA),
					resource.TestCheckResourceAttr("openship_service.test", "ports.#", "1"),
					resource.TestCheckResourceAttr("openship_service.test", "environment.NODE_ENV", "production"),
					resource.TestCheckResourceAttr("openship_service.test", "readiness.path", "/"),
					resource.TestCheckResourceAttrSet("openship_service.test", "id"),
					resource.TestCheckResourceAttrSet("openship_service.test", "project_id"),
				),
			},
			{
				// Image update: scoped admission recreates only this service.
				Config: serviceConfig(env.ImageB),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("openship_service.test", "image", env.ImageB),
				),
			},
			// A second unchanged plan must be empty (plan §10). This is asserted
			// before the import on purpose: see the note on `environment` below.
			{
				Config:             serviceConfig(env.ImageB),
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
			{
				// Import by project_id/service_id (plan §3); never deploys.
				//
				// `environment` is exempt from verification: the API masks every
				// environment value on read and offers no reveal to automation,
				// so an imported service cannot recover them, and the provider
				// deliberately does not claim a key whose value it cannot see
				// (a claimed key is one a later apply may remove). The first
				// apply after an import re-applies the configured keys; values
				// set outside OpenTofu are left untouched.
				ResourceName:            "openship_service.test",
				ImportState:             true,
				ImportStateIdFunc:       serviceCompositeID("openship_service.test"),
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"environment"},
			},
		},
	})
}

// TestAccServiceResourceWithoutReadiness covers a service that omits the
// optional readiness block ("omitted: inherits the project's"). The block is
// then null in the plan and in the state an import starts from, so create,
// refresh and import all have to accept a null value for it.
func TestAccServiceResourceWithoutReadiness(t *testing.T) {
	acceptancePreCheck(t)
	env := acceptanceEnvironment(t)
	projectName := accSlug("tfacc-nor")

	config := providerConfig(env) + serverConfig(env) + fmt.Sprintf(`
resource "openship_project" "test" {
  name      = %[1]q
  server_id = data.openship_server.test.id
}

resource "openship_service" "test" {
  project_id = openship_project.test.id
  name       = "app"
  image      = %[2]q
  ports      = ["%[3]s:80"]
}
`, projectName, env.ImageA, env.HostPort)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { acceptancePreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("openship_service.test", "image", env.ImageA),
					resource.TestCheckResourceAttr("openship_service.test", "ports.#", "1"),
				),
			},
			{
				ResourceName:      "openship_service.test",
				ImportState:       true,
				ImportStateIdFunc: serviceCompositeID("openship_service.test"),
				ImportStateVerify: true,
			},
			// A service without a gate must not drift: a second plan is empty.
			{
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
		},
	})
}

// serviceCompositeID builds the `project_id/service_id` import identifier.
func serviceCompositeID(name string) resource.ImportStateIdFunc {
	return func(state *terraform.State) (string, error) {
		resourceState, ok := state.RootModule().Resources[name]
		if !ok {
			return "", fmt.Errorf("resource %s not found in state", name)
		}
		projectID := resourceState.Primary.Attributes["project_id"]
		if projectID == "" {
			return "", fmt.Errorf("resource %s has no project_id in state", name)
		}
		return projectID + "/" + resourceState.Primary.ID, nil
	}
}
