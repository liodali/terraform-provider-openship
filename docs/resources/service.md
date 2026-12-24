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

## Volumes

Without a volume, a service's data lives only as long as its container: every
deployment that recreates the container starts from the image again. `volumes`
mounts named volumes so the data survives:

```hcl
resource "openship_service" "db" {
  # … image, command_argv, environment …

  volumes = ["mysql-data:/var/lib/mysql"]
}
```

- **Only named volumes.** Host bind mounts are disabled on the platform; a
  configuration that uses one is refused with an explanation before anything
  is written.
- **Names are scoped per project.** Two projects may both use `data:/data`
  without sharing anything. Two services of the *same* project that use the
  same name **share one volume** — the platform does not prevent it. Two
  database servers on one data directory will refuse to start, so give each
  service its own name.
- **Moving a service to a different volume gives it an empty one.** Nothing
  is copied from the old one. An application that creates its schema when it
  starts (a migration, a cache table) must then be restarted, for example by
  replacing its service.
- **Unmounting is not deleting.** Removing a mount, or the whole service,
  keeps the volume and its data. Destroying the project preserves volumes as
  well.
- A configuration that does not set `volumes` leaves existing mounts alone,
  like every other field this provider does not own.

## Several services of one project in a single apply

It is safe to change several services of one project in one apply, and the
provider makes sure of it. On the platform, a deployment writes every service
row of its project back from a snapshot taken when the deployment was
admitted. When two services change at once, the rollout of one can therefore
overwrite the other's fresh write with the value it had a moment earlier.

After each rollout the provider reads the service back and compares it with
the configuration. If they differ it writes the change again and redeploys —
by then nothing of the apply is left in flight to overwrite it — and says so
in a warning. If the platform still reports something else after that, the
apply fails rather than recording a value the platform does not have.

This check is also why the state always shows what the platform reports. A
difference between configuration and platform shows up on the next plan and
is repaired by the next apply, instead of being hidden.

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

## Additional public routes (multi-domain services)

`public_endpoints` gives one service additional hostnames, one per container
port — the multi-domain app case (an API on `api.example.com:3000` plus an
actions endpoint on `actions.example.com:3211`):

```hcl
resource "openship_service" "app" {
  // ...
  custom_domain = "app.example.com"
  exposed_port  = 3000

  public_endpoints = [
    { port = 3211, custom_domain = "actions.example.com" },
  ]
}
```

- The primary route stays `custom_domain`/`exposed_port`; `public_endpoints`
  adds routes on **other** container ports. One route per port: a port
  listed twice, or a port equal to `exposed_port`, is a configuration error.
- Each hostname gets its own certificate at deploy time; its DNS must point
  at the server first.
- **Ownership works per route, matched by port.** Routes configured here are
  owned: changed on the next apply, removed when dropped from the
  configuration. Routes configured elsewhere on ports this resource never
  named are left alone — and are invisible to this attribute on purpose.
- The primary route must be configured (`custom_domain`/`exposed_port`) for
  `public_endpoints` to be valid; removing the primary requires removing the
  endpoints first.
- Importing a service starts without its endpoints (they are owned only
  while configured, like the primary domain) — the first plan re-saves them.

Free managed subdomains on secondary routes are not supported (they are
gated behind a managed edge this provider does not manage).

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
- `volumes` (List of String) Persistent storage as compose-style mounts of named volumes, e.g. `"data:/var/lib/mysql"`. Replaced on update; `[]` unmounts them all. Unmounting never deletes the data.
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
