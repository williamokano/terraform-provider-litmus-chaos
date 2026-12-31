# Terraform Provider for Litmus Chaos

Manage [Litmus](https://litmuschaos.io) projects as code. Litmus is an open-source
chaos engineering platform for Kubernetes; this provider talks to its control plane,
so projects can be created, renamed, and imported alongside the rest of your
infrastructure.

Published on the [Terraform Registry](https://registry.terraform.io/providers/williamokano/litmus-chaos/latest).

## What it supports

| Type        | Name                   | What it does                                       |
|-------------|------------------------|----------------------------------------------------|
| Resource    | `litmus-chaos_project` | Create, rename, import, and delete projects        |
| Data source | `litmus-chaos_user`    | Look up a user's ID, name, email, and role by username |

Environments and chaos experiments are not supported yet.

It is tested with Litmus 3.33.0. Versions 0.2.0 and older cannot manage projects on
Litmus 3.

> **Destroying a project deletes it from Litmus**, for good, since version 0.3.0. Older
> versions only removed it from the Terraform state. It needs Litmus 3.10.0 or later. To
> keep a project, use `terraform state rm` instead. Litmus leaves the environments of a
> deleted project behind, so delete them first.

## Usage

```terraform
terraform {
  required_providers {
    litmus-chaos = {
      source  = "williamokano/litmus-chaos"
      version = "~> 0.3"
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

You need [Go](https://go.dev/doc/install) 1.27 or later,
[Terraform](https://developer.hashicorp.com/terraform/install), and Docker for the
acceptance tests.

```shell
make build     # build
make generate  # format the examples and regenerate docs/
make lint      # golangci-lint
make test      # unit tests
make up        # local Litmus on http://localhost:1337
make testacc   # every test, against that Litmus
make down      # stop it and delete its data
```

To test against another Litmus, set `LITMUS_CHAOS_HOST` and the credentials as in
[Configuration](#configuration). The tests create and delete projects, and create a user
that Litmus cannot delete.

Releases are cut by running the *Release* workflow, which picks the version from the
commit messages.

## License

[MPL-2.0](LICENSE)
