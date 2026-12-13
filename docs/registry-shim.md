# Private provider registry (`registry-shim`)

The shim turns **our Gitea releases** into a private OpenTofu provider
registry, so the provider is distributed inside our own infrastructure —
addressed as `tofu.internal.example/liodali/openship` — without publishing to
any public registry. It implements the OpenTofu
[provider registry protocol](https://opentofu.org/docs/internals/provider-registry-protocol/)
including the OpenTofu-specific extensions (`shasum` metadata,
`signing_keys.gpg_public_keys`, mandatory signature verification for
non-default registries).

**Yes — the release artifacts in the Gitea repository ARE the deployment
store.** The zips, SHA256SUMS, and signatures live in the Gitea release; the
shim only translates between tofu's protocol and those artifacts. It is the
single extra piece because Gitea does not implement the provider registry
protocol natively (it has module + state registries; providers are a
different protocol).

It is a single static Go binary with no runtime dependencies; deploy it next
to your Openship instance.

## How it works

```
tofu init ──HTTPS──▶ registry-shim ──Gitea API──▶ Gitea releases
                        │  (metadata: versions, shasums, signing keys)
                        └──streaming proxy──▶ release assets (zips, SHA256SUMS, .sig)
```

- Versions/platforms are discovered from release tags (`v<semver>`) and asset
  names (`terraform-provider-openship_<ver>_<os>_<arch>.zip`) — exactly what
  `goreleaser` produces for this repo (`.goreleaser.yml`).
- The shim streams binaries **through itself** (with its Gitea token), so
  private repositories work and the CLI never needs Gitea credentials.
- OpenTofu verifies the SHA256SUMS **GPG signature** against the public key
  the shim serves; unsigned releases are rejected on private registries.

## Release prerequisites

1. **Repo on Gitea**: create `liodali/terraform-provider-openship` on
   `https://gitea.internal.example/` (private is fine) and push the source
   (GitHub stays the public source mirror; tags go to both).
2. **GPG key** (RSA, per registry conventions):
   ```sh
   gpg --quick-gen-key "Openship Releases <you@internal.example>" rsa4096 sign never
   gpg --armor --export "<key-id>" > provider-releases.pub.asc
   ```
   Public key → the shim (below). Private key → release machine or CI
   secrets (`GPG_PRIVATE_KEY` + `PASSPHRASE`); never anywhere else.
3. **Gitea API token**: Gitea | Settings | Applications | Generate New Token
   (repo read; needed both for goreleaser publishing and the shim).
4. **Publish a release**: goreleaser uploads the signed artifacts straight to
   the Gitea release (`.goreleaser.yml` already points at our instance):
   ```sh
   export GITEA_TOKEN=<token> GPG_FINGERPRINT=<signing-key-id>
   git tag v0.1.0 && git push origin v0.1.0    # also push to Gitea remote
   mise exec -- goreleaser release --clean
   ```

## Deployment (next to your Openship instance)

`deploy/tofu-registry.compose.yml` is ready for our instance — Gitea
`https://gitea.internal.example`, provider repo
`liodali/terraform-provider-openship`, external hostname
`tofu.internal.example` (terminate TLS at your existing proxy; the shim speaks
plain HTTP behind it):

```sh
mkdir -p secrets && cp provider-releases.pub.asc secrets/
echo "GITEA_TOKEN=<token>" > .env   # gitignored
docker compose -f deploy/tofu-registry.compose.yml up -d
```

Then proxy `tofu.internal.example` → `127.0.0.1:8080`. OpenTofu requires
HTTPS for registry discovery on any non-localhost host — your existing
`*.internal.example` certificate covers it. (For a deployment WITHOUT a
reverse proxy, the shim can serve TLS itself: mount a cert/key and pass
`--tls-cert/--tls-key`.)

Or with Docker (build the image from this repo): run the container on the
same network as your Openship deployment and proxy `tofu.internal.example`
to it.

## User configuration

```hcl
terraform {
  required_providers {
    openship = {
      source  = "tofu.internal.example/liodali/openship"
      version = "~> 0.1"
    }
  }
}

provider "openship" {
  endpoint        = "https://openship.internal.example"
  organization_id = var.openship_organization_id
  # token via OPENSHIP_TOKEN
}
```

No Gitea token is needed on user machines: signature verification uses the
public key the shim serves, and binaries stream through the shim. What users
must trust is **your TLS certificate** for `tofu.internal.example` — the same
trust model as any internal tool behind your proxy.

## Verified behavior

`cmd/registry-shim/registry_test.go` pins the protocol details that were
validated end-to-end with a real `tofu init` (v1.13): relative service
discovery, semver-sorted versions, source/prerelease filtering, streaming
asset proxying with token auth, the 64-hex `shasum` metadata, and signing
keys under `signing_keys.gpg_public_keys` (OpenTofu ignores the legacy
top-level `gpg_public_keys` and enforces signature verification on private
registries).
