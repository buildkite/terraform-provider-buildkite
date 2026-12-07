resource "buildkite_deployable" "api" {
  name = "payments-api"
}

# A Component belongs to the organization, not to a Target.
resource "buildkite_component" "api" {
  name            = "payments-api"
  deployable_uuid = buildkite_deployable.api.uuid
}

# Changing deployable_uuid requires replacement. Destroy reserves the old name,
# so use a different name for a Component with a different Deployable binding.
