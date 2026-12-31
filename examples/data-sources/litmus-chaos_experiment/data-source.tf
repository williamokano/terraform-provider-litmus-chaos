data "litmus-chaos_project" "payments" {
  name = "Payments"
}

data "litmus-chaos_experiment" "pod_delete" {
  project_id = data.litmus-chaos_project.payments.id
  name       = "pod-delete"
}
