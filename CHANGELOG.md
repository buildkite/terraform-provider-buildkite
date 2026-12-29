# Changelog

## Unreleased

### Features

* Add the `buildkite_cluster_agent_trust_policy` resource and data source to manage OIDC agent registration in a cluster and read the audience URN for the issuer.
* Add `workload_identity` provider block (`client_id`, `oidc_token_file`, `scopes`, and `lifetime`) and `oauth_url` provider attribute to authenticate with Buildkite workload identity federation and renew short-lived API tokens before they expire. Inside a Buildkite job on `buildkite-agent` 4.23.0 or later, the provider requests tokens automatically via `buildkite-agent api request-token` when `oidc_token_file` is omitted; older agents and external CI runners can pass a pre-minted token via `oidc_token_file`.
* Add the `buildkite_signed_pipeline_steps` resource, which signs pipeline steps with `aws_kms_key`, `gcp_kms_key`, or `jwks_file` during apply and keeps the signed steps in state. Plans no longer need signing permissions, and unchanged steps no longer show a new signature on every plan. To switch from the data source, change `data` to `resource` and remove `data.` from references; the pipeline updates once. The resource has no inline `jwks` attribute, so keys never reach state: use `aws_kms_key`, `gcp_kms_key`, or `jwks_file` instead.

### Changed

* `buildkite_cluster` no longer requires the `write_clusters` REST scope to set `hosted_git_mirror_enabled` when creating or replacing a cluster. Changing the setting on an existing cluster still requires that scope.

### Fixed

* `buildkite_pipeline_webhook`, `buildkite_organization_rule`, and `buildkite_registry` now recover missing details after a successful create so Terraform can track the resource instead of planning to create it again. If the provider can't identify a new registry, it explains how to import it.
* `buildkite_cluster_queue` now pauses dispatch on a new queue before setting `retry_agent_affinity`. If the affinity update fails, a queue created with `dispatch_paused = true` stays paused instead of dispatching jobs.

## [1.54.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.53.0...v1.54.0)

### Changed

* The preview Releases `buildkite_deployable` resource now requires `type`, either `generic` or `oci_image`, because the API requires it to create a Deployable. Add `type = "generic"` to existing Deployables. Changing the type requires replacement and a new name.

### Fixed

* `buildkite_organization_membership` now sends the required trigger choice when removing an active member. Set `disable_triggers_on_destroy` to `true` or `false` and run `terraform apply` before removing or replacing the resource. Downgrades and pending invitation revocations don't require this setting.

## [1.53.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.52.0...v1.53.0)

### Features

* `buildkite_signed_pipeline_steps` now signs with ES384 when `aws_kms_key` refers to an AWS KMS `ECC_NIST_P384` key. This requires `buildkite-agent` 4.15.0 or later; Terraform signs with the key regardless of agent version, but an older agent rejects it at startup.

### Fixed

* `buildkite_pipeline_schedule` now keeps previously recorded environment variables when Buildkite hides them during refresh. Terraform warns that it cannot detect external changes to those values. Updating other schedule settings leaves the variables untouched.

### Dependencies

* Update the Go toolchain to 1.27.5 and GoReleaser to v2.20.6.
* Update the AWS SDK for Go, Google API client libraries, `gqlparser`, and indirect Go dependencies.

## [1.52.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.51.0...v1.52.0)

### Features

* Add `aws_kms_key` and `gcp_kms_key` attributes to the `buildkite_signed_pipeline_steps` data source, letting it sign pipeline steps with AWS KMS or Google Cloud KMS without exposing the private key to Terraform.
* Add `webhook.token_wo` and `webhook.token_wo_version` to `buildkite_notification_service`, allowing webhook tokens to stay out of plans and state with Terraform 1.11.1 or later.

### Fixed

* `buildkite_cluster` now honors `hosted_git_mirror_enabled = false` or `true` when creating or replacing a cluster. Explicit values require the `write_clusters` scope. Omitting the setting uses Buildkite's default for new clusters and preserves existing preferences.
* SUP-4714: Preserve empty pipeline emoji, cluster emoji and color, and test suite emoji when the API returns null, avoiding apply failures and recurring diffs. Reject leading or trailing whitespace on these attributes and test suite color, because the API strips it and causes the same inconsistency.

### Dependencies

* Update GoReleaser to v2.20.5.

## [1.51.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.50.0...v1.51.0)

### Changed

* Add the preview Releases `buildkite_release_resource` resource, which registers one deployed thing with its Deployable and labels at the Releases `/releases/resources` API. Buildkite Releases is a preview feature and is not yet generally available.
* SUP-9121: `buildkite_signed_pipeline_steps` now rejects ML-DSA keys. The error is "signing pipelines with ML-DSA-65 keys isn't supported yet". The Buildkite agent doesn't sign with ML-DSA keys yet either.
* SUP-9121: JWKS parsing in `buildkite_signed_pipeline_steps` is stricter. A JWKS now fails to parse if any key has a `use` other than `sig` or `enc`, duplicate JSON members, or invalid UTF-8. As before, any key that fails to parse fails the whole JWKS.
* SUP-9121: The `buildkite_signed_pipeline_steps` docs now recommend ES512 for new keys instead of EdDSA. This matches the Buildkite agent's signing guidance. ES512 signatures change on each run. Pipelines that use them show a diff on each plan.
* SUP-9121: Building the provider from source now requires Go 1.27.3 or newer.

### Dependencies

* SUP-9121: Update `github.com/buildkite/go-pipeline` to v0.21.0.
* SUP-9121: Update `github.com/lestrrat-go/jwx` from v3 to v4.7.1.
* SUP-9121: Update golangci-lint to v2.15.0.

## [1.50.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.49.0...v1.50.0)

### Changed

* Rename the preview Releases `buildkite_deployment_artifact` resource to `buildkite_deployable`. To keep existing registrations, rename the resource in configuration and add a `moved` block from `buildkite_deployment_artifact.<name>` to `buildkite_deployable.<name>`. The provider now calls the Releases `/deployables` API paths.

### Fixed

* SUP-9011: Stop `buildkite_pipeline` updates from briefly switching a pipeline with a custom `slug` to the slug generated from its name. Jobs started in that window kept the generated `BUILDKITE_PIPELINE_SLUG` for their whole run. With a custom `slug`, the name is now sent in the same request as the slug.
* Plan no change when a custom `slug` is removed from `buildkite_pipeline` without renaming it. The API keeps the current slug and only generates a new one from the `name` when the name changes, so the plan no longer shows the slug as `(known after apply)`.

### Dependencies

* Update `github.com/buildkite/go-pipeline` to v0.19.1, and the acceptance-test project's Buildkite provider to v1.49.0.

## [1.49.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.48.1...v1.49.0)

### Features

* Add the preview Releases `buildkite_deployment_artifact` registration resource, with UUID import, in-place renaming, archive-on-destroy, and explicit opt-in restoration of matching archived registrations. Buildkite Releases is a preview feature and is not yet generally available.

### Fixed

* Stop printing `buildkite_pipeline.webhook_url` in plans for in-place updates. Since 1.42.1 every update planned it as `(known after apply)`, so `terraform plan` showed the current URL, which can be used to trigger builds. The URL is now kept from state unless `repository` changes, and is still planned as unknown when the refreshing token cannot see it.

### Dependencies

* Update `github.com/buildkite/go-pipeline` to v0.19.0 and `github.com/hashicorp/terraform-plugin-sdk/v2` to v2.41.1, along with indirect Go module updates.
* Update GoReleaser to v2.20.3.
* Update the `docker-compose` Buildkite plugin to v5.17.0, the `ossf-scorecard` plugin to v1.2.0, and the acceptance-test project's Buildkite provider to v1.48.0.

## [1.48.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.48.0...v1.48.1)

### Fixed

* Show the API's validation message for `buildkite_workload_identity` requests that return HTTP 422. Other API response bodies stay out of error messages.
* Update `buildkite_workload_identity` resource grant documentation to include `cluster` and `team`.

### Internal

* Sweep orphaned acceptance-test resources after acceptance runs, run isolated admin and non-admin acceptance tests concurrently, and set explicit organization API settings baselines in tests.

## [1.48.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.47.0...v1.48.0)

### Features

* FODA-2185: Add the `buildkite_workload_identity` resource to manage workload identities, which exchange OIDC tokens from trusted issuers for Buildkite API access tokens, including their claims, claim conditions, token scopes, and resource grants.
* FODA-2268: Add `allowed_browser_ip_entries` to `buildkite_organization`. This feature is still in progress.

### Fixed

* SUP-8858: Validate that pipeline comment commands are single non-empty words without whitespace, rejecting values such as `/bk review` before apply instead of producing an inconsistent result after apply.
* Leave REST API response bodies out of error messages, because they may contain sensitive details.

### Dependencies

* Update the Go toolchain to v1.27.4, Terraform in the development image to 1.17, and GoReleaser to v2.20.2.
* Update the acceptance-test project's Buildkite provider to v1.47.0.

## [1.47.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.46.0...v1.47.0)

### Features

* Add the `buildkite_cluster_agent_image` resource to manage custom agent images for Linux hosted agents, with import by ID or name.
* SUP-2651: Add the `buildkite_cluster_agent_image` data source to look up custom hosted agent images by ID or name within a cluster.

### Fixed

* Return every portal from the `buildkite_portals` data source. It read only the first page of the paginated list endpoint, so organizations with more than 30 portals got the first 30. Pages are now followed through the `Link` header, 100 at a time.
* Clear `description` and `allowed_ip_addresses` on `buildkite_portal` when they are removed from configuration, instead of failing the apply with an inconsistent result while the portal keeps the old values.
* Fix `buildkite_pipeline` default team lookup for pipelines with more than one page of teams, which queried later pages with the wrong pipeline slug.
* Report the API's error when refreshing `buildkite_cluster`, `buildkite_pipeline` or `buildkite_cluster_secret` fails, instead of replacing it with a generic timeout.

### Dependencies

* Update `golang.org/x/sync` to v0.25.0, GoReleaser to v2.20.0, and the `golang:1.27.3` image digest.
* Update the `aws-assume-role-with-web-identity` Buildkite plugin to v1.8.2 and the acceptance-test project's Buildkite provider to v1.46.0.

### Internal

* Restore non-admin acceptance tests with expanded coverage, use retry-aware acceptance clients, and give each retried create, update or delete step one shared deadline.

## [1.46.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.45.0...v1.46.0)

### Features

* PF-10060: Add `allowed_api_ip_entries` to `buildkite_organization` for IP/CIDR allowlist entries with optional descriptions, while retaining address-only configurations. Requires the tuple allowlist REST API before release or use.

### Fixed

* PB-4320: Preserve Origin `provider_settings.cancel_deleted_branch_builds` during refresh and import, avoiding recurring plan changes when the saved setting matches configuration.

### Internal

* Reduce acceptance-test setup and scheduling overhead, separate unit and live acceptance suites, and retain test timing artifacts in CI.

## [1.45.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.44.0...v1.45.0)

### Features

* TE-7714: Add `test_state_management` and `allowed_test_states` to `buildkite_test_suite`, with create, read/import, and in-place update support.
* Add the `buildkite_pipeline_webhook_trigger` resource to manage generic incoming webhook triggers that create pipeline builds, with build overrides, filtering, and import support. Uses the public-preview pipeline triggers API.

### Fixed

* Add `webhook.url_wo` and `webhook.url_wo_version` to `buildkite_notification_service`, allowing credential-bearing webhook destination URLs to stay out of plans and state with Terraform 1.11.1 or later.

### Dependencies

* Update `github.com/vektah/gqlparser/v2` to v2.5.64, `github.com/lestrrat-go/jwx/v3` to v3.4.0, `github.com/agnivade/levenshtein` to v1.2.2, and `github.com/goccy/go-json` to v0.11.2.
* Update the `aws-assume-role-with-web-identity` Buildkite plugin to v1.8.1, the `docker-compose` plugin to v5.16.0, and the acceptance-test project's Buildkite provider to v1.43.0.

## [1.44.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.43.0...v1.44.0)

### Features

* SUP-7777: Add `hosted_git_mirror_enabled` and `hosted_container_cache_enabled` to `buildkite_cluster`.

### Fixed

* PB-3878: Preserve Origin pull request settings during refresh and import: skip existing commits, label changes, ready-for-review, reopening, edits, base-branch changes, and submitted reviews.
* New GitHub, GitHub Enterprise, Bitbucket Cloud, and Origin pipelines now retain the server default `true` when `provider_settings` omits `skip_pull_request_builds_for_existing_commits`. Previously, Terraform wrote `false`. Explicit values and existing known values of this setting are unchanged.
* Report pipeline schedule deletion errors when the parent pipeline is missing or inaccessible, rather than removing a schedule from state that may still exist in Buildkite.

### Dependencies

* Update `golang.org/x/sync` to v0.24.0 and `github.com/vektah/gqlparser/v2` to v2.5.63.
* Update the Terraform 1.16 container digest and the acceptance-test project's Buildkite provider to v1.42.1.

## [1.43.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.42.1...v1.43.0)

### Features

* Add `use_github_app_token` to `buildkite_cluster_queue`, so jobs on a self-hosted queue can check out GitHub repositories with a short-lived Buildkite-issued GitHub App token instead of a long-lived credential on the agent.
* Add `flaky_detection` to `buildkite_test_suite` to opt out of creating the default flaky-detection workflow and label. Defaults to `true` and only takes effect when creating a suite.
* Add the `buildkite_test_suite_workflow` resource with create, read, update, delete, and import support. Monitor settings, filters, and actions update in place; changing the monitor type or test suite replaces the workflow.

### Fixed

* Build the provider with Go 1.27.3 to reject compromised eMudhra intermediate CA certificate chains (CVE-2026-111943).
* Fix the `buildkite_test_suite` data source example to use `test_suite_id` instead of `suite_id`.

### Dependencies

* Update GoReleaser to v2.18.3.
* Update the `aws-assume-role-with-web-identity` Buildkite plugin to v1.8.0 and the acceptance-test project's Buildkite provider to v1.42.0.

## [1.42.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.42.0...v1.42.1)

### Fixed

* Fix `buildkite_pipeline` updates failing with "Provider produced inconsistent result after apply" when a read-only planning token cannot see `webhook_url` but the apply token can. The URL is now known after apply during updates.

## [1.41.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.40.0...v1.41.0)

### Features

* Add the `buildkite_cluster_cache_registry` resource.

## [1.35.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.34.2...v1.35.0)

### Features

* SUP-2308: Read pipeline provider_settings via GraphQL by @tomowatt in https://github.com/buildkite/terraform-provider-buildkite/pull/1156

### Fixed

* fix: retry transient backend errors and stabilize parallel acceptance tests by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1173
* SUP-7447: Fix buildkite_organization data source silently returning empty on unresolved org slug by @Megh03 in https://github.com/buildkite/terraform-provider-buildkite/pull/1175

### Dependencies

* chore(deps): update terraform buildkite to v1.34.2 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1165
* chore(deps): update golang docker tag to v1.26.4 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1160
* chore(deps): update terraform monorepo by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1150
* chore(deps): update goreleaser/goreleaser docker tag to v2.16.0 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1154
* fix(deps): update module github.com/vektah/gqlparser/v2 to v2.5.34 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1147
* chore(deps): update golang:1.26.4 docker digest to 792443b by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1166
* fix(deps): update module github.com/vektah/gqlparser/v2 to v2.5.35 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1170
* fix(deps): update go-minor-patch by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1174
* chore(deps): update hashicorp/terraform:1.15 docker digest to 40e61a8 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1172

### Internal

* Add missing changelog entries by @scadu in https://github.com/buildkite/terraform-provider-buildkite/pull/1164
* chore(deps): update renovate config by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/1167
* fix(renovate): fixes the renovate config by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/1169

## [1.34.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.34.1...v1.34.2)

### Fixed

* fix(config): misleading error when cluster name changed by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/1163

### Dependencies

* chore(deps): update terraform buildkite to v1.34.1 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1161

## [1.34.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.34.0...v1.34.1)

### Fixed

* fix: archive pipeline after REST updates in Create and Update by @inez in https://github.com/buildkite/terraform-provider-buildkite/pull/1162

## [1.34.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.33.0...v1.34.0)

### Features

* [SUP- 7066]: feat: add `use_step_key_as_commit_status` provider setting by @omarjatoi in https://github.com/buildkite/terraform-provider-buildkite/pull/1146
* Add GitHub webhook trigger settings to pipeline resource by @scadu in https://github.com/buildkite/terraform-provider-buildkite/pull/1157
* feat: adds write-only value option for buildkite secret resource by @zscholl in https://github.com/buildkite/terraform-provider-buildkite/pull/1135

### Fixed

* Fix bug with empty `env` map by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1153

### Internal

* SUP-7062: use errors.As with gqlerror.List for GraphQL error handling by @tomowatt in https://github.com/buildkite/terraform-provider-buildkite/pull/1144

### Dependencies

* chore(deps): update terraform buildkite to v1.33.0 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1141
* chore(deps): update golang:1.26.3 docker digest to 633d23b by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1140
* chore(deps): update hashicorp/terraform:1.15 docker digest to a12a7a9 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1142
* chore(deps): update golang:1.26.3 docker digest to 313faae by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1143
* chore(deps): bump github.com/buildkite/go-pipeline from 0.17.0 to 0.17.1 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1155
* chore(deps): update dependency go to v1.26.4 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1158

## [1.33.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.32.0...v1.33.0)

### Features

* Add reserved prefix validation to cluster secret key by @stephanieatte in https://github.com/buildkite/terraform-provider-buildkite/pull/1133
* Add support for build triggering on issue comments. by @omehegan in https://github.com/buildkite/terraform-provider-buildkite/pull/1139

### Fixed

* Fix unknown attributes with provider_settings by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1117

### Internal

* Reduce build targets from 15 to 6 by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/1111

## [1.32.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.31.4...v1.32.0)

### Features

* SUP-6661: add build_pull_request_merge_commits Repository Provider Setting by @tomowatt in https://github.com/buildkite/terraform-provider-buildkite/pull/1103
* feat: add archived attribute to pipeline resource by @peerkleio in https://github.com/buildkite/terraform-provider-buildkite/pull/1108

### Dependencies

* chore(deps): update goreleaser/goreleaser docker tag to v2.15.1 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1107
* chore(deps): update terraform buildkite to v1.31.4 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1105
* chore(deps): update hashicorp/terraform:1.14 docker digest to 42ecfb2 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1106
* chore(deps): update goreleaser/goreleaser docker tag to v2.15.2 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1109

## [1.31.4](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.31.3...v1.31.4)

### Fixed

- Fix 5xx backoff using LinearJitterBackoff with excessive wait times by @mipearson in https://github.com/buildkite/terraform-provider-buildkite/pull/1101
- Fix pipeline schedule resource references by @gilesgas in https://github.com/buildkite/terraform-provider-buildkite/pull/1104

### Dependencies

- chore(deps): bump google.golang.org/grpc from 1.79.2 to 1.79.3 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1099
- chore(deps): update terraform buildkite to v1.31.3 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1100
- chore(deps): update golang:1.26.1 docker digest to 595c784 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1102

## [1.31.3](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.31.2...v1.31.3)

### Fixed

- Fix RateLimit-Reset header parsed as Unix timestamp instead of seconds by @mipearson in https://github.com/buildkite/terraform-provider-buildkite/pull/1098
- Briefly retry creation of `pipeline_team`, when already exists by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1097

### Dependencies

- chore(deps): update terraform buildkite to v1.31.2 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1077
- chore(deps): update dependency go to v1.26.1 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1078
- chore(deps): update goreleaser/goreleaser docker tag to v2.14.2 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1080
- chore(deps): update golang docker tag to v1.26.1 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1079
- chore(deps): update goreleaser/goreleaser docker tag to v2.14.3 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1081
- chore(deps): update golang:1.26.1 docker digest to cdebbd5 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1084
- chore(deps): update golang:1.26.1 docker digest to c7e98cc by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1086
- chore(deps): update hashicorp/terraform:1.14 docker digest to 880e7ee by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1088
- chore(deps): update buildkite plugin ecr to v2.12.0 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1090
- Update all TF plugin modules together by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1092
- chore(deps): update golang:1.26.1 docker digest to 16e774b by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1095
- chore(deps): update golang:1.26.1 docker digest to c42e4d7 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1096

## [v1.31.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.31.1...v1.31.2)

### Fixes

- fix: recreate schedule when target pipeline changed by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/1076

## [v1.31.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.31.0...v1.31.1)

### Fixes

- resource_pipeline: fix visibility requiring admin rights on all updates by @scadu in https://github.com/buildkite/terraform-provider-buildkite/pull/1070

### Dependencies

- chore(deps): update terraform buildkite to v1.31.0 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1061
- fix(deps): update module github.com/hashicorp/terraform-plugin-go to v0.30.0 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1062
- chore(deps): update golang:1.26.0 docker digest to b39810f by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1063
- chore(deps): update golang:1.26.0 docker digest to b751797 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1064
- chore(deps): update goreleaser/goreleaser docker tag to v2.14.1 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1068
- chore(deps): update golang:1.26.0 docker digest to 9edf713 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1065
- chore(deps): update hashicorp/terraform:1.14 docker digest to 4776706 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1066

## [v1.31.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.30.0...v1.31.0)

### Features

- Support slugs for org rules source/target pipelines by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1059
- Support pipeline visibility attribute by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1026
- Migrate to pipeline secrets by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/1034

### Dependencies

- fix(deps): update github.com/shurcool/graphql digest to 7ee5256 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1030
- fix(deps): update module github.com/makenowjust/heredoc to v2 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1053
- fix(deps): update module github.com/makenowjust/heredoc to v2 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1054
- chore: Configure Renovate by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1028
- chore(deps): update golang:1.25.6 docker digest to 06d1251 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1029
- chore(deps): update buildkite plugin aws-ssm to v1.1.0 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1035
- chore(deps): update buildkite plugin test-collector to v1.11.0 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1040
- chore(deps): update terraform buildkite to v0.27.2 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1044
- chore(deps): update hashicorp/terraform docker tag to v1.14 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1043
- chore(deps): update dependency go to v1.26.0 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1041
- chore(deps): update buildkite plugin docker-compose to v5 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1050
- chore(deps): update buildkite plugins by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1049
- chore(deps): update terraform buildkite to v1 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1051
- golang v1.26.0 and windows/arm64 builds by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1056
- Upgrade to goreleaser v2 by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1057
- chore(deps): update goreleaser/goreleaser docker tag to v2.14.0 by @renovate[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1047

### Internal

- Renovate: group Buildkite plugin updates by @scadu in https://github.com/buildkite/terraform-provider-buildkite/pull/1048
- Auto retries for ossf scanning by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1058

## [v1.30.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.29.0...v1.30.0)

### Features

- Add buildkite_pipeline_webhook resource by @lox in https://github.com/buildkite/terraform-provider-buildkite/pull/1021

### Fixes

- Fix pipeline webhook acceptance tests for updated API error messages by @matthewborden in https://github.com/buildkite/terraform-provider-buildkite/pull/1024

### Dependencies

- chore(deps): bump golang from 1.25.5 to 1.25.6 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/1020
- chore(deps): bump github.com/hashicorp/terraform-plugin-sdk/v2 from 2.38.1 to 2.38.2 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/1022

## [v1.29.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.28.0...v1.29.0)

### Features

- SUP-4194: Add Cluster Secrets by @stephanieatte in https://github.com/buildkite/terraform-provider-buildkite/pull/1015

### Fixes

- chore: correct error message by @tomowatt in https://github.com/buildkite/terraform-provider-buildkite/pull/1016

### Dependencies

- chore(deps): bump golang from 1.25.3 to 1.25.5 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/1017

## [v1.28.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.27.1...v1.28.0)

### Features

- Support all available Teams permissions by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1014

### Fixes

- Validate branch filtering, conditional syntax by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/1013

### Dependencies

- chore(deps): bump github.com/hashicorp/terraform-plugin-framework from 1.16.1 to 1.17.0 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/1011
- chore(deps): bump github.com/hashicorp/terraform-plugin-testing from 1.13.3 to 1.14.0 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/1010

### Internal

- Remove builds targeting 386 arch by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/1007
- Fixes outdated docs by @JoeColeman95 in https://github.com/buildkite/terraform-provider-buildkite/pull/1009

## [v1.27.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.27.0...v1.27.1)

### Fixes

- fix: buildkite agent token description update by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/1006

## [v1.27.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.26.0...v1.27.0)

### Features

- Change all cluster maintainer-related IDs to UUIDs by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/993
- Add support for Portals by @scadu in https://github.com/buildkite/terraform-provider-buildkite/pull/992
- Handle Org banner modifications outside TF by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/994
- Adding retry_agent_affinity attribute to cluster resource by @JoeColeman95 in https://github.com/buildkite/terraform-provider-buildkite/pull/1003

### Fixes

- SUP-4969: Add RequiresReplace Modifiers as cannot modify Team/Pipeline by @tomowatt in https://github.com/buildkite/terraform-provider-buildkite/pull/998

### Dependencies

- chore(deps): bump golang from 1.25.0 to 1.25.1 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/990
- chore(deps): bump github.com/hashicorp/terraform-plugin-framework-validators from 0.18.0 to 0.19.0 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/
-ull/997
- chore(deps): bump github.com/hashicorp/terraform-plugin-framework-timeouts from 0.6.0 to 0.7.0 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/-999
- chore(deps): bump golang from 1.25.1 to 1.25.3 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1000
- chore(deps): bump github.com/hashicorp/terraform-plugin-log from 0.9.0 to 0.10.0 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1001
- chore(deps): bump golang.org/x/crypto from 0.42.0 to 0.45.0 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/1002


### Internal

- feat: add CONTRIBUTING.md by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/995
- drop backup golangci-lint file by @tylerauerbeck in https://github.com/buildkite/terraform-provider-buildkite/pull/991

## [v1.26.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.25.0...v1.26.0)

### Features
- Create cluster maintainer resource, data source attributes by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/987
- Add support for merge queue settings to terraform provider by @jonathanly in https://github.com/buildkite/terraform-provider-buildkite/pull/982

### Dependencies
- chore(deps): bump github.com/hashicorp/terraform-plugin-framework-timeouts from 0.5.0 to 0.6.0 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/984
- chore(deps): bump github.com/hashicorp/terraform-plugin-sdk/v2 from 2.37.0 to 2.38.1 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/983

## [v1.25.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.24.0...v1.25.0)

- Trim white space for provider config string values by @aryounce in https://github.com/buildkite/terraform-provider-buildkite/pull/974
- warn on plan for duplicate pipeline name by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/975
- Revert "warn on plan for duplicate pipeline name" by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/976
- chore(deps): bump github.com/hashicorp/terraform-plugin-testing from 1.13.2 to 1.13.3 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/977
- chore(deps): bump golang from 1.24.5 to 1.25.0 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/978
- chore(deps): bump github.com/buildkite/go-pipeline from 0.15.0 to 0.16.0 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/980
- [feat]: Add Pipeline Github Provider Setting to build pull requests when its base branch changes by @RKTMN in https://github.com/buildkite/terraform-provider-buildkite/pull/985

## [v1.24.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.23.0...v1.24.0)

- Improve default team handling for pipeline resource by @JoeColeman95 in https://github.com/buildkite/terraform-provider-buildkite/pull/969
- New data sources - buildkite_clusters, buildkite_teams by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/971
- Switch buildkite_cluster_queue read to use Node ID by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/972

## [v1.23.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.22.1...v1.23.0)

- Fix wrong `slug` value set during pipeline updates by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/956
- Update to use OIDC session tokens on AWS role assumption by @duckalini in https://github.com/buildkite/terraform-provider-buildkite/pull/957
- Allow for the InstanceShape of a Queue to not require re-creation by @CerealBoy in https://github.com/buildkite/terraform-provider-buildkite/pull/963
- chore(deps): bump github.com/buildkite/go-pipeline from 0.14.0 to 0.15.0 by @dependabot[bot] in https://github.com/buildkite/terraform-provider-buildkite/pull/964
- Add OSSF scan to TF provider by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/966
- Supporting the macOS version for Hosted macOS Cluster Queues by @CerealBoy in https://github.com/buildkite/terraform-provider-buildkite/pull/962
- SUP-4151: Remove deprecated Mac Instance shapes by @tomowatt in https://github.com/buildkite/terraform-provider-buildkite/pull/953

## [v1.22.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.22.0...v1.22.1)

- SUP-4151: Add description for instance_shape with deprecation notice  by @tomowatt in https://github.com/buildkite/terraform-provider-buildkite/pull/952

## [v1.22.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.21.0...v1.22.0)

- chore: Update CODEOWNERS by @tomowatt in https://github.com/buildkite/terraform-provider-buildkite/pull/942
- feat(docs): add GitLab to list of platforms supporting commit statuses by @scadu in https://github.com/buildkite/terraform-provider-buildkite/pull/944
- fix: update documentation for filter condition and trigger mode by @scadu in https://github.com/buildkite/terraform-provider-buildkite/pull/943
- chore(deps): bump github.com/buildkite/go-pipeline from 0.13.3 to 0.14.0 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/939
- chore(deps): bump github.com/hashicorp/go-retryablehttp from 0.7.7 to 0.7.8 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/938
- chore: remove deprecated dependabot reviewers and annotation fixes by @tomowatt in https://github.com/buildkite/terraform-provider-buildkite/pull/947
- feat(pipeline): add retry logic for delete with active jobs by @scadu in https://github.com/buildkite/terraform-provider-buildkite/pull/945
- Convert the generate and schema commands to use go tool by @CerealBoy in https://github.com/buildkite/terraform-provider-buildkite/pull/948
- Update the Graph with the latest definitions by @CerealBoy in https://github.com/buildkite/terraform-provider-buildkite/pull/949
- chore(deps): bump golang from 1.24.3 to 1.24.4 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/946
- Ensure new macOS shapes are actually usable by @CerealBoy in https://github.com/buildkite/terraform-provider-buildkite/pull/950

## [v1.21.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.20.0...v1.21.0)

- SUP-3991: Add ImportState to Test Suite Resource [[PR #934](https://github.com/buildkite/terraform-provider-buildkite/pull/934)] @tomowatt
- add buildkite_registry data resource [[PR #937](https://github.com/buildkite/terraform-provider-buildkite/pull/937)] @scadu

## [v1.20.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.19.0...v1.20.0)

- chore(deps): bump github.com/hashicorp/terraform-plugin-framework from 1.14.1 to 1.15.0 [[PR #924](https://github.com/buildkite/terraform-provider-buildkite/pull/924)] @dependabot
- chore(deps): bump golang from 1.24.2 to 1.24.3 [[PR #929](https://github.com/buildkite/terraform-provider-buildkite/pull/929)] @dependabot
- chore(deps): bump github.com/hashicorp/terraform-plugin-go from 0.26.0 to 0.28.0 [[PR #923](https://github.com/buildkite/terraform-provider-buildkite/pull/923)] @dependabot
- fix: destroy resources created during acceptance tests [[PR #930](https://github.com/buildkite/terraform-provider-buildkite/pull/930)] @scadu
- feat: add rate limit handling for GraphQL client [[PR #932](https://github.com/buildkite/terraform-provider-buildkite/pull/932)] @scadu
- SUP-2308: Use GraphQL for Pipeline webhookURL and badgeURL [[PR #931](https://github.com/buildkite/terraform-provider-buildkite/pull/931)] @tomowatt

## [v1.19.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.18.0...v1.19.0)

- chore(docs): update changelog by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/921
- Skip flaky cluster timeout test by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/922
- Validate pipeline color as hex color format by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/925
- Add cluster attributes to pipeline resource, data source by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/927

## [v1.18.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.17.2...v1.18.0)

- Bump github.com/buildkite/go-pipeline from 0.13.1 to 0.13.3 by @dependabot https://github.com/buildkite/terraform-provider-buildkite/pull/912
- Bump github.com/lestrrat-go/jwx/v2 from 2.1.4 to 2.1.5 by @dependabot https://github.com/buildkite/terraform-provider-buildkite/pull/911
- chore(deps): bump docker/library/golang from 1ecc479 to 30baaea by @dependabot https://github.com/buildkite/terraform-provider-buildkite/pull/915
- feat: support setting emoji on test suite by @mcncl https://github.com/buildkite/terraform-provider-buildkite/pull/917
- chore(deps): bump github.com/Khan/genqlient from 0.7.0 to 0.8.1 by @dependabot https://github.com/buildkite/terraform-provider-buildkite/pull/919
- chore(deps): bump github.com/lestrrat-go/jwx/v2 from 2.1.5 to 2.1.6 by @dependabot https://github.com/buildkite/terraform-provider-buildkite/pull/916
- chore: add make docs to pre-commit hooks by @scadu https://github.com/buildkite/terraform-provider-buildkite/pull/920
- add ignore_default_branch_pull_requests to provider settings by @patrobinson https://github.com/buildkite/terraform-provider-buildkite/pull/918

## [v1.17.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.17.1...v1.17.2)

- Bump github.com/lestrrat-go/jwx/v2 from 2.1.1 to 2.1.4 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/896
- Bump github.com/buildkite/interpolate from 0.1.3 to 0.1.5 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/884
- Bump docker/library/golang from 1.24.0 to 1.24.1 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/897
- Update cluster queue results, fix registry arguments by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/902
- Bump github.com/hashicorp/terraform-plugin-framework from 1.14.0 to 1.14.1 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/904
- Bump github.com/hashicorp/terraform-plugin-testing from 1.5.1 to 1.12.0 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/905
- chore: enable parallelism by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/906
- Bump golang.org/x/net from 0.37.0 to 0.38.0 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/907
- Set Hosted Agent OS shapes to `null` for `cluster_queue`, use `omitempty` to align with GQL processing by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/908
- Extra logic around missing private state by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/909

## [v1.17.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.17.0...v1.17.1)

- chore: use disable: true for changelog by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/899
- 🧹 General housekeeping by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/900
- feat: add rate limit handling for REST API calls by @scadu in https://github.com/buildkite/terraform-provider-buildkite/pull/901

## [v1.17.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.16.3...v1.17.0)

- Bump github.com/hashicorp/terraform-plugin-sdk/v2 from 2.36.0 to 2.36.1 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/892
- Bump github.com/google/go-cmp from 0.6.0 to 0.7.0 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/893
- update buildkite_pipeline docs by @Damilola-obasa in https://github.com/buildkite/terraform-provider-buildkite/pull/895
- Add a registry resource by @mcncl in https://github.com/buildkite/terraform-provider-buildkite/pull/894
- Fix cluster queue attribute processing for hosted agents by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/898

## [v1.16.3](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.16.2...v1.16.3)

- SUP-3312: Ensure hosted agent configuration is imported by @petetomasik in https://github.com/buildkite/terraform-provider-buildkite/pull/882
- Bump github.com/hashicorp/terraform-plugin-framework-validators from 0.12.0 to 0.17.0 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/883
- Rule replacement upon changing its type by @james2791 in https://github.com/buildkite/terraform-provider-buildkite/pull/885
- Simplified organization rule datasource reads via UUID by @james2791 in https://github.com/buildkite/terraform-provider-buildkite/pull/886
- Bump github.com/hashicorp/terraform-plugin-framework-timeouts from 0.4.1 to 0.5.0 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/888
- Bump docker/library/golang from 1.23.5 to 1.24.0 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/887
- Bump golang.org/x/net from 0.34.0 to 0.36.0 by @dependabot in https://github.com/buildkite/terraform-provider-buildkite/pull/890
- SUP-3550: Refactor Hosted Instance Types for Maintenance by @tomowatt in https://github.com/buildkite/terraform-provider-buildkite/pull/891

## [v1.16.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.16.1...v1.16.2)

- Fix: Hosted Linux cluster queue resource example / docs alignment [[PR #875](https://github.com/buildkite/terraform-provider-buildkite/pull/875)] @james2791
- SUP-3359: clean go modules [[PR #877](https://github.com/buildkite/terraform-provider-buildkite/pull/877)] @tomowatt
- Bump docker/library/golang from 1.23.4 to 1.23.5 [[PR #867](https://github.com/buildkite/terraform-provider-buildkite/pull/867)] @dependabot
- Bump hashicorp package versions together [[PR #879](https://github.com/buildkite/terraform-provider-buildkite/pull/879)] @petetomasik
- SUP-3383: API response pagination for cluster queues [[PR #880](https://github.com/buildkite/terraform-provider-buildkite/pull/880)] @petetomasik

## [v1.16.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.16.0...v1.16.1)

- SUP-3318 - Fix cluster default queue state [[PR #873](https://github.com/buildkite/terraform-provider-buildkite/pull/873)] @petetomasik
- SUP-3317 - Fix hosted agent attributes state mismatch [[PR #872](https://github.com/buildkite/terraform-provider-buildkite/pull/872)] @petetomasik

## [v1.16.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.15.6...v1.16.0)

- Organization rule resource update functionality [[PR #855](https://github.com/buildkite/terraform-provider-buildkite/pull/855)] @james2791

## [v1.15.6](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.15.5...v1.15.6)

- SUP-3241 - Revert explicit default `provider_settings`, keep fixes to `slug` logic [[PR #856](https://github.com/buildkite/terraform-provider-buildkite/pull/856)] @petetomasik

## [v1.15.5](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.15.4...v1.15.5)

- Implement default `provider_settings`, adjust `slug` attribute logic  [[PR #607](https://github.com/buildkite/terraform-provider-buildkite/pull/607)] @petetomasik
- Bump docker/library/golang from 1.23.3 to 1.23.4 [[PR #604](https://github.com/buildkite/terraform-provider-buildkite/pull/604)] @dependabot

## [v1.15.4](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.15.3...v1.15.4)

- Ensure global `env` are signed with steps [[PR #605](https://github.com/buildkite/terraform-provider-buildkite/pull/605)] @petetomasik

## [v1.15.3](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.15.2...v1.15.3)

- Fix hosted agents Mac XL instance casing [[PR #602](https://github.com/buildkite/terraform-provider-buildkite/pull/602)] @isaacparker-at
- SUP-2777 - Allow configurable pipeline slugs [[PR #603](https://github.com/buildkite/terraform-provider-buildkite/pull/603)] @petetomasik

## [v1.15.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.15.1...v1.15.2)

- Update golang.org/x/net [[PR #599](https://github.com/buildkite/terraform-provider-buildkite/pull/599)] @yob
- Fix state management on updating the hosted_agents configuration of a cluster queue [[PR #600](https://github.com/buildkite/terraform-provider-buildkite/pull/600)] @CerealBoy

## [v1.15.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.15.0...v1.15.1)

- SUP-2591: add PlanModifiers when Hosted Agent attributes [[PR #598](https://github.com/buildkite/terraform-provider-buildkite/pull/598)] @tomowatt
- Adding more examples for working with cluster queues [[PR #597](https://github.com/buildkite/terraform-provider-buildkite/pull/597)] @CerealBoy

## [v1.15.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.14.0...v1.15.0)

- Bump golang.org/x/crypto from 0.25.0 to 0.31.0 [[PR #594](https://github.com/buildkite/terraform-provider-buildkite/pull/594)] @dependabot
- SUP-2813: correct logic for pausing/resuming Dispatch on Queues and remove error with Default Cluster Queues [[PR #593](https://github.com/buildkite/terraform-provider-buildkite/pull/593)] @tomowatt
- Adding cluster queue support for hosted agents [[PR #596](https://github.com/buildkite/terraform-provider-buildkite/pull/596)] @CerealBoy

## [v1.14.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.13.1...v1.14.0)

- Bump docker/library/golang from 1.23.2 to 1.23.3 [[PR #587](https://github.com/buildkite/terraform-provider-buildkite/pull/587)] @dependabot
- SUP-2388 - Update docs with templates, import blocks [[PR #588](https://github.com/buildkite/terraform-provider-buildkite/pull/588)] @petetomasik
- chore: update CODEOWNERS to GitHub Team [[PR #589](https://github.com/buildkite/terraform-provider-buildkite/pull/589)] @tomowatt
- SUP-2214 - Create data sources for `organization_members` and `organization_member` [[PR #590](https://github.com/buildkite/terraform-provider-buildkite/pull/590)] @petetomasik

## [v1.13.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.13.0...v1.13.1)

- SUP-1816 - Signed pipeline steps documentation updates [[PR #579](https://github.com/buildkite/terraform-provider-buildkite/pull/579)] @petetomasik
- Document that the PS512 and ES512 algorithms are nondeterministic [[PR #583](https://github.com/buildkite/terraform-provider-buildkite/pull/583)] @petetomasik
- SUP-2774: Stop panicking on organization rule updates [[PR #584](https://github.com/buildkite/terraform-provider-buildkite/pull/584)] @james2791

## [v1.13.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.12.0...v1.13.0)

- Support cluster queue dispatch pausing [[PR #573](https://github.com/buildkite/terraform-provider-buildkite/pull/573)] @mcncl
- Update go-pipeline to v0.13.2 [[PR #577](https://github.com/buildkite/terraform-provider-buildkite/pull/577)] @steveh

## [v1.12.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.11.0...v1.12.0)

- SUP-2506: Organization rule resource and data source implementation [[PR #562](https://github.com/buildkite/terraform-provider-buildkite/pull/562)] @james2791

## [v1.11.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.10.2...v1.11.0)

- SUP-2536: Asserting pipeline template datasource attributes on its tests [[PR #559](https://github.com/buildkite/terraform-provider-buildkite/pull/559)] @james2791
- Increase cluster queues returned in API response [[PR #568](https://github.com/buildkite/terraform-provider-buildkite/pull/568)] @petetomasik
- Remove cluster queues from state if not included in API response [[PR #569](https://github.com/buildkite/terraform-provider-buildkite/pull/569)] @petetomasik

## [v1.10.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.10.1...v1.10.2)

- Adding a feature request template for better issue management/submission [[PR #549](https://github.com/buildkite/terraform-provider-buildkite/pull/549)] @mcncl
- SUP-2495: Update Resources to be replaced if Cluster ID changes [[PR #554](https://github.com/buildkite/terraform-provider-buildkite/pull/554)] @tomowatt
- Bump github.com/Khan/genqlient from 0.6.0 to 0.7.0 [[PR #544](https://github.com/buildkite/terraform-provider-buildkite/pull/544)] @dependabot
- Bump docker/library/golang from 1.22.4 to 1.22.5 [[PR #555](https://github.com/buildkite/terraform-provider-buildkite/pull/555)] @dependabot

## [v1.10.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.10.0...v1.10.1)

- Fix nil reference error when err may be nil [[PR #546](https://github.com/buildkite/terraform-provider-buildkite/pull/546)] @mcncl
- SUP-2356: update interpolate version [[PR #547](https://github.com/buildkite/terraform-provider-buildkite/pull/547)] @tomowatt

## [v1.10.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.9.0...v1.10.0)

- Improve handling of steps and changing outside TF [[PR #539](https://github.com/buildkite/terraform-provider-buildkite/pull/539)] @jradtilbrook

## [v1.9.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.8.0...v1.9.0)

- Don't allow interpolations in signed steps input [[PR #534](https://github.com/buildkite/terraform-provider-buildkite/pull/534)] @moskyb
- Bump docker/library/golang from 1.22.3 to 1.22.4 [[PR #538](https://github.com/buildkite/terraform-provider-buildkite/pull/538)] @dependabot
- Bump github.com/vektah/gqlparser/v2 from 2.5.8 to 2.5.15 [[PR #537](https://github.com/buildkite/terraform-provider-buildkite/pull/537)] @dependabot

## [v1.8.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.7.0...v1.8.0)

- Windows ARM64 is deprecated in GoReleaser [[PR #523](https://github.com/buildkite/terraform-provider-buildkite/pull/523)] @mcncl
- Bump docker/library/golang from 1.22.1 to 1.22.2 [[PR #524](https://github.com/buildkite/terraform-provider-buildkite/pull/524)] @dependabot
- chore: Add tomowatt to CODEOWNERS [[PR #525](https://github.com/buildkite/terraform-provider-buildkite/pull/525)] @tomowatt
- Switch some steps over to a hosted queue [[PR #526](https://github.com/buildkite/terraform-provider-buildkite/pull/526)] @yob
- SUP-1996: Fix infinite drift with Team Description [[PR #531](https://github.com/buildkite/terraform-provider-buildkite/pull/531)] @tomowatt
- Refactor to remove hard coded goreleaser architecture [[PR #532](https://github.com/buildkite/terraform-provider-buildkite/pull/532)] @wolfeidau

## [v1.7.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.6.0...v1.7.0)
- Expose the `key` for default_cluster_queue [[PR
  #521](https://github.com/buildkite/terraform-provider-buildkite/pull/521) @mcncl

## [v1.6.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.5.2...v1.6.0)
- Update tests resolving an error when `provider_settings` attribute is omitted or set to null [[PR #510](https://github.com/buildkite/terraform-provider-buildkite/pull/510)] @lizrabuya
- Bump docker/library/golang from 1.22.0 to 1.22.1 [[PR #511](https://github.com/buildkite/terraform-provider-buildkite/pull/511)] @lizrabuya
- SUP-2021 Add Test Suite Datasource [[PR #512](https://github.com/buildkite/terraform-provider-buildkite/pull/512)] @jradtilbrook

## [v1.5.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.5.1...v1.5.2)

- Update docs with default values for `provider_settings` attributes [[PR #494](https://github.com/buildkite/terraform-provider-buildkite/pull/494)] @lizrabuya
- Bump github.com/lestrrat-go/jwx/v2 from 2.0.19 to 2.0.21 [[PR #495](https://github.com/buildkite/terraform-provider-buildkite/pull/495)] @dependabot
- Bump google.golang.org/protobuf from 1.31.0 to 1.33.0 [[PR #498](https://github.com/buildkite/terraform-provider-buildkite/pull/498)] @dependabot

## [v1.5.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.5.0...v1.5.1)
- Update go-pipeline version to fix `wait:` step parsing [[PR #492](http://github.com/buildkite/terraform-provider-buildkite/pull/492)] @mcncl

## [v1.5.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.4.1...v1.5.0)
- SUP-1851 Get pipeline webhook from REST API [[PR #485](https://github.com/buildkite/terraform-provider-buildkite/pull/485)] @jradtilbrook
- SUP-1877: Team datasource docs/example tweaks [[PR #487](https://github.com/buildkite/terraform-provider-buildkite/pull/487)] @james2791

## [v1.4.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.4.0...v1.4.1)

- Update state upgrade functionality to match v0.27.1 [[PR #483](https://github.com/buildkite/terraform-provider-buildkite/pull/483)] @jradtilbrook

## [v1.4.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.3.0...v1.4.0)

- SUP-1696: Add golangci-lint[[PR #468](https://github.com/buildkite/terraform-provider-buildkite/pull/468)]@lizrabuya
- Expose pipeline UUID [[PR #469](https://github.com/buildkite/terraform-provider-buildkite/pull/469)] @drcapulet
- SUP-1690: Fixed error dereferencing for pipeline datasources (nonexistent pipelines) [[PR #472](https://github.com/buildkite/terraform-provider-buildkite/pull/472)] @james2791
- SUP-1665: v1.0.0 upgrade note on Administrator bound API access tokens & buildkite_pipeline_team resources [[PR #473](https://github.com/buildkite/terraform-provider-buildkite/pull/473)] @james2791
- SUP-1711: Pipeline template attribute (pipeline resources) and data source addition [[PR #474](https://github.com/buildkite/terraform-provider-buildkite/pull/474)] @james2791
- SUP-1609 Add default team attribute to pipeline resource [[PR #479](https://github.com/buildkite/terraform-provider-buildkite/pull/479)] @jradtilbrook

## [v1.3.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.2.0...v1.3.0)

- SUP-1657: Removal of non-admin tests [[PR #457](https://github.com/buildkite/terraform-provider-buildkite/pull/457)] @james2791
- SUP-1628: Adjustment of Organization resource Allowed API IP address state persistence [[PR #458](https://github.com/buildkite/terraform-provider-buildkite/pull/458)] @james2791
- SUP-1672: Switched enabled attribute of PipelineScheduleUpdateInputs to a pointer [[PR #459](https://github.com/buildkite/terraform-provider-buildkite/pull/459)] @james2791

## [v1.2.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.1.1...v1.2.0)

- SUP-1539: Limit the setting of Webhook url on Create only [[PR #450](https://github.com/buildkite/terraform-provider-buildkite/pull/450)]
- SUP-1607: Allowed IP Addresses attribute addition for Cluster Agent Token resources [[PR #447](https://github.com/buildkite/terraform-provider-buildkite/pull/447)] @james2791
- SUP-1608 Pipeline schedule env escaping [[PR #449](https://github.com/buildkite/terraform-provider-buildkite/pull/449)] @jradtilbrook
- SUP-1612 Check default queue exists [[PR #451](https://github.com/buildkite/terraform-provider-buildkite/pull/451)] @jradtilbrook
- SUP-1556 Prevent calls to Buildkite API [[PR #452](https://github.com/buildkite/terraform-provider-buildkite/pull/452)] @jradtilbrook

## [v1.1.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.1.0...v1.1.1)

- Fix a typo in the signed pipelines data source [[PR #438](https://github.com/buildkite/terraform-provider-buildkite/pull/438)]

## [v1.1.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.0.6...v1.1.0)

- Bump google.golang.org/grpc from 1.58.2 to 1.58.3 [[PR #435](https://github.com/buildkite/terraform-provider-buildkite/pull/435)]
- Add data source to sign pipelines [[PR #420](https://github.com/buildkite/terraform-provider-buildkite/pull/420)]
- SUP-1445: Organization Banner resource implementation [[PR #433](https://github.com/buildkite/terraform-provider-buildkite/pull/433)] @james2791
- SUP-1540: Diagnostic error addition standardisation [[PR #431](https://github.com/buildkite/terraform-provider-buildkite/pull/431)] @james2791
- SUP-1544: GraphQL Fragment naming and type export consolidation [[PR #432](https://github.com/buildkite/terraform-provider-buildkite/pull/432)] @james2791
- SUP-1312: Pipeline Template resource implementation [[PR #429](https://github.com/buildkite/terraform-provider-buildkite/pull/429)] @james2791
- SUP-1534: Color/Emoji attributes for Pipeline resources [[PR #427](https://github.com/buildkite/terraform-provider-buildkite/pull/427)] @james2791

## [v1.0.6](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.0.5...v1.0.6)

- SUP-1514 Change boolean flag to pointer [[PR #426](https://github.com/buildkite/terraform-provider-buildkite/pull/426)] @jradtilbrook

## [v1.0.5](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.0.4...v1.0.5)

- Bump github.com/google/go-cmp from 0.5.9 to 0.6.0 [[PR #419](https://github.com/buildkite/terraform-provider-buildkite/pull/419)]
- Bump google.golang.org/grpc from 1.56.1 to 1.56.3 [[PR #423](https://github.com/buildkite/terraform-provider-buildkite/pull/423)]

## [v1.0.4](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.0.3...v1.0.4)

- SUP-1492 Fix cluster queue description pointer [[PR #418](https://github.com/buildkite/terraform-provider-buildkite/pull/418)] @jradtilbrook

## [v1.0.3](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.0.2...v1.0.3)

- Remove validation on provider_settings [[PR #414](https://github.com/buildkite/terraform-provider-buildkite/pull/414)] @jradtilbrook

## [v1.0.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.0.1...v1.0.2)

- SUP-1460 Fix provider_settings validation [[PR #412](https://github.com/buildkite/terraform-provider-buildkite/pull/412)] @jradtilbrook

## [v1.0.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v1.0.0...v1.0.1)

- Dont set provider_settings if not defined [[PR #411](https://github.com/buildkite/terraform-provider-buildkite/pull/411)] @jradtilbrook

## [v1.0.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.27.0...v1.0.0) 🎉

We are thrilled to release v1.0 of the Buildkite Terraform provider. This is the culmination of years of development and
refactors to improve developer experience.

### Upgrading to v1.0
Please refer to the [Upgrade Guide](https://registry.terraform.io/providers/buildkite/buildkite/latest/docs/guides/upgrade-v1)

### Changes
- SUP-1394 Add validation to provider_settings [[PR #387](https://github.com/buildkite/terraform-provider-buildkite/pull/387)] @jradtilbrook
- SUP-1382: Remove the deprecated team block from pipelines [[PR #391](https://github.com/buildkite/terraform-provider-buildkite/pull/391)] @lizrabuya
- retryContextError util resource switch [[PR #394](https://github.com/buildkite/terraform-provider-buildkite/pull/394)] @james2791
- Added `build_pull_request_ready_for_review` to pipeline resource docs/examples/tests [[PR #396](https://github.com/buildkite/terraform-provider-buildkite/pull/396)] @james2791
- SUP-1370 Update to protocol v6 [[PR #400](https://github.com/buildkite/terraform-provider-buildkite/pull/400)] @jradtilbrook
- SUP-1293 Generate docs from code [[PR #397](https://github.com/buildkite/terraform-provider-buildkite/pull/397)] @jradtilbrook
- SUP-1390: Provider Settings conversion to a nested attribute [[PR #403](https://github.com/buildkite/terraform-provider-buildkite/pull/403)] @james2791
- SUP-1431 Upgrade path for pipeline teams [[PR #401](https://github.com/buildkite/terraform-provider-buildkite/pull/401)] @jradtilbrook
- SUP-1395 Change timeouts to nested attribute [[PR #402](https://github.com/buildkite/terraform-provider-buildkite/pull/402)] @jradtilbrook
- SUP-1444 Add cluster_default_queue resource [[PR #404](https://github.com/buildkite/terraform-provider-buildkite/pull/404)] @jradtilbrook
- SUP-1446 Add enforce_2fa to organization resource [[PR #406](https://github.com/buildkite/terraform-provider-buildkite/pull/406)] @jradtilbrook

## [v0.27.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.27.0...v0.27.1)

- SUP-1853 backport default_team_id to 0.27 [[PR #481](https://github.com/buildkite/terraform-provider-buildkite/pull/481)] @jradtilbrook

## [v0.27.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.26.0...v0.27.0)

- SUP-805: SUP-805: Team resource retries [[PR #360](https://github.com/buildkite/terraform-provider-buildkite/pull/360)] @james2791
- SUP-1392: Random test suite names in tests/t.Run() conversion [[PR #376](https://github.com/buildkite/terraform-provider-buildkite/pull/376)] @james2791
- SUP-1374 Add timeout to provider and cluster datasource [[PR #363](https://github.com/buildkite/terraform-provider-buildkite/pull/363)] @jradtilbrook
- SUP-804: Retry pipeline_schedule api requests[[PR #380](https://github.com/buildkite/terraform-provider-buildkite/pull/380)] @lizrabuya
- SUP-1374 Remove timeout context [[PR #378](https://github.com/buildkite/terraform-provider-buildkite/pull/378)] @jradtilbrook
- SUP-1400: Test suite and test suite team (team suite) resource retries [[PR #383](https://github.com/buildkite/terraform-provider-buildkite/pull/383)] @james2791
- SUP-1322: Team member resource retries [[PR #381](https://github.com/buildkite/terraform-provider-buildkite/pull/381)] @james2791
- SUP-1402: Agent token resource retries [[PR #382](https://github.com/buildkite/terraform-provider-buildkite/pull/382)] @james2791
- SUP-1399: Add retry to pipeline team resource [[PR #384](https://github.com/buildkite/terraform-provider-buildkite/pull/384)] @lizrabuya
- SUP-1401: Cluster Queue and Cluster Agent Token resource retries [[PR #388](https://github.com/buildkite/terraform-provider-buildkite/pull/388)] @james2791
- SUP-1361: Add timeouts to pipeline resource api [[PR #385](https://github.com/buildkite/terraform-provider-buildkite/pull/385)] @lizrabuya
- SUP-1393 Detect repository provider type [[PR #386](https://github.com/buildkite/terraform-provider-buildkite/pull/386)] @jradtilbrook
- SUP-1405: Fix dangling team resources created in tests [[PR #389](https://github.com/buildkite/terraform-provider-buildkite/pull/389)] @lizrabuya

### Changes

This release introduces a default timeout for all CRUD operations on resources of 30 seconds. You can override this using the `timeout` attribute of the provider configuration block.

## [v0.26.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.25.0...v0.26.0)

- SUP-1375 Use context everywhere [[PR #362](https://github.com/buildkite/terraform-provider-buildkite/pull/362)] @jradtilbrook
- SUP-1319: Removal of archive_on_delete from pipeline resource [[PR #369](https://github.com/buildkite/terraform-provider-buildkite/pull/369)] @james2791
- SUP-1383 Fix teams block bug in v0.25.0 [[PR #370](https://github.com/buildkite/terraform-provider-buildkite/pull/370)] @jradtilbrook
- SUP-1320 Remove deletion_protection from pipeline resource [[PR #373](https://github.com/buildkite/terraform-provider-buildkite/pull/373)] @lizrabuya
- SUP-1337 Remove org settings resource [[PR #368](https://github.com/buildkite/terraform-provider-buildkite/pull/368)] @lizrabuya
- SUP-1380 Use ID for Cluster importing [[PR #372](https://github.com/buildkite/terraform-provider-buildkite/pull/372)] @mcncl
- SUP-1388 Implement planmodifier.String for slugs [[PR #374](https://github.com/buildkite/terraform-provider-buildkite/pull/374)] @jradtilbrook

### Changes

The `archive_on_delete` attribute has been removed from the `buildkite_pipeline` resource in this release. Please use the provider configuration `archive_pipeline_on_delete` instead.

The `deletion_protection` attribute has also been removed from the `buildkite_pipeline` resource in this release. This feature offers similar
functionality to [lifecycles](https://developer.hashicorp.com/terraform/language/meta-arguments/lifecycle) which are supported by Terraform.

## [v0.25.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.24.0...v0.25.0)

- Move archive pipeline config to provider [[PR #354](https://github.com/buildkite/terraform-provider-buildkite/pull/354)] @jradtilbrook
- SUP-1076 Convert testing to framework [[PR #361](https://github.com/buildkite/terraform-provider-buildkite/pull/361)] @jradtilbrook
    - SUP-1076 Move Cluster tests to use t.Run [[PR #365](https://github.com/buildkite/terraform-provider-buildkite/pull/365)] @mcncl
- SUP-1368 Fix pipeline resource update [[PR #359](https://github.com/buildkite/terraform-provider-buildkite/pull/359)] @lizrabuya
- SUP-1307: Implement Pipeline Team Resource[[PR #351](https://github.com/buildkite/terraform-provider-buildkite/pull/351)] @lizrabuya

This release implements the `buildkite_pipeline_team` resource to create and manage team configuration in a pipeline. Tests have also been refactored to use Framework from SDKv2.

## [v0.24.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.23.0...v0.24.0)

- SUP-1068 Migrate pipeline resource to framework [[PR #345](https://github.com/buildkite/terraform-provider-buildkite/pull/345)] @jradtilbrook
- Bump github.com/hashicorp/terraform-plugin-framework from 1.3.3 to 1.3.4 [[PR #349](https://github.com/buildkite/terraform-provider-buildkite/pull/349)]
- Bump github.com/hashicorp/terraform-plugin-framework-validators [[PR #350](https://github.com/buildkite/terraform-provider-buildkite/pull/350)]
- refactor 🧹: Refactor templates to use Conventional Commits[[PR #348](https://github.com/buildkite/terraform-provider-buildkite/pull/348)] @mcncl

This release migrates `buildkite_pipeline` to the terraform plugin framework. Every effort was made to maintain
backwards compatibility with the provider. Due to these changes, there are some transparent changes to the state file.
This should not cause any errors for end-users, however if you find a problem, please raise an issue.

## [v0.23.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.22.0...v0.23.0)

### Added

- SUP-1305: Test Suite Team Resource addition [[PR #346](https://github.com/buildkite/terraform-provider-buildkite/pull/346)] @james2791
- SUP-1301: Deletion protection deprecation warning [[PR #342](https://github.com/buildkite/terraform-provider-buildkite/pull/342)] @mcncl

### Fixed

- Fixed a bug in `buildkite_test_suite` resources where `team_owner_id` could be set to the `access_level` instead @james2791 @jradtilbrook

### Forthcoming Changes
`deletion_protection` is being deprecated and will be removed in a future release (`v1`). This feature offers similar
functionality to [lifecycles](https://developer.hashicorp.com/terraform/language/meta-arguments/lifecycle) which are supported by Terraform.

## [v0.22.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.21.2...v0.22.0)

### Added

- SUP-1281: Pipeline resource ReadPipeline conversion to Genqlient[[PR #319](https://github.com/buildkite/terraform-provider-buildkite/pull/319)] @james2791
- Convert CreatePipeline to genqlient [[PR #334](https://github.com/buildkite/terraform-provider-buildkite/pull/334)] @jradtilbrook
- SUP-196: Pipeline Schedule GraphQL transition [[PR #339](https://github.com/buildkite/terraform-provider-buildkite/pull/339)] @james2791
- Add buildkite_test_suite resource [[PR #327](https://github.com/buildkite/terraform-provider-buildkite/pull/327)] @jradtilbrook

### Forthcoming Changes
`deletion_protection` is being deprecated and will be removed in a future release (`v1`). This feature offers similar
functionality to [lifecycles](https://developer.hashicorp.com/terraform/language/meta-arguments/lifecycle) which are supported by Terraform.

## [v0.21.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.21.1...v0.21.2)

### Fixed

- Make descriptions not required on Team [[PR #331](https://github.com/buildkite/terraform-provider-buildkite/pull/331)] @mcncl
- Set pipeline_schedule enabled=true [[PR #332](https://github.com/buildkite/terraform-provider-buildkite/pull/332)] @jradtilbrook

## [v0.21.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.21.0...v0.21.1)

### Fixed

-   Fix: goreleaser and Terraform manifest [[PR #330](https://github.com/buildkite/terraform-provider-buildkite/pull/330)] @james2791

## [v0.21.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.20.0...v0.21.0)

### Added

-   SUP-1052: Migrate Pipeline Schedule resource to Genqlient/Framework [[PR #320](https://github.com/buildkite/terraform-provider-buildkite/pull/320)] @lizrabuya
-   Migrate organization datasource to plugin framework [[PR #304](https://github.com/buildkite/terraform-provider-buildkite/pull/304)] @jradtilbrook
-   SUP-1051: Team Member resource Framework/Genqlient conversion [[PR #313](https://github.com/buildkite/terraform-provider-buildkite/pull/313)] @james2791
-   SUP-1067: Organization resource conversion to Framework[[PR #311](https://github.com/buildkite/terraform-provider-buildkite/pull/311)] @james2791
-   SUP-1063 Convert meta datasource to framework [[PR #314](https://github.com/buildkite/terraform-provider-buildkite/pull/314)] @jradtilbrook
-   SUP-1065: Pipeline Datasource conversion to Framework [[PR #315](https://github.com/buildkite/terraform-provider-buildkite/pull/315)] @james2791
-   Convert DeletePipeline to genqlient [[PR #317](https://github.com/buildkite/terraform-provider-buildkite/pull/317)] @jradtilbrook
-   SUP-1049 Migrate Team to framework & Genqlient [[PR #318](https://github.com/buildkite/terraform-provider-buildkite/pull/317)] @mcncl

### Forthcoming changes

This release deprecates the `buildkite_organization_settings` [resource](./docs/resources/organization_settings.md). In a future minor release, we will remove this resource in favour of the newer `buildkite_organization` [resource](./docs/resources/organization.md) that aligns with the [datasource](./docs/data-sources/organization.md) of the same name.

PR [#318](https://github.com/buildkite/terraform-provider-buildkite/pull/318) introduces a change to make it easier to use data-sources with Teams; both `slug` and `id` are now accepted as arguments. Only one of either `slug` or `id` should be set in order to use the `data.buildkite_team` data-source.


## [v0.20.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.19.2...v0.20.0)

### Added

-   Support option to archive on delete [[PR #296](https://github.com/buildkite/terraform-provider-buildkite/pull/296)] @mcncl
-   SUP-1085: Cluster Queue resource implementation [[PR #297](https://github.com/buildkite/terraform-provider-buildkite/pull/297)] @james2791
-   SUP-1084 Add Cluster resource [[PR #301](https://github.com/buildkite/terraform-provider-buildkite/pull/301)] @mcncl
-   Add cluster datasource [[PR #303](https://github.com/buildkite/terraform-provider-buildkite/pull/303)] @jradtilbrook
-   SUP-1086 Add cluster agent token resource [[PR #309](https://github.com/buildkite/terraform-provider-buildkite/pull/309)] @lizrabuya

### Fixed

-   SUP-270 Fix branch_configuration updating to empty string [[PR #298](https://github.com/buildkite/terraform-provider-buildkite/pull/298)] @jradtilbrook

## [v0.19.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.19.1...v0.19.2)

### Added

-   Consistent naming for environment variables [[PR #290](https://github.com/buildkite/terraform-provider-buildkite/pull/290)] @mcncl

### Fixed

-   Support TF version < 0.15.4 [[PR #294](https://github.com/buildkite/terraform-provider-buildkite/pull/294)] @mcncl

## [v0.19.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.19.0...v0.19.1)

### Added

-   SUP-202 Add graphql example queries for finding import IDs [[PR #280](https://github.com/buildkite/terraform-provider-buildkite/pull/280)] @james2791 @jradtilbrook
-   SUP-1072 Create new provider using framework plugin [[PR #286](https://github.com/buildkite/terraform-provider-buildkite/pull/286)] @jradtilbrook
-   SUP-1066 Migrate agent token to framework [[PR #289](https://github.com/buildkite/terraform-provider-buildkite/pull/289)] @jradtilbrook
-   Omit empty buildRetentionEnabled input [[PR #291](https://github.com/buildkite/terraform-provider-buildkite/pull/291)] @jradtilbrook

## [v0.19.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.18.0...v0.19.0)

### Breaking changes

This release removes the ability to import Agent tokens.
As per https://buildkite.com/changelog/207-agent-token-being-deprecated-from-graphql-apis, it will soon not be possible
to read the agent token value after creation, making importing Agent tokens impossible.

**Note**: If you are using an earlier version than `v0.19.0` after the change above occurs, you will likely see an
unexpected diff in your `terraform plan`s. Upon state refresh, the token values will be emptied out which could trigger
other dependent resources to change. It is highly recommended to upgrade to `v0.19.0` prior to avoid this happening.

### Fixed

-   Pipelines resource Computed/Default nil values reversion [[PR #277](https://github.com/buildkite/terraform-provider-buildkite/pull/277)] @james2791
-   Allow pipeline to be removed from a cluster [[PR #279](https://github.com/buildkite/terraform-provider-buildkite/pull/279)] @jradtilbrook
-   Change default provider settings to match new pipeline [[PR #282](https://github.com/buildkite/terraform-provider-buildkite/pull/282)] @jradtilbrook

### Added

-   Agent Token resource genqlient migration & adjustment [[PR #281](https://github.com/buildkite/terraform-provider-buildkite/pull/281)] @james2791

## [v0.18.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.17.1...v0.18.0)

### Added

-   DOCS fmt [[PR #271](https://github.com/buildkite/terraform-provider-buildkite/pull/271)] @mattclegg
-   Add PR/issue templates [[PR #272](https://github.com/buildkite/terraform-provider-buildkite/pull/272)] @jradtilbrook
-   Add bug report issue template [[PR #273](https://github.com/buildkite/terraform-provider-buildkite/pull/273)] @jradtilbrook
-   Use gotestsum for running and reporting tests [[PR #274](https://github.com/buildkite/terraform-provider-buildkite/pull/274)] @jradtilbrook
-   Remove Computed values from Pipeline where not required [[PR #275](https://github.com/buildkite/terraform-provider-buildkite/pull/275)] @mcncl
-   SUP-995: Changelog updates, v0.18.0 release prep [[PR #276](https://github.com/buildkite/terraform-provider-buildkite/pull/276)] @james2791

### Fixed

-   Fixed issues when bumping genqlient from 0.4.0 to 0.6.0 [[PR #278](https://github.com/buildkite/terraform-provider-buildkite/pull/278)] @lizrabuya

## [v0.17.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.17.0...v0.17.1)

### Fixed

-   SUP-906/Fix: Adjustment of README version, Pipeline Argument Reference amendments [[PR #269](https://github.com/buildkite/terraform-provider-buildkite/pull/269)] @james2791

## [v0.17.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.16.0...v0.17.0)

### Added

-   SUP-707: Pipeline resource's steps made optional, default pipeline upload step [[PR #265](https://github.com/buildkite/terraform-provider-buildkite/pull/265)] @james2791
-   Update the paths where we load environment variables from [[PR #266](https://github.com/buildkite/terraform-provider-buildkite/pull/265)] @yob

## [v0.16.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.15.0...v0.16.0)

### Added

-   Allow release pipeline to pull from private ECR registry [[PR #258](https://github.com/buildkite/terraform-provider-buildkite/pull/258)] @ellsclytn
-   Set User-Agent header on both REST and graphql requests [[PR #259](https://github.com/buildkite/terraform-provider-buildkite/pull/259)] @yob
-   Update terraform SDKv2 to the latest version [[PR #261](https://github.com/buildkite/terraform-provider-buildkite/pull/261)] @yob
-   Run go mod tidy [[PR #262](https://github.com/buildkite/terraform-provider-buildkite/pull/262)] @yob
-   SUP-819 Retrieve org id only once in provider configuration [[PR #263](https://github.com/buildkite/terraform-provider-buildkite/pull/263)] @jradtilbrook
-   SUP-820 Pull latest 1.4 version terraform from docker image [[PR #264](https://github.com/buildkite/terraform-provider-buildkite/pull/264)] @jradtilbrook

## [v0.15.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.14.0...v0.15.0)

### Added

-   Don't include null body in GET requests [[PR #254](https://github.com/buildkite/terraform-provider-buildkite/pull/254)] @nhurden
-   Set User-Agent header in client [[PR #256](https://github.com/buildkite/terraform-provider-buildkite/pull/256)] @danstn

## [v0.14.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.12.2...v0.14.0)

### Added

-   Update Go and the package dependendies (inc SUP-841) [[PR #240](https://github.com/buildkite/terraform-provider-buildkite/pull/240)] @mcncl
-   SUP-857 Manually update go getter & deps [[PR #246](https://github.com/buildkite/terraform-provider-buildkite/pull/246)] @mcncl
-   Add documentation around plugin override for local dev [[PR #247](https://github.com/buildkite/terraform-provider-buildkite/pull/247)] @mcncl
-   SUP-838 Ensure CI passes/fails correctly [[PR #248](https://github.com/buildkite/terraform-provider-buildkite/pull/248)] @jradtilbrook
-   SUP-866 Add deletion protection for a pipeline [[PR #250](https://github.com/buildkite/terraform-provider-buildkite/pull/250)] @mcncl

### Fixed

-   SUP-770 Fix panic in `GetOrganizationID` [[PR #249](https://github.com/buildkite/terraform-provider-buildkite/pull/249)] @jradtilbrook

## [v0.12.2](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.12.1...v0.12.2)

### Added

-   Add a reviewer to dependabot PRs [[PR #236](https://github.com/buildkite/terraform-provider-buildkite/pull/236)] @yob
-   Add support for timeout settings. [[PR #238](https://github.com/buildkite/terraform-provider-buildkite/pull/238)] @mcncl

## [v0.12.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.12.0...v0.12.1)

### Added

-   Add `organization_settings` documentation [[PR #237](https://github.com/buildkite/terraform-provider-buildkite/pull/237)] @mcncl

## [v0.12.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.11.1...v0.12.0)

### Added

-   Added Organisational settings [[PR #230](https://github.com/buildkite/terraform-provider-buildkite/pull/230)] @mcncl

## [v0.11.1](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.11.0...v0.11.1)

-   Documentation had fallen out of sync due to lack of tag use. This change in the version includes a tag bump in order to merge documentation changes/improvements in to the provider page.

###

-   GraphQL demo with Khan/genqlient [[PR #205](https://github.com/buildkite/terraform-provider-buildkite/pull/205)] @jradtilbrook
-   Add `allow_rebuilds documentation`. Grammar. [[#PR 208](https://github.com/buildkite/terraform-provider-buildkite/pull/208)] @jmctune
-   SUP-191 Generate test coverage [[PR #206](https://github.com/buildkite/terraform-provider-buildkite/pull/206)] @jradtilbrook
-   Add arch command for agnostic support of architecture in build command [[PR #228](https://github.com/buildkite/terraform-provider-buildkite/pull/228)] @mcncl
-   Update version and tag so that documentation is merged in to provider [[PR #229](https://github.com/buildkite/terraform-provider-buildkite/pull/229)] @mcncl

## [v0.11.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.10.0...v0.11.0)

### Added

-   Allow configuring API endpoints [[PR #202](https://github.com/buildkite/terraform-provider-buildkite/pull/202)] @jradtilbrook

## [v0.10.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.9.0...v0.10.0)

### Added

-   Allow tests to run on PRs [[PR #197](https://github.com/buildkite/terraform-provider-buildkite/pull/197)] @jradtilbrook

### Fixed

-   Fix cluster support [[#PR 200](https://github.com/buildkite/terraform-provider-buildkite/pull/200)] @jradtilbrook

## [v0.9.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.8.0...v0.9.0)

### Added

-   Add team data source [[PR #190](https://github.com/buildkite/terraform-provider-buildkite/pull/190)] @margueritepd
-   add support for tags [[PR #186](https://github.com/buildkite/terraform-provider-buildkite/pull/186)] @mhornbacher
-   Add allow rebuilds to pipeline resource [[#PR 193](https://github.com/buildkite/terraform-provider-buildkite/pull/193)] @jradtilbrook

## [v0.8.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.7.0...v0.8.0)

### Added

-   Add `cluster_id` argument to pipeline resource [[PR #181](https://github.com/buildkite/terraform-provider-buildkite/pull/181)] @kate-syberspace

## [v0.7.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.6.0...v0.7.0)

### Fixed

-   Brought back build target for darwin/arm64 [[PR #189](https://github.com/buildkite/terraform-provider-buildkite/pull/189)] @mhornbacher

## [v0.6.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.5.0...v0.6.0)

### Added

-   `buildkite_team_member` resource: Manage organisation team membership [[PR #173](https://github.com/buildkite/terraform-provider-buildkite/pull/173)] @jradtilbrook
    Bump Golang to 1.17.3
-   Pipeline resource: Add build_pull_request_labels_changed property [[PR #164](https://github.com/buildkite/terraform-provider-buildkite/pull/164)] @hadusam

### Fixed

-   Fixed typo in pipeline docs [[PR #172](https://github.com/buildkite/terraform-provider-buildkite/pull/172)] @RussellRollins
-   Added `cancel_deleted_branch_builds` to pipeline docs [[PR #160](https://github.com/buildkite/terraform-provider-buildkite/pull/160)] @keith

## [v0.5.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.4.0...v0.5.0)

### Added

-   pipeline resource: Add badge_url property [[PR #151](https://github.com/buildkite/terraform-provider-buildkite/pull/151)] @JPScutt
-   pipeline resource: Add filter_condition and filter_enabled to provider_settings [[PR #157](https://github.com/buildkite/terraform-provider-buildkite/pull/157)] @gu-kevin

### Fixed

-   Improved documentation for pipeline resource [[PR #145](https://github.com/buildkite/terraform-provider-buildkite/pull/145)] [[PR #146](https://github.com/buildkite/terraform-provider-buildkite/pull/146)] @jlisee
-   Improved error when an unrecognised team slug is used in pipeline resource [[PR #155](https://github.com/buildkite/terraform-provider-buildkite/pull/155)] @yob
-   Improved error message when an unrecognised ID is used while importing a pipeline schedule [[PR #144](https://github.com/buildkite/terraform-provider-buildkite/pull/144)] @yob

## [v0.4.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.3.0...v0.4.0)

### Added

-   `buildkite_meta` data source for fetching the IP addresses Buildkite uses for webhooks [[PR #136](https://github.com/buildkite/terraform-provider-buildkite/pull/136)] @yob

## [v0.3.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.2.0...v0.3.0)

### Added

-   `buildkite_pipeline` resource can now manage provider settings (which webhooks to build on, etc) [[PR #123](https://github.com/buildkite/terraform-provider-buildkite/pull/123)] @vgrigoruk

### Changed

-   `buildkite_pipeline` resource: use 'Computed: true' for attributes that are initialized on backend [[PR #125](https://github.com/buildkite/terraform-provider-buildkite/pull/125)] @vgrigoruk
    -   when these properties are unspecified in terraform, default values are left to Buildkite to define

## [v0.2.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.1.0...v0.2.0)

### Added

-   New `buildkite_pipeline` data source [[PR #106](https://github.com/buildkite/terraform-provider-buildkite/pull/106)] @yob

### Changed

-   Add darwin/arm64 (M1 systems) to the build matrix [[PR #104](https://github.com/buildkite/terraform-provider-buildkite/pull/104)] @yob
-   The following resources and data sources can now be used by API tokens that belong to non administrators, provided
    the token belongs to a user who has team maintainer permissions [[PR #112](https://github.com/buildkite/terraform-provider-buildkite/pull/112)] @chloeruka @yob
    -   `buildkite_pipeline` resource
    -   `buildkite_pipeline` data source
    -   `buildkite_pipeline_schedule` resource
-   All resources and data sources now have acceptance tests [many PRs] @chloeruka @yob

## [v0.1.0](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.0.17...v0.1.0)

### Added

-   New `pipeline_schedule` resource [[PR #87](https://github.com/buildkite/terraform-provider-buildkite/pull/87)] @vgrigoruk

### Changed

-   Require terraform 0.13 or greater [[PR #89](https://github.com/buildkite/terraform-provider-buildkite/pull/89)] @vgrigoruk
-   Add PowerPC 64 LE to the build matrix [[PR #92](https://github.com/buildkite/terraform-provider-buildkite/pull/92)] @runlevel5

## [v0.0.17](https://github.com/buildkite/terraform-provider-buildkite/compare/v0.0.16...v0.0.17)

-   No code changes from 0.0.16 - just the first release signed by a buildkite gpg key that will be
    available in the terraform registry as buildkite/buildkite.
