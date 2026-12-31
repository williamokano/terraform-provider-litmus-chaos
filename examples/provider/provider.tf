# Prefer an API token. Without the argument, it is read from LITMUS_CHAOS_TOKEN.
provider "litmus-chaos" {
  host  = "https://litmus.example.com"
  token = var.litmus_token
}

# A username and password also work, but only without a token, not even in
# LITMUS_CHAOS_TOKEN. Avoid the admin user for automation.
provider "litmus-chaos" {
  alias    = "user_pass"
  host     = "https://litmus.example.com"
  username = var.litmus_username
  password = var.litmus_password
}
