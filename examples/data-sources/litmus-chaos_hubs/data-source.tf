data "litmus-chaos_project" "payments" {
  name = "Payments"
}

# The hubs that were added to the project
data "litmus-chaos_hubs" "added" {
  project_id = data.litmus-chaos_project.payments.id
  default    = false
}
