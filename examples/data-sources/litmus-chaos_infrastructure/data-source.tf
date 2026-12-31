data "litmus-chaos_project" "payments" {
  name = "Payments"
}

data "litmus-chaos_infrastructure" "staging" {
  project_id = data.litmus-chaos_project.payments.id
  name       = "staging-cluster"
}
