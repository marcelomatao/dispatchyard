#!/usr/bin/env bash
# release-provenance.sh: print the SLSA v1 build provenance predicate for a
# release, from the GitHub Actions run it is in.
#
#   scripts/release-provenance.sh > "$RUNNER_TEMP/provenance.json"
#
# The release workflow runs it before GoReleaser, which signs the predicate
# with cosign as an in-toto attestation for checksums.txt and for the image;
# cosign adds the subjects (the digests), so the predicate names no artifact.
# The layout follows GitHub's own buildType for Actions workflows, so tools
# that read GitHub's artifact attestations read this one too. It also records
# the exact tool versions, which a rebuild needs to get the same bytes.
#
# Every input is an environment variable: the ones GitHub Actions sets, and
# the tool versions the workflow pins. A missing one is an error that names it.
set -euo pipefail

for name in GITHUB_SERVER_URL GITHUB_REPOSITORY GITHUB_REPOSITORY_ID \
  GITHUB_REPOSITORY_OWNER_ID GITHUB_REF GITHUB_SHA GITHUB_EVENT_NAME \
  GITHUB_RUN_ID GITHUB_RUN_ATTEMPT RUNNER_ENVIRONMENT \
  GO_VERSION GORELEASER_VERSION COSIGN_VERSION SYFT_VERSION; do
  if [ -z "${!name:-}" ]; then
    echo "release-provenance.sh: $name is not set" >&2
    exit 1
  fi
done

repo_url="$GITHUB_SERVER_URL/$GITHUB_REPOSITORY"

jq -n \
  --arg repo_url "$repo_url" \
  --arg ref "$GITHUB_REF" \
  --arg sha "$GITHUB_SHA" \
  --arg event "$GITHUB_EVENT_NAME" \
  --arg repo_id "$GITHUB_REPOSITORY_ID" \
  --arg owner_id "$GITHUB_REPOSITORY_OWNER_ID" \
  --arg runner "$RUNNER_ENVIRONMENT" \
  --arg invocation "$repo_url/actions/runs/$GITHUB_RUN_ID/attempts/$GITHUB_RUN_ATTEMPT" \
  --arg go "$GO_VERSION" \
  --arg goreleaser "$GORELEASER_VERSION" \
  --arg cosign "$COSIGN_VERSION" \
  --arg syft "$SYFT_VERSION" \
  '{
    buildDefinition: {
      buildType: "https://actions.github.io/buildtypes/workflow/v1",
      externalParameters: {
        workflow: {ref: $ref, repository: $repo_url, path: ".github/workflows/release.yml"}
      },
      internalParameters: {
        github: {
          event_name: $event,
          repository_id: $repo_id,
          repository_owner_id: $owner_id,
          runner_environment: $runner
        },
        tools: {go: $go, goreleaser: $goreleaser, cosign: $cosign, syft: $syft}
      },
      resolvedDependencies: [
        {uri: ("git+" + $repo_url + "@" + $ref), digest: {gitCommit: $sha}}
      ]
    },
    runDetails: {
      builder: {id: "https://github.com/actions/runner/github-hosted"},
      metadata: {invocationId: $invocation}
    }
  }'
