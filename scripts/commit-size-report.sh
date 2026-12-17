#!/usr/bin/env bash
# commit-size-report.sh: average and median changed lines of non-test code,
# per commit and per pull request, for a span of time (the monthly report).
#
#   commit-size-report.sh --since <date> --until <date> [--prs <file>]
#
# Lines are counted the way scripts/guards/check-commit.sh counts them: added
# plus deleted, in files that match neither HARNESS_TEST_GLOBS nor
# HARNESS_IGNORED_GLOBS from harness.conf. Merge commits are left out.
# The --prs file has one line per merged pull request: "<number> <base> <head>";
# a pull request's size is the sum of its commits in base..head.
# The output is a Markdown table, for a CI job summary.
set -euo pipefail

HERE="$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")" && pwd)"
# shellcheck source=guards/lib.sh
source "$HERE/guards/lib.sh"

since=""; until_=""; prs=""
while [ $# -gt 0 ]; do
  case "$1" in
    --since) since="${2:?--since needs a date}"; shift 2 ;;
    --until) until_="${2:?--until needs a date}"; shift 2 ;;
    --prs) prs="${2:?--prs needs a file}"; shift 2 ;;
    *) sed -n '2,13p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//' >&2; exit 2 ;;
  esac
done
[ -n "$since" ] && [ -n "$until_" ] || { echo "--since and --until are required" >&2; exit 2; }

root="$(harness_root)" || { echo "not inside a git repository" >&2; exit 2; }
cd "$root"
harness_load_conf "$root" || exit 2
target="${HARNESS_SIZE_TARGET:-200}"

# commit_lines <sha>: changed lines of non-test code in one commit.
commit_lines() {
  local total=0 added deleted path
  while IFS=$'\t' read -r added deleted path; do
    [ -n "${path:-}" ] || continue
    is_test_path "$path" && continue
    is_ignored_path "$path" && continue
    [ "$added" = "-" ] && added=0
    [ "$deleted" = "-" ] && deleted=0
    total=$((total + added + deleted))
  done < <(git show --no-renames --format= --numstat "$1")
  echo "$total"
}

# row <label> <sizes...>: one table row with count, average, median, over target.
row() {
  local label="$1"; shift
  local n=$# over=0 sum=0 s
  if [ "$n" -eq 0 ]; then
    printf '| %s | 0 | - | - | 0 |\n' "$label"
    return
  fi
  for s in "$@"; do
    sum=$((sum + s))
    [ "$s" -gt "$target" ] && over=$((over + 1))
  done
  local sorted median
  sorted=()
  # A read loop rather than mapfile, which macOS's bash 3.2 does not have.
  while IFS= read -r s; do sorted+=("$s"); done < <(printf '%s\n' "$@" | sort -n)
  if [ $((n % 2)) -eq 1 ]; then
    median="${sorted[$((n / 2))]}"
  else
    median=$(( (sorted[n / 2 - 1] + sorted[n / 2] + 1) / 2 ))
  fi
  printf '| %s | %d | %d | %d | %d |\n' "$label" "$n" $(( (2 * sum + n) / (2 * n) )) "$median" "$over"
}

commit_sizes=()
for sha in $(git rev-list --no-merges --since="$since" --until="$until_" HEAD); do
  commit_sizes+=("$(commit_lines "$sha")")
done

echo "## Changed lines of non-test code, $since to $until_"
echo
echo "Counted as the commit guard counts them; target $target lines per commit (harness.conf)."
echo
echo "| | Count | Average | Median | Over target |"
echo "| --- | --- | --- | --- | --- |"
row "Commits" "${commit_sizes[@]+"${commit_sizes[@]}"}"

if [ -n "$prs" ]; then
  pr_sizes=()
  while read -r number base head; do
    [ -n "${number:-}" ] || continue
    total=0
    for sha in $(git rev-list --no-merges "$base..$head"); do
      total=$((total + $(commit_lines "$sha")))
    done
    pr_sizes+=("$total")
  done < "$prs"
  row "Pull requests" "${pr_sizes[@]+"${pr_sizes[@]}"}"
fi
