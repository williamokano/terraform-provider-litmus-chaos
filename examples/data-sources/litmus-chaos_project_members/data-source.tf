data "litmus-chaos_project" "payments" {
  name = "Payments"
}

# The users who have not accepted their invitation yet
data "litmus-chaos_project_members" "invited" {
  project_id = data.litmus-chaos_project.payments.id
  invitation = "Pending"
}
