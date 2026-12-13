# Import an existing project WITHOUT triggering a deployment.
#
#   tofu import openship_project.backend <project-id>
#
# After import, align the configuration with the current state (the first
# plan must be reviewed and should reach a no-op diff).

import {
  to = openship_project.backend
  id = "prj_example"
}

resource "openship_project" "backend" {
  name      = "backend"
  server_id = var.production_server_id
}

variable "production_server_id" {
  type = string
}
