package provider

// Acceptance-test bootstrap (plan §10).
//
// These tests drive a REAL OpenTofu CLI against a REAL disposable Openship
// instance. They are skipped entirely unless TF_ACC is set, and every
// run is gated on the disposable-instance environment documented in
// docs/opentofu-provider-phase1-findings.md §10 (the same environment the
// TypeScript harness uses):
//
//	export TF_ACC=1
//	export OPENSHIP_URL=…            # disposable instance base URL
//	export OPENSHIP_TOKEN=…          # scoped bearer token
//	export OPENSHIP_ORGANIZATION_ID=…
//	export OPENSHIP_SERVER_ID=…      # connected Podman-compatible server
//	# optional image overrides:
//	export OPENSHIP_ACC_IMAGE_A=… OPENSHIP_ACC_IMAGE_B=…
//	# optional host port for the service test's published port (default 8080;
//	# override when the instance's host already listens on 8080):
//	export OPENSHIP_ACC_HOST_PORT=…
//
// Plan §10 requirements implemented here:
//   - the harness invokes OpenTofu explicitly (TF_ACC_TERRAFORM_PATH), the
//     binary is verified to report "OpenTofu", and the Terraform CLI is never
//     silently downloaded;
//   - the provider under test is served IN-PROCESS from this checkout and
//     handed to the CLI as an already-running provider ("reattach"), so
//     `tofu init` never resolves it through a registry. A dev-override CLI
//     config cannot achieve this: even with an override in effect, `tofu
//     init` still queries the registry for a version list, and this provider
//     is not published to the public one.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// acceptanceEnv mirrors the harness environment variables.
type acceptanceEnv struct {
	URL            string
	Token          string
	OrganizationID string
	ServerID       string
	ImageA         string
	ImageB         string
	HostPort       string
}

func acceptanceEnvironment(t *testing.T) acceptanceEnv {
	t.Helper()
	env := acceptanceEnv{
		URL:            os.Getenv("OPENSHIP_URL"),
		Token:          os.Getenv("OPENSHIP_TOKEN"),
		OrganizationID: os.Getenv("OPENSHIP_ORGANIZATION_ID"),
		ServerID:       os.Getenv("OPENSHIP_SERVER_ID"),
		ImageA:         os.Getenv("OPENSHIP_ACC_IMAGE_A"),
		ImageB:         os.Getenv("OPENSHIP_ACC_IMAGE_B"),
		HostPort:       os.Getenv("OPENSHIP_ACC_HOST_PORT"),
	}
	if env.HostPort == "" {
		env.HostPort = "8080"
	}
	if env.ImageA == "" {
		env.ImageA = "docker.io/library/nginx:1.27-alpine"
	}
	if env.ImageB == "" {
		env.ImageB = "docker.io/library/nginx:1.27-perl"
	}
	missing := make([]string, 0, 4)
	for name, value := range map[string]string{
		"OPENSHIP_URL":             env.URL,
		"OPENSHIP_TOKEN":           env.Token,
		"OPENSHIP_ORGANIZATION_ID": env.OrganizationID,
		"OPENSHIP_SERVER_ID":       env.ServerID,
	} {
		if value == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Skipf("acceptance environment incomplete; set %s (and TF_ACC=1)", strings.Join(missing, ", "))
	}
	return env
}

// acceptancePreCheck is the standard per-test gate.
func acceptancePreCheck(t *testing.T) {
	t.Helper()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("TF_ACC not set; skipping acceptance test")
	}
}

// providerConfig renders the provider block; token comes from OPENSHIP_TOKEN
// (the provider reads the environment when the attribute is omitted).
func providerConfig(env acceptanceEnv) string {
	return fmt.Sprintf(`
provider "openship" {
  endpoint        = %[1]q
  organization_id = %[2]q
}
`, env.URL, env.OrganizationID)
}

func serverConfig(env acceptanceEnv) string {
	return fmt.Sprintf(`
data "openship_server" "test" {
  id = %[1]q
}
`, env.ServerID)
}

// TestMain wires the acceptance harness before any test runs. Without TF_ACC
// it exits immediately, so plain `go test ./...` stays hermetic.
func TestMain(m *testing.M) {
	if os.Getenv("TF_ACC") == "" {
		os.Exit(m.Run())
	}

	tofuPath := resolveTofuBinary()
	if tofuPath == "" {
		fmt.Fprintln(os.Stderr,
			"acceptance bootstrap: no OpenTofu CLI found. Set TF_ACC_TERRAFORM_PATH "+
				"to your tofu binary (e.g. the mise shim) — the Terraform CLI is never used or downloaded.")
		os.Exit(1)
	}
	if err := verifyOpenTofu(tofuPath); err != nil {
		fmt.Fprintf(os.Stderr, "acceptance bootstrap: %v\n", err)
		os.Exit(1)
	}
	// Belt and braces: never let the harness download a Terraform CLI.
	os.Setenv("TF_ACC_TERRAFORM_PATH", tofuPath)

	// The testing library hands the CLI the provider under a
	// host/namespace/type address that defaults to the Terraform registry.
	// These tests drive the OpenTofu CLI, which implies registry.opentofu.org
	// for a provider block without an explicit source, so the address the
	// library reattaches under must match that.
	if os.Getenv("TF_ACC_PROVIDER_HOST") == "" {
		os.Setenv("TF_ACC_PROVIDER_HOST", "registry.opentofu.org")
	}

	os.Exit(m.Run())
}

// resolveTofuBinary finds the OpenTofu CLI: TF_ACC_TERRAFORM_PATH first, then
// `tofu` on PATH (the mise shim in this repository's setup).
func resolveTofuBinary() string {
	if path := os.Getenv("TF_ACC_TERRAFORM_PATH"); path != "" {
		return path
	}
	if path, err := exec.LookPath("tofu"); err == nil {
		return path
	}
	return ""
}

// verifyOpenTofu refuses a Terraform CLI masquerading at the path: the
// version banner must identify OpenTofu.
func verifyOpenTofu(tofuPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, tofuPath, "version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("tofu version failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	if !strings.Contains(string(output), "OpenTofu") {
		return fmt.Errorf(
			"%s reports %q — this is not OpenTofu. Acceptance tests run OpenTofu only (plan §6/§10)",
			tofuPath, strings.TrimSpace(string(output)),
		)
	}
	return nil
}

// testAccProtoV6ProviderFactories serves the provider under test in-process
// for every CLI command of a test case. Register it at the TestCase level:
// it is what lets `tofu init` succeed without a registry, and steps that
// carry no configuration of their own (import) require it.
func testAccProtoV6ProviderFactories(t *testing.T) map[string]func() (tfprotov6.ProviderServer, error) {
	t.Helper()

	return map[string]func() (tfprotov6.ProviderServer, error){
		"openship": providerserver.NewProtocol6WithError(New("test")()),
	}
}

// accSlug produces a unique lowercase project name per test run so reruns
// never collide with a previous run's ensured project (org-wide slug names).
func accSlug(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano()%1_000_000_000)
}
