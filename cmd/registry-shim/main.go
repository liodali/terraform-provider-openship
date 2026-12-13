// Command registry-shim implements the OpenTofu provider registry protocol
// (providers.v1) on top of Gitea releases, so the Openship provider can be
// distributed privately: users address it as
//
//	<external-host>/<namespace>/openship
//
// and `tofu init` resolves versions and downloads straight from the Gitea
// repository's release assets. No public registry is involved.
//
// Expected release assets (produced by goreleaser, see docs/registry-shim.md):
//
//	terraform-provider-openship_<ver>_<os>_<arch>.zip
//	terraform-provider-openship_<ver>_SHA256SUMS
//	terraform-provider-openship_<ver>_SHA256SUMS.sig   (optional)
//
// Private repositories are supported: the shim authenticates to Gitea with a
// token and STREAMS the binary through itself, so the CLI never needs Gitea
// credentials (the provider-registry protocol does not send them to download
// URLs).
package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
)

func main() {
	var (
		addr       = flag.String("addr", ":8080", "listen address")
		external   = flag.String("external-url", "", "public base URL clients use (e.g. https://tofu.internal). Defaults to the listen address; REQUIRED behind a reverse proxy.")
		forge      = flag.String("forge", "github", "release forge: github (default) or gitea")
		apiBase    = flag.String("api-base", os.Getenv("FORGE_API_BASE"), "forge API root. Defaults: github → https://api.github.com; gitea → instance https://host/api/v1")
		token      = flag.String("forge-token", os.Getenv("FORGE_TOKEN"), "forge API token — OPTIONAL for public repositories (GitHub anonymous is rate-limited to 60 req/h)")
		owner      = flag.String("owner", os.Getenv("FORGE_OWNER"), "forge owner (user or org) holding the provider repository")
		repo       = flag.String("repo", os.Getenv("FORGE_REPO"), "provider repository name (e.g. terraform-provider-openship)")
		namespace  = flag.String("namespace", "", "namespace clients address the provider under (defaults to --owner)")
		binaryName = flag.String("binary-name", "", "asset base name without version/platform (defaults to --repo)")
		tlsCert    = flag.String("tls-cert", os.Getenv("TLS_CERT"), "TLS certificate PEM. OpenTofu requires HTTPS for registry discovery; omit to terminate TLS at a reverse proxy.")
		tlsKey     = flag.String("tls-key", os.Getenv("TLS_KEY"), "TLS private key PEM.")
		gpgPubKey  = flag.String("gpg-public-key", os.Getenv("GPG_PUBLIC_KEY_FILE"), "Armored public GPG key file used to sign SHA256SUMS (OpenTofu verifies releases against it).")
		gpgKeyID   = flag.String("gpg-key-id", os.Getenv("GPG_KEY_ID"), "Signing key id/fingerprint reported in gpg_public_keys (informational).")
	)
	flag.Parse()

	if *owner == "" || *repo == "" {
		log.Fatal("registry-shim: --owner and --repo are required")
	}
	if *namespace == "" {
		*namespace = *owner
	}
	if *binaryName == "" {
		*binaryName = *repo
	}
	externalURL := *external
	if externalURL == "" {
		externalURL = "http://" + *addr
	}

	gpgArmor := ""
	gpgKeyIDValue := *gpgKeyID
	if *gpgPubKey != "" {
		contents, err := os.ReadFile(*gpgPubKey)
		if err != nil {
			log.Fatalf("registry-shim: read gpg public key: %v", err)
		}
		gpgArmor = string(contents)
		if gpgKeyIDValue == "" {
			// Informational id: a stable digest of the armored key.
			gpgKeyIDValue = fmt.Sprintf("%x", sha256.Sum256(contents))[:16]
		}
	}

	if *apiBase == "" {
		if *forge == "gitea" {
			log.Fatal("registry-shim: gitea forge requires --api-base (instance https://host/api/v1)")
		}
		*apiBase = "https://api.github.com"
	}

	shim := newShim(shimConfig{
		Forge:       *forge,
		APIBase:     strings.TrimRight(*apiBase, "/"),
		Token:       *token,
		Owner:       *owner,
		Repo:        *repo,
		Namespace:   *namespace,
		BinaryName:  *binaryName,
		ExternalURL: strings.TrimRight(externalURL, "/"),
		GPGArmor:    gpgArmor,
		GPGKeyID:    gpgKeyIDValue,
	})

	mux := shim.routes()

	log.Printf("registry-shim: %s/%s ← %s releases at %s/%s (protocols 6.0)", *namespace, *repo, *forge, *owner, *repo)
	log.Printf("registry-shim: clients address the provider as %s/%s/openship", externalURL, *namespace)

	if *tlsCert != "" && *tlsKey != "" {
		log.Printf("registry-shim: listening TLS on %s", *addr)
		if err := http.ListenAndServeTLS(*addr, *tlsCert, *tlsKey, mux); err != nil {
			log.Fatal(err)
		}
		return
	}
	log.Printf("registry-shim: listening (plain HTTP) on %s", *addr)
	if err := http.ListenAndServe(*addr, mux); err != nil {
		log.Fatal(err)
	}
}
