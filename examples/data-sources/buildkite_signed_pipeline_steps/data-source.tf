# JWKS via file
locals {
  repository = "git@github.com:my-org/my-repo.git"
}

data "buildkite_signed_pipeline_steps" "signed-steps" {
  repository  = local.repository
  jwks_file   = "/path/to/my/jwks-private.json"
  jwks_key_id = "my-key-id"

  unsigned_steps = <<YAML
steps:
- label: ":pipeline:"
  command: buildkite-agent pipeline upload
YAML
}

resource "buildkite_pipeline" "signed-pipeline" {
  name       = "my-signed-pipeline"
  repository = local.repository
  steps      = data.buildkite_signed_pipeline_steps.signed-steps.steps
}

# JWKS (JSON) string via Hashicorp Vault secret
data "vault_generic_secret" "pipeline-jwks" {
  path = "secret/pipelines/jwks"
}

data "buildkite_signed_pipeline_steps" "signed-steps" {
  repository = "git@github.com:my-org/my-repo.git"
  jwks       = data.vault_generic_secret.pipeline-jwks.data["private_key"]

  unsigned_steps = <<YAML
steps:
- label: ":pipeline:"
  command: buildkite-agent pipeline upload
YAML
}

resource "buildkite_pipeline" "signed-pipeline" {
  name       = "my-signed-pipeline"
  repository = "git@github.com:my-org/my-repo.git"
  steps      = data.buildkite_signed_pipeline_steps.signed-steps.steps
}

# AWS KMS
data "buildkite_signed_pipeline_steps" "signed-steps-aws-kms" {
  repository  = "git@github.com:my-org/my-repo.git"
  aws_kms_key = "alias/buildkite-pipeline-signing"

  unsigned_steps = <<YAML
steps:
- label: ":pipeline:"
  command: buildkite-agent pipeline upload
YAML
}

resource "buildkite_pipeline" "signed-pipeline-aws-kms" {
  name       = "my-signed-pipeline"
  repository = "git@github.com:my-org/my-repo.git"
  steps      = data.buildkite_signed_pipeline_steps.signed-steps-aws-kms.steps
}

# Google Cloud KMS
data "buildkite_signed_pipeline_steps" "signed-steps-gcp-kms" {
  repository  = "git@github.com:my-org/my-repo.git"
  gcp_kms_key = "projects/my-project/locations/global/keyRings/buildkite/cryptoKeys/pipeline-signing/cryptoKeyVersions/1"

  unsigned_steps = <<YAML
steps:
- label: ":pipeline:"
  command: buildkite-agent pipeline upload
YAML
}

resource "buildkite_pipeline" "signed-pipeline-gcp-kms" {
  name       = "my-signed-pipeline"
  repository = "git@github.com:my-org/my-repo.git"
  steps      = data.buildkite_signed_pipeline_steps.signed-steps-gcp-kms.steps
}
