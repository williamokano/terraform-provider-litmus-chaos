resource "litmus-chaos_project" "payments" {
  name = "Payments"
}

# Only admins can look up other users. Others need to know the ID.
data "litmus-chaos_user" "jane" {
  username = "jane.doe"
}

resource "litmus-chaos_project_member" "jane" {
  project_id = litmus-chaos_project.payments.id
  user_id    = data.litmus-chaos_user.jane.id
  role       = "Executor"
}
