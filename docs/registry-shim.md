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

Then proxy `tofu.internal.example` → `127.0.0.1:8080`. OpenTofu requires
HTTPS for registry discovery on any non-localhost host — your existing
`*.internal.example` certificate covers it. (For a deployment WITHOUT a
reverse proxy, the shim can serve TLS itself: mount a cert/key and pass
`--tls-cert/--tls-key`.)

## CI/CD (Jenkins)

The repo ships two interchangeable deploy paths — pick one:

**Option 1 — Jenkins pipeline** (`Jenkinsfile` + `deploy/jenkins/job.xml`):
builds the shim image, pushes it to the Gitea container registry, then
SSH-deploys to the VPS (`docker compose pull && up -d`) and health-checks
the discovery document.

Create the job once via the Jenkins CLI:

```sh
curl -sO https://jenkins.internal.example/jnlpJars/jenkins-cli.jar
java -jar jenkins-cli.jar -s https://jenkins.internal.example/ \
  -auth <jenkins-user>:<api-token> \
  create-job openship-tofu-registry < deploy/jenkins/job.xml
java -jar jenkins-cli.jar -s https://jenkins.internal.example/ \
  -auth <jenkins-user>:<api-token> \
  build openship-tofu-registry
```

Required Jenkins credentials (Manage Jenkins | Credentials):
`gitea-registry` (user/pass for the Gitea container registry), `vps-ssh`
(SSH key for the VPS deploy user), `gpg-public-key` (secret file: the
armored public key). The job polls `main` every 15 minutes; add a GitHub
webhook for instant deploys.

**Option 2 — Ansible** (`deploy/ansible/deploy.yml`): idempotent config
management if you prefer running the deploy from a Jenkins Ansible step or
manually:

```sh
ansible-playbook -i deploy/ansible/inventory.ini deploy/ansible/deploy.yml \
  --extra-vars @deploy/ansible/vault.yml   # gitea_token + gpg_public_key (vaulted)
```

Day-to-day you never touch either: the shim only needs a redeploy when its
code or the signing key changes — new provider versions are discovered
automatically from GitHub releases.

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
