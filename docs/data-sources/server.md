---
page_title: "Openship: openship_server"
description: |-
  Resolve an existing Openship-connected server by stable ID.
---

# Data Source: openship_server

Resolve and validate an existing destination server. Servers are a lookup
only: this provider never creates, registers, resizes, or destroys servers,
and destroying an application can never delete its host or registration.

Use the stable server ID — names can change and are not assumed unique.

## Example Usage

```hcl
data "openship_server" "production" {
  id = var.production_server_id
}

resource "openship_project" "backend" {
  name      = "backend"
  server_id = data.openship_server.production.id
}
```

## Schema

### Required

- `id` (String) Stable Openship server ID.

### Computed

- `name` (String) Server display name (may be null for the local server).
- `is_local` (Boolean) Whether this is the instance's local server.
- `ssh_host` (String) SSH host of the connected server (null for local).
- `created_at` (String) Registration timestamp.

Cross-organization or inaccessible servers fail with a clear authorization
diagnostic; no mutation occurs.
