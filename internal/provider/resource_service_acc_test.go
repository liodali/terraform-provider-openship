package provider

import (
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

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
				ImportStateVerifyIgnore: []string{"environment", "public_endpoints"},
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

// TestAccServiceResourceCustomDomain publishes a service on a hostname of
// its own and then takes the hostname away again.
//
// It needs a hostname whose DNS already points at the instance, so it runs
// only when OPENSHIP_ACC_DOMAIN names one (a name under a wildcard record
// will do). Each run requests a new certificate for that hostname, and
// certificate authorities rate-limit repeated issuances: run it on purpose,
// not in a loop.
func TestAccServiceResourceCustomDomain(t *testing.T) {
	acceptancePreCheck(t)
	env := acceptanceEnvironment(t)
	hostname := os.Getenv("OPENSHIP_ACC_DOMAIN")
	if hostname == "" {
		t.Skip("OPENSHIP_ACC_DOMAIN not set; skipping (it must name a hostname whose DNS points at the instance)")
	}
	projectName := accSlug("tfacc-dom")

	config := func(domain bool) string {
		domainAttributes := ""
		if domain {
			domainAttributes = fmt.Sprintf("  custom_domain = %[1]q\n  exposed_port  = 80\n", hostname)
		}
		return providerConfig(env) + serverConfig(env) + fmt.Sprintf(`
resource "openship_project" "test" {
  name      = %[1]q
  server_id = data.openship_server.test.id
}

resource "openship_service" "test" {
  project_id = openship_project.test.id
  name       = "app"
  image      = %[2]q
  ports      = ["%[3]s:80"]

%[4]s
  readiness {
    enabled         = true
    path            = "/"
    port            = 80
    timeout_seconds = 60
    on_failure      = "fail"
  }
}
`, projectName, env.ImageA, env.HostPort, domainAttributes)
	}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { acceptancePreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories(t),
		Steps: []resource.TestStep{
			{
				// Create with the hostname: the platform verifies DNS, issues
				// the certificate and routes the name before apply returns.
				Config: config(true),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("openship_service.test", "custom_domain", hostname),
					resource.TestCheckResourceAttr("openship_service.test", "exposed_port", "80"),
					resource.TestCheckResourceAttr("openship_service.test", "domain_status", "active"),
					resource.TestCheckResourceAttr("openship_service.test", "domain_verified", "true"),
					resource.TestCheckResourceAttr("openship_service.test", "ssl_status", "active"),
					resource.TestCheckResourceAttrSet("openship_service.test", "ssl_expires_at"),
					checkServesHTTPS("https://"+hostname+"/"),
				),
			},
			{
				Config:             config(true),
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
			{
				// A refresh must not drift either: the observations are
				// computed, so a renewed certificate changes state, not plan.
				ResourceName:      "openship_service.test",
				ImportState:       true,
				ImportStateIdFunc: serviceCompositeID("openship_service.test"),
				// An import adopts no routing. custom_domain is owned only
				// while it is configured (a dashboard-configured domain is
				// never adopted), and the import cannot tell the two apart —
				// so it starts without it and the next plan re-saves it.
				// exposed_port is paired with it (they are set together) and
				// the domain/SSL observations are derived from it, so they
				// all start empty the same way.
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					"environment",
					"custom_domain",
					"exposed_port",
					"public_endpoints",
					"domain_status",
					"domain_verified",
					"ssl_status",
					"ssl_issuer",
					"ssl_expires_at",
				},
			},
			{
				// Taking the hostname out of the configuration un-routes it.
				// The service itself keeps running.
				Config: config(false),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("openship_service.test", "image", env.ImageA),
					checkAttributeUnset("openship_service.test", "custom_domain"),
					checkAttributeUnset("openship_service.test", "domain_status"),
					checkAttributeUnset("openship_service.test", "ssl_status"),
				),
			},
			{
				Config:             config(false),
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
		},
	})
}

// TestAccServiceResourceVolumes covers persistent storage: named volumes are
// mounted on create, read back as authored, survive an import and a no-op
// plan, and are unmounted when the configuration drops them. Whether the DATA
// survives is the platform's promise and is not asserted here.
func TestAccServiceResourceVolumes(t *testing.T) {
	acceptancePreCheck(t)
	env := acceptanceEnvironment(t)
	projectName := accSlug("tfacc-vol")

	config := func(volumes string) string {
		return providerConfig(env) + serverConfig(env) + fmt.Sprintf(`
resource "openship_project" "test" {
  name      = %[1]q
  server_id = data.openship_server.test.id
}

resource "openship_service" "test" {
  project_id   = openship_project.test.id
  name         = "app"
  image        = %[2]q
  ports        = ["%[3]s:80"]
  volumes      = %[4]s

  readiness {
    enabled         = true
    path            = "/"
    port            = 80
    timeout_seconds = 60
    on_failure      = "fail"
  }
}
`, projectName, env.ImageA, env.HostPort, volumes)
	}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { acceptancePreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories(t),
		Steps: []resource.TestStep{
			{
				Config: config(`["data:/data", "logs:/var/log:ro"]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("openship_service.test", "volumes.#", "2"),
					resource.TestCheckResourceAttr("openship_service.test", "volumes.0", "data:/data"),
					resource.TestCheckResourceAttr("openship_service.test", "volumes.1", "logs:/var/log:ro"),
				),
			},
			{
				Config:             config(`["data:/data", "logs:/var/log:ro"]`),
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
			{
				// Mounts are read back from the platform, as ports are.
				ResourceName:            "openship_service.test",
				ImportState:             true,
				ImportStateIdFunc:       serviceCompositeID("openship_service.test"),
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"environment", "public_endpoints"},
			},
			{
				// An empty list unmounts everything. This is the step that
				// needs an empty list to reach the API: had the field been
				// omitted, the mounts would have stayed.
				Config: config(`[]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("openship_service.test", "volumes.#", "0"),
					resource.TestCheckResourceAttr("openship_service.test", "ports.#", "1"),
				),
			},
			{
				Config:             config(`[]`),
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
		},
	})
}

// checkServesHTTPS asserts that a URL answers over HTTPS with a certificate
// the system trusts — so a self-signed default does not pass — and not with
// a server error. The edge may need a moment to pick a fresh site up.
func checkServesHTTPS(url string) resource.TestCheckFunc {
	return func(_ *terraform.State) error {
		client := &http.Client{Timeout: 30 * time.Second}
		var lastErr error
		for attempt := 0; attempt < 6; attempt++ {
			response, err := client.Get(url)
			if err == nil {
				defer response.Body.Close()
				if response.StatusCode >= http.StatusInternalServerError {
					return fmt.Errorf("GET %s: HTTP %d", url, response.StatusCode)
				}
				return nil
			}
			lastErr = err
			time.Sleep(5 * time.Second)
		}
		return fmt.Errorf("GET %s: %w", url, lastErr)
	}
}

// checkAttributeUnset asserts a computed or optional attribute is null.
func checkAttributeUnset(address, attribute string) resource.TestCheckFunc {
	return func(state *terraform.State) error {
		resourceState, ok := state.RootModule().Resources[address]
		if !ok {
			return fmt.Errorf("resource %s not found in state", address)
		}
		if value := resourceState.Primary.Attributes[attribute]; value != "" {
			return fmt.Errorf("%s.%s = %q, want it unset", address, attribute, value)
		}
		return nil
	}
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
