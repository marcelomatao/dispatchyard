#!/usr/bin/env bash
# lib.sh: shared helpers for the harness guards. Sourced, never run.
#
# Every guard reports in one of three voices, so a reader can tell them apart:
#   finding     the change breaks a rule; the guard refuses it and names the fix
#   guard error the guard itself could not check; it says so loudly and lets
#               the change through, because a broken guard must never pass
#               silently and must never block work it did not examine
#   note        information only

if [ -t 2 ]; then
  H_RED=$'\033[31m'; H_YEL=$'\033[33m'; H_DIM=$'\033[2m'; H_OFF=$'\033[0m'
else
  H_RED=''; H_YEL=''; H_DIM=''; H_OFF=''
fi

harness_finding() { # <title> [detail lines...]
  printf '%s\n' "${H_RED}BLOCKED: $1${H_OFF}" >&2
  shift
  local l
  for l in "$@"; do printf '  %s\n' "$l" >&2; done
}
harness_guard_error() { printf '%s\n' "${H_YEL}GUARD ERROR: $*${H_OFF}" >&2; }
harness_note()        { printf '%s\n' "${H_DIM}$*${H_OFF}" >&2; }

# The repository root, and the harness config loaded from it.
harness_root() { git rev-parse --show-toplevel 2>/dev/null; }

harness_load_conf() { # [dir]
  local dir="${1:-$(harness_root)}"
  if [ ! -r "$dir/harness.conf" ]; then
    harness_guard_error "no harness.conf at ${dir:-?}; the guards cannot check anything"
    return 1
  fi
  # shellcheck source=/dev/null
  source "$dir/harness.conf"
}

# path_matches <path> <glob>...: true when the path matches any glob.
path_matches() {
  local p="$1" g
  shift
  for g in "$@"; do
    # shellcheck disable=SC2053
    [[ "$p" == $g ]] && return 0
  done
  return 1
}

is_test_path()    { path_matches "$1" "${HARNESS_TEST_GLOBS[@]}"; }
is_ignored_path() { path_matches "$1" "${HARNESS_IGNORED_GLOBS[@]}"; }
is_source_path()  { path_matches "$1" "${HARNESS_SOURCE_GLOBS[@]}"; }

# The value of a trailer in a commit message file, or nothing.
# Accepts "Key: value" on a line of its own anywhere after the subject.
trailer_value() { # <message file> <key>
  sed -n '2,$p' "$1" | grep -v '^#' | sed -n "s/^$2:[[:space:]]*\(.*[^[:space:]]\)[[:space:]]*\$/\1/p" | head -1
}
