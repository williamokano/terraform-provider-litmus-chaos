# Configuration-based authentication

terraform {
  required_providers {
    litmus-chaos = {
      source = "williamokano/litmus-chaos"
    }
  }
}

provider "litmus-chaos" {

}

# Look up a user
data "litmus-chaos_user" "user_foo" {
  username = "jane.doe"
}

output "user_foo_id" {
  value = data.litmus-chaos_user.user_foo.id
}