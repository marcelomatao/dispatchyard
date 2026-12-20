#!/usr/bin/env bash
# secret-scan.sh: the secret-leak guard of the open-source harness, run with gitleaks.
#
#   secret-scan.sh --staged             the staged change (what the pre-commit hook runs)
#   secret-scan.sh --range <base> <head> the commits in base..head (pre-push)
#   secret-scan.sh --all                every commit in the history (CI)
#
# It refuses when gitleaks finds a secret. The rules are gitleaks' own, plus
# the repository's .gitleaks.toml, which the harness installs from
# projects/<project>/gitleaks.toml. That file is the only place to allow a
# finding, such as a fake key in a test fixture; there is no trailer that
# skips this guard, so every exception is reviewed in the harness itself.
#
# Findings are always redacted: no secret is printed, and no report file is
# written. Without gitleaks the guard cannot check: it says so as a guard
# error and lets the change through, except under CI=true, where it fails.
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
source "$here/lib.sh"

usage() { sed -n '2,7p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; }

main() {
  local root mode="${1:-}"
  root="$(harness_root)" || { harness_guard_error "not inside a git repository"; exit 0; }
  cd "$root" || exit 0

  if ! command -v gitleaks >/dev/null; then
    if [ "${CI:-}" = "true" ]; then
      harness_finding "gitleaks is not installed, so no secret scan ran" \
        "CI must install it; see the secrets job in .github/workflows/harness.yml."
      exit 1
    fi
    harness_guard_error "gitleaks is not installed; the secret scan did NOT run (CI runs it)." \
      "Install it with: go install github.com/zricethezav/gitleaks/v8@v8.30.1"
    exit 0
  fi

  local args=(git --redact --no-banner --exit-code 1 --log-level warn)
  [ -f .gitleaks.toml ] && args+=(--config .gitleaks.toml)
  case "$mode" in
    --staged) args+=(--pre-commit --staged) ;;
    --range)
      [ -n "${2:-}" ] && [ -n "${3:-}" ] || { usage >&2; exit 2; }
      args+=(--log-opts "--no-merges $2..$3") ;;
    --all) ;;
    *) usage >&2; exit 2 ;;
  esac

  local out rc
  out="$(gitleaks "${args[@]}" . 2>&1)"; rc=$?
  case "$rc" in
    0) exit 0 ;;
    1)
      harness_finding "gitleaks found what looks like a secret ($mode)" \
        "The findings below are redacted. Remove the secret from the change, and" \
        "if it was ever real, revoke it: history is public once pushed." \
        "A fake key in a test fixture needs an allowlist entry that the maintainer" \
        "reviews: open an issue for it, and never edit the project's .gitleaks.toml."
      printf '%s\n' "$out" | sed 's/^/    /' >&2
      exit 1 ;;
    *)
      harness_guard_error "gitleaks failed (exit $rc); the secret scan did NOT run: $out"
      [ "${CI:-}" = "true" ] && exit 1
      exit 0 ;;
  esac
}

main "$@"
