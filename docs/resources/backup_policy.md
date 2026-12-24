---
page_title: "openship_backup_policy Resource"
subcategory: "Backups"
description: |-
  A backup schedule for a project or one of its services: destination, cron, retention, payload and hooks.
---

# openship_backup_policy

A backup schedule for a project or one of its services: destination, cron,
retention, payload and hooks. At most one active policy per (project,
service) — the service-less row is the project default; the platform
enforces it. Deleting this resource removes the policy; existing backup
history stays at the destination according to its retention.

## Example Usage

```hcl
resource "openship_backup_policy" "db_daily" {
  project_id      = openship_project.app.id
  service_id      = openship_service.db.id
  destination_id  = openship_backup_destination.s3.id
  cron_expression = "17 3 * * *"
  retain_count    = 7
}
```

## Schema

- `project_id` (required) — parent project. Immutable.
- `service_id` (optional, immutable) — per-service override policy; omit for the project default.
- `destination_id` (required) — `openship_backup_destination.id`.
- `enabled` — paused policies keep their schedule but run nothing (default true).
- `cron_expression` — standard 5-field cron; omit for a manual-only policy.
- `trigger_on_pre_deploy` — run a backup before each new deployment lands.
- `retain_count` — keep at most N successful runs (platform default: 7).
- `retain_days` — delete runs older than N days.
- `payload_kind` — `auto` picks per workload (volume backups for compose services); default `auto`.
- `pre_hook`, `post_hook` — commands run inside the workload around snapshotting.
- `id`, `webhook_token` — computed.
