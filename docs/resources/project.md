---
page_title: "Openship: openship_project"
description: |-
  A project on an existing Openship-connected server.
---

# Resource: openship_project

Owns project identity and its initial destination. Created through the
idempotent `POST /projects/ensure` operation, so a retried create converges
on the same project instead of creating a duplicate. Projects and services
are distinct resources; this resource never silently creates an untracked
project for a service, and services belong to `openship_service`.

The destination server is immutable: changing `server_id` is refused at plan
time with migration guidance rather than silently destroying the application.

## Example Usage

```hcl
resource "openship_project" "backend" {
  name      = "backend"
  server_id = data.openship_server.production.id
}
```

## Import

Import by project ID. Importing never triggers a deployment; align the
configuration afterwards and review the first plan.

```sh
tofu import openship_project.backend prj_example
```

If a project with the same name already exists, `apply` refuses with its ID
and the import command instead of adopting it silently.

## Deletion

- Refused while any service still exists under the project that this
  configuration does not manage (services created later through the
  dashboard are never cascaded away).
- Persistent data is preserved by default; volumes are never wiped by this
  provider.
- Openship servers are never removed.

## Schema

### Required

- `name` (String) Project name (unique per organization; drives the free subdomain slug).
- `server_id` (String) Existing connected server (`data.openship_server.id`). Immutable.

### Optional

- `slug` (String) Override the auto-generated slug. Read back from the server when omitted.

### Computed

- `id` (String) Stable Openship project ID.
- `created_at` (String) Creation timestamp.
- `active_deployment_id` (String) Currently active deployment, when one exists (observation only).
