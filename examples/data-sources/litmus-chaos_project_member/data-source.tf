data "litmus-chaos_project" "payments" {
  name = "Payments"
}

data "litmus-chaos_project_member" "jane" {
  project_id = data.litmus-chaos_project.payments.id
  username   = "jane.doe"
}
