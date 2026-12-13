package main

// Contract tests for the providers.v1 protocol surface. The fixtures mirror
// what goreleaser produces for releases on the Gitea repository
// (docs/registry-shim.md).

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeForge serves a release list like the forge's releases endpoint
// (github: /repos/{owner}/{repo}/releases — gitea uses the same shape).
func fakeForge(t *testing.T, authz string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	serverURL := "" // filled once the server is created

	zipLinux := "asset-bytes:linux_amd64.zip"
	sumsLinux := fmt.Sprintf("%x  terraform-provider-openship_0.1.0_linux_amd64.zip\n", sha256.Sum256([]byte(zipLinux)))

	mux.HandleFunc("GET /repos/liodali/terraform-provider-openship/releases", func(w http.ResponseWriter, r *http.Request) {
		if authz != "" && r.Header.Get("Authorization") != "Bearer "+authz {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, fmt.Sprintf(`[
		  {"tag_name":"v0.1.0","draft":false,"prerelease":false,"assets":[
		    {"name":"terraform-provider-openship_0.1.0_linux_amd64.zip","browser_download_url":"%[1]s/releases/dl/linux_amd64.zip"},
		    {"name":"terraform-provider-openship_0.1.0_darwin_arm64.zip","browser_download_url":"%[1]s/releases/dl/darwin_arm64.zip"},
		    {"name":"terraform-provider-openship_0.1.0_SHA256SUMS","browser_download_url":"%[1]s/releases/dl/SHA256SUMS"},
		    {"name":"terraform-provider-openship_0.1.0_SHA256SUMS.sig","browser_download_url":"%[1]s/releases/dl/SHA256SUMS.sig"}
		  ]},
		  {"tag_name":"v0.10.0","draft":false,"prerelease":false,"assets":[
		    {"name":"terraform-provider-openship_0.10.0_linux_amd64.zip","browser_download_url":"%[1]s/releases/dl/v010_linux_amd64.zip"},
		    {"name":"terraform-provider-openship_0.10.0_SHA256SUMS","browser_download_url":"%[1]s/releases/dl/v010_SHA256SUMS"}
		  ]},
		  {"tag_name":"source-archive","draft":false,"prerelease":false,"assets":[
		    {"name":"openship-src.tar.gz","browser_download_url":"%[1]s/releases/dl/src.tar.gz"}
		  ]},
		  {"tag_name":"v0.0.1-rc1","draft":false,"prerelease":true,"assets":[]}
		]`, serverURL))
	})
	mux.HandleFunc("GET /releases/dl/", func(w http.ResponseWriter, r *http.Request) {
		if authz != "" && r.Header.Get("Authorization") != "Bearer "+authz {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS") && !strings.Contains(r.URL.Path, "v010") {
			fmt.Fprint(w, sumsLinux)
			return
		}
		fmt.Fprint(w, "asset-bytes:"+strings.TrimPrefix(r.URL.Path, "/releases/dl/"))
	})
	server := httptest.NewServer(mux)
	serverURL = server.URL
	return server
}

func newTestShim(t *testing.T, forgeURL, token string) *shim {
	t.Helper()
	shim := newShim(shimConfig{
		Forge:       "github",
		APIBase:     forgeURL,
		Token:       token,
		Owner:       "liodali",
		Repo:        "terraform-provider-openship",
		Namespace:   "liodali",
		BinaryName:  "terraform-provider-openship",
		ExternalURL: "https://tofu.internal",
		GPGArmor:    "-----BEGIN PGP PUBLIC KEY BLOCK-----\ntest-key\n-----END PGP PUBLIC KEY BLOCK-----",
		GPGKeyID:    "TESTKEYID0001",
	})
	return shim
}

func getJSON(t *testing.T, shim *shim, path string) (int, map[string]any) {
	t.Helper()
	response := httptest.NewRecorder()
	shim.routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	var payload map[string]any
	_ = json.Unmarshal(response.Body.Bytes(), &payload)
	return response.Code, payload
}

func TestServiceDiscoveryUsesRelativeURL(t *testing.T) {
	shim := newTestShim(t, fakeForge(t, "").URL, "")
	status, payload := getJSON(t, shim, "/.well-known/terraform.json")
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if payload["providers.v1"] != "/v1/providers/" {
		t.Errorf("discovery must be relative (reverse-proxy friendly), got %v", payload["providers.v1"])
	}
}

func TestVersionsSortedSemverAndFiltered(t *testing.T) {
	shim := newTestShim(t, fakeForge(t, "").URL, "")
	status, payload := getJSON(t, shim, "/v1/providers/liodali/openship/versions")
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	versions := payload["versions"].([]any)
	if len(versions) != 2 {
		t.Fatalf("expected 0.10.0 and 0.1.0 (source-archive and prerelease filtered), got %d: %v", len(versions), payload)
	}
	first := versions[0].(map[string]any)
	if first["version"] != "0.10.0" {
		t.Errorf("semver ordering broken: 0.10.0 must precede 0.1.0, got %v first", first["version"])
	}
	if first["protocols"].([]any)[0] != "6.0" {
		t.Errorf("protocols must advertise 6.0: %v", first["protocols"])
	}
	platforms := first["platforms"].([]any)
	if len(platforms) != 1 || platforms[0].(map[string]any)["os"] != "linux" {
		t.Errorf("unexpected platforms: %v", platforms)
	}
}

func TestWrongNamespaceIs404(t *testing.T) {
	shim := newTestShim(t, fakeForge(t, "").URL, "")
	status, _ := getJSON(t, shim, "/v1/providers/someoneelse/openship/versions")
	if status != http.StatusNotFound {
		t.Fatalf("foreign namespace must 404, got %d", status)
	}
}

func TestDownloadMetadataPointsAtShimStreaming(t *testing.T) {
	shim := newTestShim(t, fakeForge(t, "").URL, "")
	status, payload := getJSON(t, shim, "/v1/providers/liodali/openship/0.1.0/download/linux/amd64")
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if payload["download_url"] != "/v1/providers/liodali/openship/0.1.0/asset/linux/amd64" {
		t.Errorf("download_url must stream through the shim (private repos), got %v", payload["download_url"])
	}
	if payload["filename"] != "terraform-provider-openship_0.1.0_linux_amd64.zip" {
		t.Errorf("unexpected filename: %v", payload["filename"])
	}
	if payload["shasums_url"] != "/asset-file/terraform-provider-openship_0.1.0_SHA256SUMS" {
		t.Errorf("unexpected shasums_url: %v", payload["shasums_url"])
	}
	if _, has := payload["shasums_signature_url"]; !has {
		t.Errorf("signature asset exists; shasums_signature_url must be present: %v", payload)
	}
	// OpenTofu-only protocol requirements (learned the hard way, e2e-tested):
	// 1. "shasum" must carry the 64-hex digest of the zip itself, as declared
	//    in the SIGNED SHA256SUMS document;
	// 2. keys must be served under "signing_keys.gpg_public_keys" — OpenTofu's
	//    client ignores the legacy top-level "gpg_public_keys" and ENFORCES
	//    signature validation on any non-default registry hostname.
	wantSums := fmt.Sprintf("%x", sha256.Sum256([]byte("asset-bytes:linux_amd64.zip")))
	if shasum, _ := payload["shasum"].(string); shasum != wantSums {
		t.Errorf("shasum must match the signed SHA256SUMS entry (%s), got %v", wantSums, payload["shasum"])
	}
	signingKeys, _ := payload["signing_keys"].(map[string]any)
	if signingKeys == nil {
		t.Fatalf("signing_keys missing from download payload: %v", payload)
	}
	keys, _ := signingKeys["gpg_public_keys"].([]any)
	if len(keys) != 1 {
		t.Errorf("signing_keys.gpg_public_keys must carry the signing key: %v", signingKeys)
	}
	_, missing := getJSON(t, shim, "/v1/providers/liodali/openship/9.9.9/download/linux/amd64")
	if missing == nil || missing["error"] == nil {
		t.Errorf("unknown version must be a 404 error payload")
	}
}

func TestUnknownPlatformIs404(t *testing.T) {
	shim := newTestShim(t, fakeForge(t, "").URL, "")
	response := httptest.NewRecorder()
	shim.routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/providers/liodali/openship/0.1.0/download/windows/arm64", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown platform must 404, got %d", response.Code)
	}
}

func TestAssetStreamsThroughShimWithToken(t *testing.T) {
	const token = "gitea-secret"
	forgeServer := fakeForge(t, token)
	shim := newTestShim(t, forgeServer.URL, token)

	response := httptest.NewRecorder()
	shim.routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/providers/liodali/openship/0.1.0/asset/linux/amd64", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}
	if !strings.HasPrefix(response.Body.String(), "asset-bytes:") {
		t.Errorf("asset not streamed from gitea: %q", response.Body.String())
	}

	// The binary (checksums) file streams by exact name.
	response = httptest.NewRecorder()
	shim.routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/asset-file/terraform-provider-openship_0.1.0_SHA256SUMS", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "terraform-provider-openship_0.1.0_linux_amd64.zip") {
		t.Fatalf("shasums stream failed: %d %q", response.Code, response.Body.String())
	}
}

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.10.0", "0.9.0", 1},
		{"0.1.0", "0.10.0", -1},
		{"1.0.0", "1.0.0", 0},
		{"2.0.0", "1.99.99", 1},
	}
	for _, tc := range cases {
		if got := compareSemver(tc.a, tc.b); (got > 0) != (tc.want > 0) || (got < 0) != (tc.want < 0) {
			t.Errorf("compareSemver(%q, %q) = %d, want sign %d", tc.a, tc.b, got, tc.want)
		}
	}
}

// The forge abstraction must keep supporting self-hosted Gitea instances
// (different API root + token scheme) alongside the default GitHub forge.
func TestGiteaForgeEndpointAndAuthScheme(t *testing.T) {
	config := shimConfig{
		Forge:     "gitea",
		APIBase:   "https://gitea.internal.example/api/v1",
		Token:     "gitea-secret",
		Owner:     "liodali",
		Repo:      "terraform-provider-openship",
		Namespace: "liodali",
	}
	if got, want := config.releasesEndpoint(),
		"https://gitea.internal.example/api/v1/repos/liodali/terraform-provider-openship/releases?limit=50"; got != want {
		t.Errorf("gitea endpoint = %q, want %q", got, want)
	}
	if got, want := config.authHeader(), "token gitea-secret"; got != want {
		t.Errorf("gitea auth header = %q, want %q", got, want)
	}
	githubConfig := shimConfig{Forge: "github", APIBase: "https://api.github.com", Token: "gh-secret", Owner: "a", Repo: "b"}
	if got, want := githubConfig.releasesEndpoint(),
		"https://api.github.com/repos/a/b/releases?per_page=50"; got != want {
		t.Errorf("github endpoint = %q, want %q", got, want)
	}
	if got, want := githubConfig.authHeader(), "Bearer gh-secret"; got != want {
		t.Errorf("github auth header = %q, want %q", got, want)
	}
}
