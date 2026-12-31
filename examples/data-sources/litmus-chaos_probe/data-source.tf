data "litmus-chaos_project" "payments" {
  name = "Payments"
}

data "litmus-chaos_probe" "health" {
  project_id = data.litmus-chaos_project.payments.id
  name       = "payments-health"
}
