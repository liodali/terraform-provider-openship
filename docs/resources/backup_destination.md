---
page_title: "openship_backup_destination Resource"
subcategory: "Backups"
description: |-
  A backup destination (org-level): where scheduled backups are stored — S3-compatible storage, SFTP, the Openship server itself, local disk, or HTTP upload.
---

# openship_backup_destination

A backup destination (org-level): where scheduled backups are stored —
S3-compatible storage, SFTP, the Openship server itself, local disk, or
HTTP upload.

Destinations are organization-owned. The platform stores credentials
encrypted and **never returns them**: credential attributes are write-only —
they live in the Terraform state (marked sensitive), are sent only when they
change, and a refresh never overwrites them. Name is unique per organization.
Deleting a destination is refused by the platform while backup policies
still reference it.

## Example Usage

```hcl
resource "openship_backup_destination" "s3" {
  name              = "offsite-s3"
  kind              = "s3_compatible"
  endpoint          = "https://s3.example.com"
  region            = "us-east-1"
  bucket            = "openship-backups"
  path_prefix       = "prod"
  access_key_id     = var.backup_access_key
  secret_access_key = var.backup_secret_key
}
```

## Schema

- `name` (required) — display name, unique per organization.
- `kind` (required, immutable) — `s3_compatible`, `sftp`, `openship_server`, `local`, `http_upload`.
- `endpoint`, `region`, `bucket`, `path_prefix` — S3-compatible settings.
- `ssh_host`, `ssh_port` (default 22), `ssh_user` — SFTP settings.
- `server_id` — with `openship_server`: reuse a connected server's SSH credentials.
- `access_key_id`, `secret_access_key`, `sftp_password`, `sftp_private_key`,
  `sftp_key_passphrase` — sensitive, write-only (never returned by the API).
- `is_default` — surface as the default one-click target in the dashboard.
- `id`, `last_verified_at` — computed.
