# Openship OpenTofu provider

Status: **scaffold — not implemented, not published.** Follows
`docs/opentofu-provider-plan.md` (in the openship repository) and the Phase 1
contract mapping in `docs/opentofu-provider-phase1-findings.md`.

Allows OpenTofu to manage application configuration through the Openship
public API. Openship continues to execute deployments, operate containers, and
manage routing and TLS. The runtime and distribution target is **OpenTofu**
(`tofu`); no HashiCorp Terraform CLI or Registry is required.

## Implemented

- Provider configuration: `endpoint`, `organization_id`, `token` (or
  `OPENSHIP_TOKEN` in the runner environment).
- `data.openship_server` — resolve an existing connected server by stable ID.
- `openship_project` — idempotent create (`POST /projects/ensure`), patch-only
  updates, guarded delete (refuses unmanaged children, never wipes volumes),
  import, and plan-time refusal of destination changes.
- `openship_service` — prebuilt-image services with scoped deployment
  admission (`serviceIds`), readiness gating, durable-status polling, masked-
  aware per-key environment ownership, persistent named volumes, a custom
  domain with certificate issuance (`custom_domain` + `exposed_port`),
  `project_id/service_id` import, and reconcile-on-`DEPLOYMENT_IN_PROGRESS`
  (siblings carry forward untouched).

Free managed subdomains and additional public endpoints (one per port) are
not managed by the provider; set them in the dashboard.

## Design rules baked in (see the findings document)

- IDs are identity; names are never assumed unique.
- The server is a data source only — no managed server resource, no
  `DELETE /servers/:id`, ever.
- Config writes never deploy; admission is an explicit, scoped
  `POST /deployments` call with a durable `deployment_id` (Phase 3).
- `replicas`/scaling is never written by this provider.
- Environment variables are per-key owned: merge/null-remove only.
- State shows what the platform reports. After each rollout the provider
  verifies the service against the configuration and writes it again if a
  sibling's rollout replayed an older row.
- A domain is owned only while `custom_domain` is configured: one set in the
  dashboard is never adopted or removed.
- Deletion preserves persistent data by default and refuses to cascade.

## Development

This repo pins its toolchain with mise (including the OpenTofu CLI):

```sh
mise install                # restores pinned tools (opentofu)
go build ./... && go vet ./... && go test ./...
```

Run against a disposable instance with OpenTofu development overrides:

```sh
go build -o terraform-provider-openship .   # the path openship-dev.tofurc expects
export TF_CLI_CONFIG_FILE=$PWD/openship-dev.tofurc
# (openship-dev.tofurc is gitignored; see examples/existing-server/main.tf
#  for its contents. `tofu init` is unnecessary with dev_overrides.)
```

The live validation harness for the API contract lives in the openship
repository: `bun run validate:opentofu` (see
`docs/opentofu-provider-phase1-findings.md` §10).

## Acceptance tests

Acceptance tests drive a real `tofu` CLI against a real disposable Openship
instance with a connected server (never production — plan §10):

```sh
export TF_ACC=1
export OPENSHIP_URL=… OPENSHIP_TOKEN=… OPENSHIP_ORGANIZATION_ID=… OPENSHIP_SERVER_ID=…
# optional: OPENSHIP_ACC_IMAGE_A / OPENSHIP_ACC_IMAGE_B
# optional: OPENSHIP_ACC_HOST_PORT (default 8080; set another when the host already listens on 8080)
go test ./internal/provider/ -run 'TestAcc' -v -timeout 45m
```

The bootstrap (`acceptance_main_test.go`) resolves the OpenTofu binary
(`TF_ACC_TERRAFORM_PATH` or `tofu` on PATH), **refuses anything whose version
banner is not OpenTofu**, and serves the provider under test in-process,
handing it to the CLI as an already-running provider so that no registry is
ever contacted. Without `TF_ACC`, everything skips.

# Private provider registry for our instance

The registry story: releases publish to the **public GitHub repository**
(goreleaser, normal tags), and `cmd/registry-shim` serves those artifacts to
OpenTofu as `tofu.internal.example/liodali/openship` — public artifacts, but
the address users configure stays ours, and signature verification is
enforced. Deployment runbook: `docs/registry-shim.md` (compose file:
`deploy/tofu-registry.compose.yml`). No public registry submission is
involved.

## License

MPL-2.0 (matching terraform-plugin-framework; see plan §6 licensing notes).
