data "litmus-chaos_project" "payments" {
  name = "Payments"
}

data "litmus-chaos_probes" "prometheus" {
  project_id = data.litmus-chaos_project.payments.id
  type       = "prometheus"
  tags       = ["slo"]
}
