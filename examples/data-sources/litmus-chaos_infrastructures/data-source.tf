data "litmus-chaos_project" "payments" {
  name = "Payments"
}

# The infrastructures whose agent is connected
data "litmus-chaos_infrastructures" "connected" {
  project_id = data.litmus-chaos_project.payments.id
  active     = true
  scope      = "cluster"
}
