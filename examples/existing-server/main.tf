# OpenTofu development overrides while the provider is local
# (plan §9 Phase 4: registry registration comes later).
#
# Build the provider, then point OpenTofu at the build:
#   go build -o terraform-provider-openship .
#   export TF_CLI_CONFIG_FILE=$PWD/openship-dev.tofurc
#
# openship-dev.tofurc:
#   provider_installation {
#     dev_overrides {
#       "registry.opentofu.org/liodali/openship" = "/absolute/path/to/terraform-provider-openship"
#     }
#     direct {}
#   }
#
# With dev_overrides set, `tofu init` is unnecessary; plan/apply run the local binary.

terraform {
  required_version = ">= 1.11.0, < 2.0.0"

  required_providers {
    openship = {
      source = "registry.opentofu.org/liodali/openship" # proposed; not published yet
      # With the gitignored openship-dev.tofurc dev override, `tofu init`
      # is unnecessary and plan/apply run the locally built binary.
    }
  }
}

variable "production_server_id" {
  type = string
}

provider "openship" {
  endpoint        = "http://localhost:4000"
  organization_id = "org_example"
  # Omit `token` and export OPENSHIP_TOKEN instead — it must never live in code.
}

data "openship_server" "disposable" {
  id = var.production_server_id
}

resource "openship_project" "backend" {
  name      = "backend"
  server_id = data.openship_server.disposable.id
}

output "project_id" {
  value = openship_project.backend.id
}
