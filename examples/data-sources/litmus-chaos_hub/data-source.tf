data "litmus-chaos_project" "payments" {
  name = "Payments"
}

# The hub that comes with Litmus
data "litmus-chaos_hub" "default" {
  project_id = data.litmus-chaos_project.payments.id
  name       = "Litmus ChaosHub"
}
