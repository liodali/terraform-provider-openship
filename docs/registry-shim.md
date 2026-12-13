# Private provider registry (`registry-shim`)

The shim turns the **public GitHub releases** of
`github.com/liodali/terraform-provider-openship` into a private OpenTofu
provider registry, so the provider is addressed inside our infrastructure as
`tofu.internal.example/liodali/openship` without using any public registry.
It implements the OpenTofu
[provider registry protocol](https://opentofu.org/docs/internals/provider-registry-protocol/)
including the OpenTofu-specific extensions (`shasum` metadata,
`signing_keys.gpg_public_keys`, mandatory signature verification for
non-default registries).

**The GitHub release artifacts ARE the deployment store.** The zips,
SHA256SUMS, and signatures live in the GitHub release; the shim only
translates between tofu's protocol and those artifacts. It is the single
extra piece because GitHub does not implement the provider registry protocol
either — and the shim additionally brands the address as ours. It also
supports self-hosted Gitea instances (`--forge gitea --api-base …`) if
distribution ever moves there.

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
   - run `goreleaser release` locally with `GITHUB_TOKEN` +
     `GPG_FINGERPRINT=<key-id>` set, or
   - put `GPG_PRIVATE_KEY` + `PASSPHRASE` into GitHub Actions secrets
     (the `signs` block in `.goreleaser.yml` signs the SHA256SUMS).
2. Keep the armored **public** key available to the shim (a file or secret).

## Deployment (next to your Openship instance)

`deploy/tofu-registry.compose.yml` is ready for our instance — artifacts from
`github.com/liodali/terraform-provider-openship` (public, no token needed),
external hostname `tofu.internal.example` (terminate TLS at your existing
proxy; the shim speaks plain HTTP behind it):

```sh
mkdir -p deploy/secrets && cp provider-releases.pub.asc deploy/secrets/
docker compose -f deploy/tofu-registry.compose.yml up -d --build
```

Then route the hostname through **Traefik** — the compose file already
carries the labels (router `Host(...)`, websecure entrypoint, your
certificate resolver), so the shim registers itself with your running
Traefik instance once the container joins Traefik's network. Set
`TOFU_HOST` and `TRAEFIK_CERTRESOLVER` in `deploy/.env`. OpenTofu requires
HTTPS for registry discovery on any non-localhost host — Traefik's
certificate resolver covers it. (Without Traefik, the shim can serve TLS
itself: mount a cert/key and pass `--tls-cert/--tls-key`.)

## CI/CD

Deployment pipelines live in our Jenkins instance and are intentionally
kept out of this public repository. The pipeline builds the shim image,
pushes it to the container registry, deploys it on the VPS via compose
(podman-first), and health-checks the discovery document. Required Jenkins
credentials: the container-registry login, an SSH key for the deployment
host, and the armored public release key. Day-to-day the shim needs no
redeploy — new provider versions are discovered automatically from GitHub
releases.

## Verified behavior

`cmd/registry-shim/registry_test.go` pins the protocol details that were
validated end-to-end with a real `tofu init` (v1.13): relative service
discovery, semver-sorted versions, source/prerelease filtering, streaming
asset proxying with token auth, the 64-hex `shasum` metadata, and signing
keys under `signing_keys.gpg_public_keys` (OpenTofu ignores the legacy
top-level `gpg_public_keys` and enforces signature verification on private
registries).
