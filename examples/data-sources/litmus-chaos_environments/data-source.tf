data "litmus-chaos_project" "payments" {
  name = "Payments"
}

data "litmus-chaos_environments" "production" {
  project_id = data.litmus-chaos_project.payments.id
  type       = "PROD"
}
