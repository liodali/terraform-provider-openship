# Private provider registry (`registry-shim`)

The shim turns this repository's **Gitea releases** into a private OpenTofu
provider registry, so the provider can be distributed inside your own
infrastructure — addressed as `<external-host>/<namespace>/openship` — without
publishing to any public registry. It implements the OpenTofu
[provider registry protocol](https://opentofu.org/docs/internals/provider-registry-protocol/)
including the OpenTofu-specific extensions (`shasum` metadata,
`signing_keys.gpg_public_keys`, mandatory signature verification for
non-default registries).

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

1. **Sign releases**: create an RSA GPG key for the provider, then either
   - run `goreleaser release` locally with `GPG_FINGERPRINT=<key-id>` set, or
   - put `GPG_PRIVATE_KEY` + `PASSPHRASE` into GitHub Actions secrets
     (the `signs` block in `.goreleaser.yml` signs the SHA256SUMS).
2. Upload the release artifacts to Gitea (a Gitea Action mirroring the GitHub
   release, or `tea release create`).
3. Keep the armored **public** key available to the shim (a file or secret).

## Deployment (next to your Openship instance)

```sh
# From a machine with the release key, or wherever the artifacts live:
go build -o registry-shim ./cmd/registry-shim

GITEA_URL=https://git.internal.example \
GITEA_TOKEN=<read:package token> \
GITEA_OWNER=liodali \
GITEA_REPO=terraform-provider-openship \
./registry-shim \
  --addr 127.0.0.1:8080 \
  --external-url https://tofu.internal.example \
  --tls-cert /path/tls.crt --tls-key /path/tls.key \
  --gpg-public-key /path/pub.asc
```

- `--external-url` must be what clients type (behind a reverse proxy that
  terminates TLS, omit `--tls-cert/--tls-key` and set the external URL).
- OpenTofu requires HTTPS for registry discovery on any non-localhost host.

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

First-time trust (per machine): import the release public key into the CLI
config

```hcl
# ~/.tofurc (or TF_CLI_CONFIG_FILE)
credentials "tofu.internal.example" { token = "unused" }
```

is not required — signature verification uses the key served by the shim;
what users must trust is **your TLS certificate** for `tofu.internal.example`
(and the shim itself), which is the same trust model as any internal tool.

## Verified behavior

`cmd/registry-shim/registry_test.go` pins the protocol details that were
validated end-to-end with a real `tofu init` (v1.13): relative service
discovery, semver-sorted versions, source/prerelease filtering, streaming
asset proxying with token auth, the 64-hex `shasum` metadata, and signing
keys under `signing_keys.gpg_public_keys` (OpenTofu ignores the legacy
top-level `gpg_public_keys` and enforces signature verification on private
registries).
