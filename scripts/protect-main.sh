#!/usr/bin/env bash
# protect-main.sh: apply the branch protection that P0-03 asks for to main.
#
#   scripts/protect-main.sh [--dry-run] [owner/repo]
#
# main then takes changes only through pull requests that pass the harness,
# CI and DCO checks and have an approving review from a code owner
# (.github/CODEOWNERS); force pushes and deleting main are refused.
#
# The repository owner keeps the admin bypass (enforce_admins is off),
# because GitHub never lets the author of a pull request approve it, and a
# project with one maintainer could otherwise merge nothing of its own.
# Turn it on once a second maintainer can review.
#
# GitHub offers branch protection on a private repository only with GitHub Pro
# or a paid plan; on a free plan it works once the repository is public.
# --dry-run prints the settings without calling GitHub. Needs gh, signed in
# as a repository admin.
set -euo pipefail

dry=""; repo="marcelomatao/dispatchyard"
for a in "$@"; do
  case "$a" in
    --dry-run) dry=1 ;;
    */*) repo="$a" ;;
    *) echo "usage: scripts/protect-main.sh [--dry-run] [owner/repo]" >&2; exit 2 ;;
  esac
done

settings='{
  "required_status_checks": {
    "strict": true,
    "contexts": ["commits", "secrets", "layers", "fresh-clone", "release-config", "image", "modules", "dco"]
  },
  "enforce_admins": false,
  "required_pull_request_reviews": {
    "require_code_owner_reviews": true,
    "required_approving_review_count": 1,
    "dismiss_stale_reviews": true
  },
  "restrictions": null,
  "required_linear_history": true,
  "required_conversation_resolution": true,
  "allow_force_pushes": false,
  "allow_deletions": false
}'

if [ -n "$dry" ]; then
  echo "$settings"
  exit 0
fi
gh api -X PUT "repos/$repo/branches/main/protection" --input - <<<"$settings" >/dev/null
echo "main on $repo is protected"
