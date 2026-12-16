---
page_title: Keep agent tokens out of Terraform state
---

# Keep agent tokens out of Terraform state

Inject `BUILDKITE_API_TOKEN` from your runner's secret store for both plan and apply. Leave `api_token` out of the provider block. Alternatively, use `api_token = var.api_token` with a `sensitive`, `ephemeral` string variable on Terraform 1.10 or later. Provider configuration does not support write-only arguments. `sensitive` alone only hides values in ordinary CLI output.

Buildkite generates the agent token and returns it once, at creation. Terraform's `_wo` arguments accept inputs, so they cannot replace this computed result. Set `token_file` on a **new** `buildkite_cluster_agent_token` or `buildkite_agent_token` to deliver the value directly to the machine running the provider. Terraform stores the path and metadata, and `token` is null. Without `token_file`, Terraform still stores `token` in state.

```terraform
terraform {
  required_providers {
    buildkite = { source = "buildkite/buildkite" }
  }
}

provider "buildkite" {
  organization = "example"
}

variable "cluster_graphql_id" {
  type = string
}

resource "buildkite_cluster_agent_token" "workers" {
  cluster_id  = var.cluster_graphql_id
  description = "Worker pool"
  token_file  = "/run/private/worker-token-v1"
}
```

Use a private directory on a trusted runner, preferably a memory-backed filesystem outside the checkout. The provider creates a **new plaintext file** with Unix mode `0600`. Use a new path for every replacement. Never put credentials in the path or description. On remote runners, arrange the handoff on that runner before it disappears.

After a successful apply, have a trusted process stream the file into your secret manager. Inject it as `BUILDKITE_AGENT_TOKEN` at agent startup. Keep the API token away from agents. Disable tracing, exclude the file from artifacts and backups, and remove it after handoff. Don't read it back into Terraform with `file()`, a normal data source, or an output.

Terraform never refreshes or deletes the file. If delivery fails, Buildkite may already have issued the token. Check for a partial file and review the token ID before replacing it. Revoke any untracked token. A lost value cannot be recovered.

Adding, changing or removing `token_file` replaces the token. Removing it restores state storage. For uninterrupted rotation, create a second resource with a fresh path, switch agents, then retire the old token. Migration plans, backups and historical state can still contain old credentials. Rotate exposed credentials and protect those artifacts.

## Passing a token to a write-only input

If a separate Terraform configuration needs to send an existing token to a secret store, supply it from the secret manager as an ephemeral variable at plan and apply. For example, with Terraform 1.11.1 or later, an existing `buildkite_cluster_secret` configuration can use these arguments:

```terraform
variable "agent_token" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "buildkite_cluster_secret" "agent" {
  cluster_id       = "01234567-89ab-cdef-0123-456789abcdef"
  key              = "WORKER_REGISTRATION_TOKEN"
  value_wo         = var.agent_token
  value_wo_version = "1"
  policy           = <<-EOT
    - pipeline_slug: trusted-worker-launcher
      build_branch: main
  EOT
}
```

Increment the non-secret version on rotation. Restrict access to trusted consumers: a cluster secret requires an authenticated agent and cannot bootstrap that agent. Passing a stateful resource's `.token` into `value_wo` would still leave the original in state.
