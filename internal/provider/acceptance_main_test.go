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
//
// Plan §10 requirements implemented here:
//   - the harness invokes OpenTofu explicitly (TF_ACC_TERRAFORM_PATH), the
//     binary is verified to report "OpenTofu", and the Terraform CLI is never
//     silently downloaded;
//   - the provider under test is the LOCALLY BUILT binary via a generated
//     dev-override CLI config, so `tofu init` cannot pull a published release
//     (none exists) or fall back to a registry install.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// acceptanceEnv mirrors the harness environment variables.
type acceptanceEnv struct {
	URL            string
	Token          string
	OrganizationID string
	ServerID       string
	ImageA         string
	ImageB         string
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

	workDir, err := os.MkdirTemp("", "openship-provider-acc-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "acceptance bootstrap: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(workDir)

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

	providerBinary, err := buildProviderBinary(workDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "acceptance bootstrap: %v\n", err)
		os.Exit(1)
	}

	cliConfig, err := writeCliConfig(workDir, filepath.Dir(providerBinary))
	if err != nil {
		fmt.Fprintf(os.Stderr, "acceptance bootstrap: %v\n", err)
		os.Exit(1)
	}
	os.Setenv("TF_CLI_CONFIG_FILE", cliConfig)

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

// buildProviderBinary compiles the provider under test from this checkout.
func buildProviderBinary(workDir string) (string, error) {
	binary := filepath.Join(workDir, "terraform-provider-openship")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		return "", fmt.Errorf("go build provider: %w", err)
	}
	return binary, nil
}

// writeCliConfig generates a dev-override CLI config pointing at the freshly
// built provider, so the CLI never contacts a registry for it.
func writeCliConfig(workDir, providerDir string) (string, error) {
	config := fmt.Sprintf(`provider_installation {
  dev_overrides {
    "registry.opentofu.org/liodali/openship"    = %[1]q
    "registry.opentofu.org/hashicorp/openship"  = %[1]q
  }
  direct {}
}
`, providerDir)
	path := filepath.Join(workDir, "dev-override.tofurc")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		return "", fmt.Errorf("write cli config: %w", err)
	}
	return path, nil
}

// accSlug produces a unique lowercase project name per test run so reruns
// never collide with a previous run's ensured project (org-wide slug names).
func accSlug(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano()%1_000_000_000)
}
