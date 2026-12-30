package internal

import (
	"os"
	"testing"
)

// TestSdkVersionMatchesRelease asserts the stamped SdkVersion is the release
// version — the exact value init() registers the resource modules with, and
// the version a 0.6.0 typed reference must match to deserialize into typed
// resources. The release pipeline stamps SdkVersion after generation
// (pulumi/Makefile: tfgen emits SdkVersion as the zero value) and sets
// PULUMI_RELEASE_VERSION for this check.
func TestSdkVersionMatchesRelease(t *testing.T) {
	want := os.Getenv("PULUMI_RELEASE_VERSION")
	if want == "" {
		t.Skip("PULUMI_RELEASE_VERSION not set — skipping release identity check")
	}
	v, err := PkgVersion()
	if err != nil {
		t.Fatalf("PkgVersion returned an error: %v", err)
	}
	if got := v.String(); got != want {
		t.Fatalf("provider registration version mismatch: got %q, want %q", got, want)
	}
}
