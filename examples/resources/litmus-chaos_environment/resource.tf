resource "litmus-chaos_project" "payments" {
  name = "Payments"
}

resource "litmus-chaos_environment" "staging" {
  project_id  = litmus-chaos_project.payments.id
  name        = "staging"
  type        = "NON_PROD"
  description = "Where new versions are tried first"
  tags        = ["team-payments"]
}
