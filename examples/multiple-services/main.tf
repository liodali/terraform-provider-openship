# Multiple container services under one project, deployed from prebuilt
# images. OpenTofu owns image/ports/command/environment; the dashboard keeps
# owning scaling and secrets. Update an image with:
#
#   tofu apply   (the scoped deployment recreates only this service)
#
# Images: prefer digest-pinned references (repo@sha256:...) — an unchanged
# mutable tag does not produce a plan diff.

terraform {
  required_version = ">= 1.11.0, < 2.0.0"

  required_providers {
    openship = {
      source = "registry.opentofu.org/liodali/openship" # proposed; not published yet
    }
  }
}

variable "production_server_id" {
  type = string
}

provider "openship" {
  endpoint        = var.openship_endpoint
  organization_id = var.openship_organization_id
  # token: export OPENSHIP_TOKEN in the runner environment instead.
}

variable "openship_endpoint" {
  type = string
}

variable "openship_organization_id" {
  type = string
}

data "openship_server" "production" {
  id = var.production_server_id
}

resource "openship_project" "app" {
  name      = "backend"
  server_id = data.openship_server.production.id
}

resource "openship_service" "api" {
  project_id = openship_project.app.id
  name       = "api"
  image      = "ghcr.io/example/api@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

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

resource "openship_service" "worker" {
  project_id = openship_project.app.id
  name       = "worker"
  image      = "ghcr.io/example/api@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

  command_argv = ["node", "worker.js"]

  environment = {
    NODE_ENV = "production"
    QUEUE    = "default"
  }
}
