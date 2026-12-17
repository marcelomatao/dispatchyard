#!/usr/bin/env bash
# check-dco.sh: check that every commit in a range carries a Developer
# Certificate of Origin sign-off by its author (see CONTRIBUTING.md).
#
#   scripts/check-dco.sh <base>..<head>
#
# A commit passes when its trailer block has a "Signed-off-by: Name <email>"
# line whose email matches the commit author's, ignoring case. Merge commits
# are skipped; the commits they bring in are checked. Exits 1 and names each
# failing commit, or 2 for a usage error.
set -euo pipefail

range="${1:-}"
case "$range" in
  *..*) ;;
  *) echo "usage: scripts/check-dco.sh <base>..<head>" >&2; exit 2 ;;
esac

failed=0
checked=0
while read -r sha; do
  [ -n "$sha" ] || continue
  checked=$((checked + 1))
  author="$(git log -1 --format=%ae "$sha" | tr '[:upper:]' '[:lower:]')"
  signoffs="$(git log -1 --format=%B "$sha" | git interpret-trailers --parse \
    | sed -n 's/^Signed-off-by: .*<\(.*\)>[[:space:]]*$/\1/p' | tr '[:upper:]' '[:lower:]')"
  subject="$(git log -1 --format=%s "$sha")"
  if [ -z "$signoffs" ]; then
    echo "${sha:0:12} $subject: no Signed-off-by line in its trailers"
    failed=1
  elif ! grep -qxF "$author" <<<"$signoffs"; then
    echo "${sha:0:12} $subject: not signed off by its author <$author>"
    failed=1
  fi
done < <(git rev-list --no-merges "$range")

if [ "$failed" -ne 0 ]; then
  echo
  echo "Each commit needs 'Signed-off-by: Your Name <your@email>' matching its author."
  echo "Add it with 'git commit -s', or for existing commits: git rebase --signoff <base>"
  exit 1
fi
echo "DCO: $checked commit(s) signed off by their authors"
