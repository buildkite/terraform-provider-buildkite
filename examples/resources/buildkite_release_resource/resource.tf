resource "buildkite_deployable" "api" {
  name = "payments-api"
  type = "oci_image"
}

resource "buildkite_release_resource" "api_production" {
  name            = "payments-api-production-au"
  deployable_uuid = buildkite_deployable.api.uuid
  labels = {
    environment = "production"
    region      = "au"
  }
}

# The entire label map is managed: removing a key removes it remotely.
# Changing the name renames in place. Changing deployable_uuid requires replacement.
# No versions are published and no deployment state is managed here.
