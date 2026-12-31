resource "litmus-chaos_project" "payments" {
  name = "Payments"
}

resource "litmus-chaos_hub" "public" {
  project_id = litmus-chaos_project.payments.id
  name       = "public-faults"
  url        = "https://github.com/litmuschaos/chaos-charts"
  branch     = "master"
}

variable "git_token" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "litmus-chaos_hub" "private" {
  project_id = litmus-chaos_project.payments.id
  name       = "private-faults"
  url        = "https://github.com/example/faults"
  branch     = "main"

  # Not stored in the state. Change the version to send a new token.
  auth_type              = "TOKEN"
  token_wo               = var.git_token
  credentials_wo_version = 1
}
