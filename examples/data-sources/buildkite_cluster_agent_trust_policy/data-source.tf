data "buildkite_cluster_agent_trust_policy" "ci" {
  cluster_id = "01234567-89ab-cdef-0123-456789abcdef"
  id         = "0190a0f0-0000-7000-8000-000000000002"
}

output "agent_token_audience" {
  value = data.buildkite_cluster_agent_trust_policy.ci.oidc_audience
}
