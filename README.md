# Terraform Provider for Litmus Chaos

Manage [Litmus](https://litmuschaos.io) as code. Litmus is an open-source chaos
engineering platform for Kubernetes; this provider talks to its control plane, so
projects, their members, infrastructures, probes and experiments can live alongside the
rest of your infrastructure.

Published on the [Terraform Registry](https://registry.terraform.io/providers/williamokano/litmus-chaos/latest).

## What it supports

| Type        | Name                          | What it does                                                                   |
|-------------|-------------------------------|--------------------------------------------------------------------------------|
| Resource    | `litmus-chaos_project`        | Create, rename, import, and delete projects                                    |
| Resource    | `litmus-chaos_environment`    | Create, change, import, and delete environments                                |
| Resource    | `litmus-chaos_project_member` | Invite users to a project, change their role, import, and remove them          |
| Resource    | `litmus-chaos_infrastructure` | Register, import, and delete infrastructures, with the manifest of their agent |
| Resource    | `litmus-chaos_hub`            | Add git repositories with faults to a project, change, import, and delete them |
| Resource    | `litmus-chaos_probe`          | Create, change, import, and delete probes                                      |
| Resource    | `litmus-chaos_experiment`     | Create, change, schedule, import, and delete experiments                       |
| Resource    | `litmus-chaos_user`           | Create users, set their password, import, and deactivate them                  |

There are data sources for all of them. The singular ones, such as `litmus-chaos_project`,
look up one by ID or name. The plural ones, such as `litmus-chaos_projects`, list the ones
that match some filters, such as a regular expression for the name, tags or a type.

Terraform saves experiments and can enable their schedule, but never runs one by itself.

Since version 0.6.0 it needs Terraform 1.11 or later, which can use passwords and git
credentials without storing them in the state. The manifest and access key of an
infrastructure are still in the state, so keep it private.

It is tested with Litmus 3.33.0. Versions 0.2.0 and older cannot manage projects on
Litmus 3.

> **Destroying a project deletes it from Litmus**, for good, since version 0.3.0. Older
> versions only removed it from the Terraform state. It needs Litmus 3.10.0 or later. To
> keep a project, use `terraform state rm` instead. Litmus leaves the environments of a
> deleted project behind, so delete them first. Only owners of a project can delete it.

A project deleted outside Terraform is created again. One that the account can no longer
access stays in the state, with an error.

Version 1.0.0 removes the attribute `last_updated` of `litmus-chaos_project`, which only
told when Terraform last changed it. Remove any reference to it before upgrading.

Since version 0.3.0 there are no builds for 32-bit Windows on ARM, which Go no longer
supports.

## Usage

```terraform
terraform {
  required_providers {
    litmus-chaos = {
      source  = "williamokano/litmus-chaos"
      version = "~> 1.0"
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

resource "litmus-chaos_environment" "staging" {
  project_id = litmus-chaos_project.payments.id
  name       = "staging"
  type       = "NON_PROD"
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

These settings can come from the provider block or from an environment variable. For each
setting, the provider block wins. A token from either place wins over a username and
password; set `token = ""` to ignore `LITMUS_CHAOS_TOKEN`.

The account must have changed its initial password, or Litmus refuses to create projects.

| Argument   | Environment variable    | Notes                                        |
|------------|-------------------------|----------------------------------------------|
| `host`     | `LITMUS_CHAOS_HOST`     | URL of the Litmus control plane. Required    |
| `token`    | `LITMUS_CHAOS_TOKEN`    | API token. Recommended                       |
| `username` | `LITMUS_CHAOS_USERNAME` | Needed with `password` when there is no token |
| `password` | `LITMUS_CHAOS_PASSWORD` | Needed with `username` when there is no token |

If the GraphQL API is not at `/api/query`, set its path in the `LITMUS_CHAOS_GRAPHQL_PATH`
environment variable. It has no argument.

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
[Terraform](https://developer.hashicorp.com/terraform/install) 1.11 or later, and Docker for the
acceptance tests.

```shell
make build     # build
make generate  # format the examples and regenerate docs/
make lint      # golangci-lint
make test      # unit tests
make up        # local Litmus on http://localhost:1337, and a k3s cluster
make testacc   # every test, against that Litmus
make down      # stop it and delete its data
```

The tests ignore the `LITMUS_CHAOS_*` variables, so they cannot reach a real Litmus by
accident. To use another one, set `LITMUS_TEST_HOST`, `LITMUS_TEST_USERNAME` and
`LITMUS_TEST_PASSWORD`, with an admin who has already changed the initial password. The
tests create users, which Litmus can only deactivate afterwards.

Releases are cut by running the *Release* workflow, which picks the version from the
commit messages.

## License

[MPL-2.0](LICENSE)
