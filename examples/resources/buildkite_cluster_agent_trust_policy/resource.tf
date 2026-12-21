resource "buildkite_cluster" "ci" {
  name = "CI"
}

resource "buildkite_cluster_queue" "linux" {
  cluster_id = buildkite_cluster.ci.id
  key        = "linux"
}

resource "buildkite_cluster_agent_trust_policy" "ci" {
  cluster_id            = buildkite_cluster.ci.uuid
  name                  = "Production agents"
  oidc_issuer           = "https://issuer.example.com"
  oidc_subject          = "system:serviceaccount:ci:agent-*"
  oidc_claim_conditions = "claims.environment == \"production\""
  permissions           = ["run_jobs", "upload_artifacts"]
  allow_all_queues      = false
  allowed_queue_ids     = [buildkite_cluster_queue.linux.uuid]
}

output "agent_token_audience" {
  value = buildkite_cluster_agent_trust_policy.ci.oidc_audience
}
