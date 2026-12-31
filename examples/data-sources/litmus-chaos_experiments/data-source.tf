data "litmus-chaos_project" "payments" {
  name = "Payments"
}

# The experiments with a schedule, even if it is paused
data "litmus-chaos_experiments" "scheduled" {
  project_id = data.litmus-chaos_project.payments.id
  scheduled  = true
}
