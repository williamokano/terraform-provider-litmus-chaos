data "litmus-chaos_project" "payments" {
  name = "Payments"
}

data "litmus-chaos_environment" "staging" {
  project_id = data.litmus-chaos_project.payments.id
  name       = "staging"
}
