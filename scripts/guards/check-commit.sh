#!/usr/bin/env bash
# check-commit.sh: the commit-level guards of the open-source harness.
#
#   check-commit.sh --staged <message file>   what the commit-msg hook runs
#   check-commit.sh --commit <sha>            one existing commit (pre-push, CI)
#   check-commit.sh --range <base> <head>     every non-merge commit in base..head (CI)
#
# It refuses a commit when:
#   1. its subject line is empty or longer than 72 characters;
#   2. it changes more lines of non-test code than HARNESS_SIZE_TARGET
#      (harness.conf) and the message has no "Large-commit: <reason>" trailer;
#   3. it changes source code in a directory and no test in that directory,
#      and the message has no "Tests-omitted: <reason>" trailer.
# The trailers are the overrides. They are written in the commit itself, so the
# reason for every exception stays in the history for reviewers to read.
#
# "Lines of non-test code" = lines added + lines deleted, from `git diff
# --numstat`, in files that match neither HARNESS_TEST_GLOBS nor
# HARNESS_IGNORED_GLOBS. A binary file counts as 0. Renames count as a delete
# plus an add, so a pure move can need a Large-commit trailer; say "move only".
#
# Known limit: under `git commit --amend` the staged diff is the amendment, not
# the whole commit. The pre-push hook and CI check each commit whole, so an
# amended commit is still judged before it leaves the machine.
set -uo pipefail

HERE="$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")" && pwd)"
# shellcheck source=lib.sh
source "$HERE/lib.sh"

EMPTY_TREE=4b825dc642cb6eb9a060e54bf8d69288fbee4904

usage() { sed -n '2,8p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; }

# check_one <label> <message file> <git diff args...>
check_one() {
  local label="$1" msgfile="$2"
  shift 2
  local findings=0

  # 1. Subject line.
  local subject
  subject="$(grep -v '^#' "$msgfile" | sed -n '/[^[:space:]]/{p;q;}')"
  if [ -z "$subject" ]; then
    harness_finding "$label: the commit message has no subject line" \
      "Write one line that says what the commit does, in the imperative: 'lease: renew before expiry'."
    findings=1
  elif [ "${#subject}" -gt 72 ]; then
    harness_finding "$label: the subject line is ${#subject} characters; the limit is 72" \
      "Subject: $subject" \
      "Keep the summary short and move the detail into the body, after a blank line."
    findings=1
  fi

  # 2 and 3 read the diff.
  local numstat namestat
  numstat="$(git diff --no-renames --numstat "$@" 2>&1)" \
    || { harness_guard_error "$label: git diff failed, size and test checks did NOT run: $numstat"; return "$findings"; }
  namestat="$(git diff --no-renames --name-status "$@" 2>&1)" \
    || { harness_guard_error "$label: git diff failed, test check did NOT run: $namestat"; return "$findings"; }

  # 2. Size.
  local total=0 added deleted path counted=()
  while IFS=$'\t' read -r added deleted path; do
    [ -n "${path:-}" ] || continue
    is_test_path "$path" && continue
    is_ignored_path "$path" && continue
    [ "$added" = "-" ] && added=0
    [ "$deleted" = "-" ] && deleted=0
    total=$((total + added + deleted))
    counted+=("$((added + deleted))	$path")
  done <<< "$numstat"

  local target="${HARNESS_SIZE_TARGET:-200}"
  if [ "$total" -gt "$target" ]; then
    local why
    why="$(trailer_value "$msgfile" 'Large-commit')"
    if [ -n "$why" ]; then
      harness_note "$label: $total lines of non-test code (target $target), accepted: Large-commit: $why"
    else
      local top
      top="$(printf '%s\n' "${counted[@]}" | sort -rn | head -5 | awk -F'\t' '{printf "    %5d  %s\n", $1, $2}')"
      harness_finding "$label: $total lines of non-test code changed; the target is $target" \
        "Largest files:" "$top" \
        "Split it into smaller commits that each build and pass their tests, or, when it" \
        "genuinely cannot be split, add a trailer at the end of the message:" \
        "    Large-commit: <why this one has to be big>"
      findings=1
    fi
  fi

  # 3. A source change comes with a test change in the same directory.
  local status dirs_changed=() dirs_tested=() d
  while IFS=$'\t' read -r status path; do
    [ -n "${path:-}" ] || continue
    if is_test_path "$path"; then
      d="$(dirname "$path")"
      # testdata/ belongs to the package above it.
      d="${d%%/testdata*}"; [ "$d" = "testdata" ] && d="."
      dirs_tested+=("$d")
      continue
    fi
    is_ignored_path "$path" && continue
    is_source_path "$path" || continue
    [ "$status" = "D" ] && continue           # removing code needs no new test
    dirs_changed+=("$(dirname "$path")")
  done <<< "$namestat"

  local untested=()
  for d in $(printf '%s\n' "${dirs_changed[@]}" | sort -u); do
    printf '%s\n' "${dirs_tested[@]}" | grep -qxF "$d" || untested+=("$d")
  done
  if [ "${#untested[@]}" -gt 0 ]; then
    local why
    why="$(trailer_value "$msgfile" 'Tests-omitted')"
    if [ -n "$why" ]; then
      harness_note "$label: no test change in ${untested[*]}, accepted: Tests-omitted: $why"
    else
      harness_finding "$label: code changed with no test change in the same package" \
        "Packages: ${untested[*]}" \
        "Add or update the unit tests for this behaviour in the same commit, or, when no" \
        "test makes sense (a comment, a rename, generated code), add a trailer:" \
        "    Tests-omitted: <why no test applies>"
      findings=1
    fi
  fi
  return "$findings"
}

main() {
  local root
  root="$(harness_root)" || { harness_guard_error "not inside a git repository"; exit 0; }
  cd "$root" || exit 0
  harness_load_conf "$root" || exit 0

  case "${1:-}" in
    --staged)
      [ -r "${2:-}" ] || { harness_guard_error "--staged needs the message file"; exit 0; }
      check_one "this commit" "$2" --cached
      exit $?
      ;;
    --commit)
      local sha="${2:-}" parents msg rc
      git rev-parse -q --verify "$sha^{commit}" >/dev/null || { harness_guard_error "no commit $sha"; exit 0; }
      parents="$(git rev-list --parents -n1 "$sha" | wc -w)"
      if [ "$parents" -gt 2 ]; then harness_note "${sha:0:7}: merge commit, not checked"; exit 0; fi
      msg="$(mktemp)"; git log -1 --format=%B "$sha" > "$msg"
      if [ "$parents" -eq 1 ]; then
        check_one "${sha:0:7}" "$msg" "$EMPTY_TREE" "$sha"; rc=$?
      else
        check_one "${sha:0:7}" "$msg" "$sha^" "$sha"; rc=$?
      fi
      rm -f "$msg"; exit "$rc"
      ;;
    --range)
      local base="${2:-}" head="${3:-}" sha rc=0
      [ -n "$base" ] && [ -n "$head" ] || { usage; exit 2; }
      for sha in $(git rev-list --reverse --no-merges "$base..$head"); do
        "$HERE/check-commit.sh" --commit "$sha" || rc=1
      done
      exit "$rc"
      ;;
    -h|--help) usage; exit 0 ;;
    *) usage; exit 2 ;;
  esac
}

main "$@"
