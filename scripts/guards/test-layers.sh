#!/usr/bin/env bash
# test-layers.sh: run the project's test layers, in order, on one commit.
#
#   test-layers.sh [--rev <commit>]   test a commit (default HEAD) in a clean export
#   test-layers.sh --worktree         test the files as they are on disk (CI)
#   test-layers.sh --layer <name>     run one layer only (CI runs one per step)
#   test-layers.sh --no-cache         ignore a remembered pass
#
# The layers and their commands come from harness.conf (HARNESS_LAYERS and the
# layer_<name> functions). The rules it enforces:
#   * the layers run in the declared order, and the first red layer stops the
#     run: a later layer means nothing on top of a broken earlier one;
#   * a layer with no tests fails, unless HARNESS_OMITTED_LAYERS names it with
#     a reason; leaving a layer out is allowed, leaving it out silently is not;
#   * a layer that is listed as omitted but has tests fails too, so the list
#     never claims an omission that is no longer true.
# With --rev, the commit is exported with `git archive`, so uncommitted files on
# disk can neither help nor hurt the result, and the harness.conf that judges
# the commit is the commit's own. A pass is remembered per tree, so pushing the
# same tree twice runs the layers once.
set -uo pipefail

HERE="$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")" && pwd)"
# shellcheck source=lib.sh
source "$HERE/lib.sh"

rev=HEAD; worktree=0; only=""; use_cache=1
while [ $# -gt 0 ]; do
  case "$1" in
    --rev) rev="${2:-}"; shift 2 ;;
    --worktree) worktree=1; shift ;;
    --layer) only="${2:-}"; shift 2 ;;
    --no-cache) use_cache=0; shift ;;
    -h|--help) sed -n '2,8p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

root="$(harness_root)" || { harness_guard_error "not inside a git repository; nothing tested"; exit 0; }
cd "$root" || exit 0

workdir="$root"; cleanup=""
cache_file=""
if [ "$worktree" -eq 0 ]; then
  sha="$(git rev-parse -q --verify "$rev^{commit}")" || { harness_guard_error "no commit '$rev'; nothing tested"; exit 0; }
  tree="$(git rev-parse "$sha^{tree}")"
  if [ "$use_cache" -eq 1 ] && [ -z "$only" ]; then
    key="$(printf '%s %s' "$tree" "$(go version 2>/dev/null)" | sha256sum | cut -c1-32)"
    cache_dir="$(cd "$(git rev-parse --git-common-dir)" && pwd)/harness-cache"
    cache_file="$cache_dir/$key"
    if [ -f "$cache_file" ]; then
      harness_note "test layers: tree ${tree:0:7} already passed every layer at $(cat "$cache_file"); not run again"
      exit 0
    fi
  fi
  workdir="$(mktemp -d "${TMPDIR:-/tmp}/harness-layers.XXXXXX")" || { harness_guard_error "cannot make a temp dir; nothing tested"; exit 0; }
  cleanup="$workdir"
  trap '[ -n "$cleanup" ] && rm -rf "$cleanup"' EXIT
  git archive "$sha" | tar -x -C "$workdir" || { harness_guard_error "cannot export ${sha:0:7}; nothing tested"; exit 0; }
  harness_note "test layers: testing ${sha:0:7} in a clean export"
fi

cd "$workdir" || exit 0
harness_load_conf "$workdir" || exit 0

if ! harness_has_code; then
  harness_note "test layers: no code yet, nothing to test"
  exit 0
fi

omitted_reason() { # <layer>
  local e
  for e in "${HARNESS_OMITTED_LAYERS[@]+"${HARNESS_OMITTED_LAYERS[@]}"}"; do
    case "$e" in "$1:"*) printf '%s' "${e#"$1":}" | sed 's/^[[:space:]]*//'; return 0 ;; esac
  done
  return 1
}

summary=()
status=0
for layer in "${HARNESS_LAYERS[@]}"; do
  [ -z "$only" ] || [ "$only" = "$layer" ] || continue
  if ! declare -F "layer_$layer" >/dev/null || ! declare -F "layer_has_tests_$layer" >/dev/null; then
    harness_guard_error "harness.conf lists layer '$layer' but defines no layer_$layer or layer_has_tests_$layer; it did NOT run"
    summary+=("$layer	NOT RUN (not defined)")
    continue
  fi
  reason="$(omitted_reason "$layer")"; is_omitted=$?
  # The probe runs without pipefail: a probe such as `find | grep -q .` stops
  # reading at the first match, and the writer's SIGPIPE must not read as
  # "no tests".
  if (set +o pipefail; "layer_has_tests_$layer"); then
    if [ "$is_omitted" -eq 0 ]; then
      harness_finding "layer '$layer' has tests but harness.conf still lists it as omitted ($reason)" \
        "Remove its line from HARNESS_OMITTED_LAYERS, so the layer runs and the list stays true."
      summary+=("$layer	FAILED (listed as omitted)"); status=1; break
    fi
    printf '%s\n' "── layer: $layer ──" >&2
    start=$(date +%s)
    if "layer_$layer" >&2; then
      summary+=("$layer	passed in $(( $(date +%s) - start ))s")
    else
      harness_finding "layer '$layer' is red" \
        "Its output is above. Later layers did not run: the order is fixed, and a later" \
        "layer proves nothing on top of a broken one. Fix it, or for one deliberate push" \
        "only: HARNESS_ALLOW_RED_PUSH=1 git push … and say why in the pull request."
      summary+=("$layer	FAILED"); status=1; break
    fi
  elif [ "$is_omitted" -eq 0 ]; then
    summary+=("$layer	omitted: $reason")
  else
    harness_finding "layer '$layer' has no tests" \
      "Every layer is either tested or deliberately left out with the reason. Add the" \
      "first $layer test, or add this line to HARNESS_OMITTED_LAYERS in harness.conf:" \
      "    '$layer: <why this project has no $layer tests yet>'"
    summary+=("$layer	FAILED (no tests, not listed as omitted)"); status=1; break
  fi
done

printf '%s\n' "── test layers ──" >&2
printf '%s\n' "${summary[@]}" | awk -F'\t' '{ printf "  %-12s %s\n", $1, $2 }' >&2

if [ "$status" -eq 0 ] && [ -n "$cache_file" ]; then
  mkdir -p "$(dirname "$cache_file")" && date -u +%FT%TZ > "$cache_file"
fi
exit "$status"
