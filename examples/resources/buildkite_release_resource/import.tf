import {
  to = buildkite_release_resource.api_production
  id = "01a1b2c3-4d5e-7f60-8a1b-2c3d4e5f6a7b"
}

# Resources replace buildkite_target, buildkite_component and buildkite_component_instance.
# Forget those without archiving them, then import each Resource by UUID.
removed {
  from = buildkite_component_instance.api
  lifecycle {
    destroy = false
  }
}
