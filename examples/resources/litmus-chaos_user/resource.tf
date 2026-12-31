variable "jane_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "litmus-chaos_user" "jane" {
  username = "jane.doe"
  role     = "user"
  name     = "Jane Doe"
  email    = "jane.doe@example.com"

  # Not stored in the state. Change the version to set a new password.
  password_wo         = var.jane_password
  password_wo_version = 1
}
