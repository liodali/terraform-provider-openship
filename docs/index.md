---
page_title: "Openship Provider"
subcategory: ""
description: |-
  Manage applications on an existing Openship instance with OpenTofu.
---

# Openship Provider

Select an existing Openship-connected server, and deploy container images
using OpenTofu. OpenTofu manages application configuration through the
Openship public API; Openship continues to execute deployments, operate
containers, and manage routing and TLS. Dashboard scaling keeps working and
is never written by this provider.

Status: scaffold — not published to the OpenTofu Registry yet. Use OpenTofu
development overrides while developing.

## Example Usage

```hcl
provider "openship" {
  endpoint        = "https://openship.example.com"
  organization_id = var.openship_organization_id
  # Omit token; export OPENSHIP_TOKEN in the OpenTofu runner environment.
}
```

## Authentication

Scoped bearer authentication only — never an installation-operator token.
The token is read from the `token` attribute or, preferably, the
`OPENSHIP_TOKEN` environment variable. Credentials are never forwarded on
redirects.

## Compatibility

- OpenTofu >= 1.11 (protocol 6).
- The instance must advertise fixed SDK organization scope (`GET /health`).

## Schema

### Required

- `endpoint` (String) Openship instance base URL (optional `/api` suffix is normalized).
- `organization_id` (String) Organization the token is scoped to.

### Optional

- `token` (String, Sensitive) Scoped bearer token. Prefer `OPENSHIP_TOKEN`.
