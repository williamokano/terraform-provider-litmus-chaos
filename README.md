# Terraform Provider for Litmus Chaos

Manage [Litmus](https://litmuschaos.io) projects as code. Litmus is an open-source
chaos engineering platform for Kubernetes; this provider talks to its control plane,
so projects can be created, renamed, and imported alongside the rest of your
infrastructure.

Published on the [Terraform Registry](https://registry.terraform.io/providers/williamokano/litmus-chaos/latest).

## What it supports

| Type        | Name                   | What it does                                       |
|-------------|------------------------|----------------------------------------------------|
| Resource    | `litmus-chaos_project` | Create, rename, and import projects                |
| Data source | `litmus-chaos_user`    | Look up a user's ID, name, email, and role by username |

Environments and chaos experiments are not supported yet.

> **Destroying a project does not delete it.** The provider does not implement project
> deletion, so `terraform destroy` only removes the project from the Terraform
> state. It stays in Litmus.

## Usage

```terraform
terraform {
  required_providers {
    litmus-chaos = {
      source  = "williamokano/litmus-chaos"
      version = "~> 0.2"
    }
  }
}

provider "litmus-chaos" {
  host = "https://litmus.example.com"
  # The token is read from LITMUS_CHAOS_TOKEN
}

resource "litmus-chaos_project" "payments" {
  name = "Payments"
}

data "litmus-chaos_user" "jane" {
  username = "jane.doe"
}

output "jane_role" {
  value = data.litmus-chaos_user.jane.role
}
```

Import an existing project by its ID:

```shell
terraform import litmus-chaos_project.payments "96fc3e7d-33ad-4891-8be2-ae4a30ba76cf"
```

## Configuration

Every setting can come from the provider block or from an environment variable. The
provider block wins when both are set.

| Argument   | Environment variable    | Notes                                        |
|------------|-------------------------|----------------------------------------------|
| `host`     | `LITMUS_CHAOS_HOST`     | URL of the Litmus control plane. Required    |
| `token`    | `LITMUS_CHAOS_TOKEN`    | API token. Recommended                       |
| `username` | `LITMUS_CHAOS_USERNAME` | Needed with `password` when there is no token |
| `password` | `LITMUS_CHAOS_PASSWORD` | Needed with `username` when there is no token |

Keep credentials out of your `.tf` files and prefer a token over a username and password.

Full reference: [`docs/`](docs/index.md). More examples: [`examples/`](examples).

## How it is built

The provider uses HashiCorp's
[Terraform Plugin Framework](https://github.com/hashicorp/terraform-plugin-framework).
The API calls live in a separate Go library,
[litmus-chaos-thin-client](https://github.com/williamokano/litmus-chaos-thin-client),
which can be used without Terraform.

## Development

You need [Go](https://go.dev/doc/install) 1.21.3 or later and
[Terraform](https://developer.hashicorp.com/terraform/install).

```shell
go build ./...      # build
go generate ./...   # format the examples and regenerate docs/
make testacc        # acceptance tests
```

The acceptance tests create real projects. They expect a Litmus control plane at
`http://localhost:1337` and a valid token, both set in
`internal/provider/provider_test.go`. They do not run in CI yet.

## License

[MPL-2.0](LICENSE)
