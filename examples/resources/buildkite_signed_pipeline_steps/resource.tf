locals {
  repository = "git@github.com:my-org/my-repo.git"
}

# AWS KMS
resource "buildkite_signed_pipeline_steps" "signed-steps" {
  repository  = local.repository
  aws_kms_key = "alias/buildkite-pipeline-signing"

  unsigned_steps = <<YAML
steps:
- label: ":pipeline:"
  command: buildkite-agent pipeline upload
YAML
}

resource "buildkite_pipeline" "signed-pipeline" {
  name       = "my-signed-pipeline"
  repository = local.repository
  steps      = buildkite_signed_pipeline_steps.signed-steps.steps
}

# Google Cloud KMS
resource "buildkite_signed_pipeline_steps" "signed-steps-gcp-kms" {
  repository     = local.repository
  gcp_kms_key    = "projects/my-project/locations/global/keyRings/buildkite/cryptoKeys/pipeline-signing/cryptoKeyVersions/1"
  unsigned_steps = file("${path.module}/pipeline.yml")
}

# JWKS file
resource "buildkite_signed_pipeline_steps" "signed-steps-jwks" {
  repository     = local.repository
  jwks_file      = "/path/to/my/jwks-private.json"
  jwks_key_id    = "my-key-id"
  unsigned_steps = file("${path.module}/pipeline.yml")
}

# Sign again when the key behind an alias or file changes
resource "terraform_data" "signing_key" {
  input = "2026-12" # change this when you rotate the key
}

resource "buildkite_signed_pipeline_steps" "signed-steps-rotated" {
  repository     = local.repository
  aws_kms_key    = "alias/buildkite-pipeline-signing"
  unsigned_steps = file("${path.module}/pipeline.yml")

  lifecycle {
    replace_triggered_by = [terraform_data.signing_key]
  }
}
