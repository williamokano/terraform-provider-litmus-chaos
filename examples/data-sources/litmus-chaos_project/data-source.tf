# By name, for the projects that the account is a member of
data "litmus-chaos_project" "payments" {
  name = "Payments"
}

# By ID
data "litmus-chaos_project" "by_id" {
  id = "96fc3e7d-33ad-4891-8be2-ae4a30ba76cf"
}
