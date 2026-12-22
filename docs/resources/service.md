---
page_title: "Openship: openship_service"
description: |-
  A container service deployed from a prebuilt image inside an openship_project.
---

# Resource: openship_service

Owns a service's configuration (image, ports, command, non-secret
environment) and converges its deployment. Configuration writes persist
through the API; the provider then admits a **scoped** deployment
(`serviceIds=[this service]`) and polls durable status until the configured
readiness gate passes. Sibling services carry forward on their existing
containers — untouched (findings Q3).

A service row existing is not success: applies finish only when the
deployment reaches a terminal successful status (`ready` or `no_changes`).

## Ownership

OpenTofu owns exactly the declared fields. The provider writes per-key: an
environment key removed from configuration removes only that key; variables
and secrets set through the dashboard are never sent, read into state, or
deleted. The same rule covers domains: `custom_domain` owns the service's
hostname only while it is set (see [Custom domain](#custom-domain)).
Scaling is never written by this provider (Openship runs one
container per compose service; cluster workload config is dashboard-owned
with its own optimistic-concurrency guard).

Timeouts: deployment polling is bounded server-side by the provider
(15 minutes per apply). The framework does not yet support HCL
`timeouts {}` on resources.

## Failures keep identity

- A failed deployment errors the apply with the durable deployment ID and
  the reason: the lines of the deployment log that state the failure, when
  the platform's record carries no error of its own. The service row
  remains and the next apply reuses the same identity.
- An apply timeout is NOT proof the deployment stopped: the diagnostic
  names the deployment and the next apply reconciles it instead of starting
  a duplicate rollout.
- `action_required` (a build-gate decision) is surfaced as an error; the
  provider never responds to gates automatically.
- A retried create after a lost response adopts the row by name only when
  OpenTofu-owned fields match; otherwise it refuses with the import command.

## Example Usage

```hcl
resource "openship_service" "api" {
  project_id = openship_project.backend.id
  name       = "api"
  image      = "ghcr.io/example/api@sha256:abc123" # prefer digest-pinned refs

  ports        = ["3000:3000"]
  command_argv = ["node", "server.js"]

  environment = {
    NODE_ENV = "production"
  }

  readiness {
    enabled         = true
    path            = "/health"
    port            = 3000
    timeout_seconds = 120
    on_failure      = "fail"
  }
}
```

## Custom domain

`custom_domain` publishes a service on a hostname of its own:

```hcl
resource "openship_service" "api" {
  # … image, ports, environment as above …

  custom_domain = "api.example.com"
  exposed_port  = 8000
}
```

- **`exposed_port` is required together with `custom_domain`.** It is the
  container port the hostname routes to.
- **The hostname's DNS must already point at the server before you apply.**
  The provider does not manage DNS records.
- After the service is deployed, the provider asks the platform to verify
  the hostname and waits while it issues a certificate (typically well
  under a minute), then routes the hostname to the container. Plain HTTP
  redirects to HTTPS.
- If the platform cannot verify the hostname, the apply fails with the
  platform's reason. The service itself is then already deployed and
  reachable on its published port; fix DNS and apply again.
- `domain_status`, `domain_verified`, `ssl_status`, `ssl_issuer` and
  `ssl_expires_at` are observations of the platform, refreshed on every
  plan. A renewed certificate changes state, never the plan.
- Removing `custom_domain` from the configuration un-routes the hostname.
  A domain configured outside OpenTofu is never adopted or removed: a
  service imported with a dashboard-configured domain keeps it.
- Importing a service that has a domain starts with `custom_domain` unset,
  for the same reason. The first plan after the import re-saves the domain
  if the configuration declares it.

Free managed subdomains and additional public endpoints (one per port) are
not managed by this provider; set them in the dashboard.

## Import

Import by the `project_id/service_id` identifier. Importing never deploys;
align the configuration afterwards and review the first plan.

The API masks environment values on read, so an imported service starts with
an empty `environment` in state. The first plan after an import therefore
re-applies the keys declared in configuration (a no-op upstream when the
values match); anything set outside OpenTofu stays untouched.

```sh
tofu import openship_service.api prj_example/svc_example
```

## Deletion

`DELETE /projects/:id/services/:sid` tears down the service's container,
built image artifact, and routes. Persistent volumes are NOT removed.
Deleting the parent project while unmanaged services exist is refused by
`openship_project`.

## Schema

### Required

- `project_id` (String) Parent `openship_project.id`. Immutable.
- `name` (String) Service name, unique per project.
- `image` (String) Prebuilt container image reference. Prefer digest-pinned refs.

### Optional

- `ports` (List of String) Compose-style port mappings (e.g. `"3000:80"`). Replaced on update; `[]` clears.
- `command` (String) Shell-string command. Prefer `command_argv`.
- `command_argv` (List of String) Exact container argv; wins over `command` upstream. `[]` clears the image CMD.
- `environment` (Map of String) Explicitly NON-secret variables, merged per key. Never put secrets here.
- `readiness` (Block) Deploy-time readiness gate: `enabled`, `path`, `port`, `timeout_seconds`, `stabilization`, `stabilization_seconds`, `on_failure` (`"warn"`/`"fail"`). Omitted inherits the project's; with neither, deploys do no post-start waiting.
- `custom_domain` (String) Public hostname to serve this service on. Its DNS must already point at the server; the platform verifies that, issues a certificate and routes the hostname to `exposed_port`. Owned only while set.
- `exposed_port` (Number) Container port the hostname routes to. Required together with `custom_domain`.

### Computed

- `id` (String) Stable Openship service ID.
- `domain_status` (String) `pending` until the platform verified `custom_domain`, then `active`; `missing` when it has no record of the hostname. Unset without `custom_domain`.
- `domain_verified` (Bool) Whether the platform verified that the hostname resolves to this server.
- `ssl_status` (String) Certificate state for `custom_domain`; `active` once issued.
- `ssl_issuer` (String) Issuer of that certificate.
- `ssl_expires_at` (String) Expiry timestamp of that certificate.
