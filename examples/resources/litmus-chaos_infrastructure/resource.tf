resource "litmus-chaos_project" "payments" {
  name = "Payments"
}

resource "litmus-chaos_environment" "staging" {
  project_id = litmus-chaos_project.payments.id
  name       = "staging"
  type       = "NON_PROD"
}

resource "litmus-chaos_infrastructure" "staging" {
  project_id     = litmus-chaos_project.payments.id
  environment_id = litmus-chaos_environment.staging.id
  name           = "staging-cluster"
  scope          = "cluster"
}

# Installs the agent: terraform output -raw agent_manifest | kubectl apply -f -
# Only do it once, because Litmus gives the agent another key when it connects.
output "agent_manifest" {
  value     = litmus-chaos_infrastructure.staging.manifest
  sensitive = true
}
