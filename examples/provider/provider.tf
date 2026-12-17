terraform {
  required_version = ">= 1.11"

  required_providers {
    buildkite = {
      source  = "buildkite/buildkite"
      version = "~> 1.0"
    }
  }
}

# Configure the Buildkite Provider
provider "buildkite" {
  organization = "buildkite"
  # Use the `BUILDKITE_API_TOKEN` environment variable so the token is not committed
  # api_token = ""
}

# Or authenticate in a Buildkite job with workload identity federation
provider "buildkite" {
  organization = "acme-inc"
  workload_identity {
    client_id = "YOUR_CLIENT_ID"
  }
}

# Add a pipeline
resource "buildkite_pipeline" "pipeline" {
  # ...
}
