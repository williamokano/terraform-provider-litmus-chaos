# Admins who can log in
data "litmus-chaos_users" "admins" {
  role   = "admin"
  active = true
}
