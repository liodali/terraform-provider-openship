package openship

import (
	"os"
	"testing"

	"github.com/blang/semver"

	"github.com/liodali/terraform-provider-openship/pulumi/sdk/go/openship/internal"
)

// TestVersionedTypedReferenceSelection mirrors the SDK's versionedMap
// selection: a 0.6.0 typed reference matches a module registered with the
// same major and exact version — and the registered version IS the release
// version (stamped at generation; see internal/sdk_version_identity_test.go).
// Without the stamp, modules register as 1.0.0 and versioned typed
// references silently degrade to dependency resources.
func TestVersionedTypedReferenceSelection(t *testing.T) {
	registered, err := internal.PkgVersion()
	if err != nil {
		t.Fatalf("PkgVersion: %v", err)
	}
	ref := semver.MustParse(os.Getenv("PULUMI_RELEASE_VERSION"))

	if registered.Major != ref.Major {
		t.Fatalf("registered major %d does not match reference major %d", registered.Major, ref.Major)
	}
	if !registered.EQ(ref) {
		t.Fatalf("registered version %s does not match reference version %s", registered, ref)
	}
}
