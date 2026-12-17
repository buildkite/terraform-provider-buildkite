resource "buildkite_deployable" "api" {
  name = "payments-api"
  type = "oci_image"
}

# Destroy archives this registration and reserves its name.
# Set allow_unarchive_on_create = true only to restore an archived registration.
