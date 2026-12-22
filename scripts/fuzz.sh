#!/usr/bin/env bash
# fuzz.sh: fuzz every Fuzz target in the Go module for a bounded time each.
#
#   scripts/fuzz.sh [fuzztime]    run from the module root; fuzztime is any
#                                 go test -fuzztime value (30s, 10m, 500x);
#                                 the default is 30s
#
# The targets are found with `go test -list`, so a new Fuzz function is fuzzed
# with no change here. Go fuzzes one target per run, so each runs on its own.
# Every target runs even after one fails. The exit status is 1 when any failed
# or a package could not be listed, and the failing inputs Go wrote under
# testdata/fuzz/ are printed, so a CI log keeps them.
#
# Targets behind the integration build tag run too. The Postgres one needs
# DISPATCHYARD_TEST_POSTGRES_DSN; without it, it skips, or fails when CI=true.
set -uo pipefail

fuzztime="${1:-30s}"
tags=-tags=integration
ran=0
failed=()

pkgs="$(go list "$tags" -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./...)" || exit 1
marker="$(mktemp)" || exit 1
trap 'rm -f "$marker"' EXIT

for pkg in $pkgs; do
  if ! listed="$(go test "$tags" -run '^$' -list '^Fuzz' "$pkg")"; then
    printf '%s\n' "$listed"
    failed+=("$pkg (could not list its tests)")
    continue
  fi
  dir="$(go list "$tags" -f '{{.Dir}}' "$pkg")" || { failed+=("$pkg (no directory)"); continue; }
  for name in $(printf '%s\n' "$listed" | grep -E '^Fuzz[A-Za-z0-9_]*$'); do
    echo "── fuzz: $pkg $name for $fuzztime ──"
    ran=$((ran + 1))
    touch "$marker"
    if ! go test "$tags" -run '^$' -fuzz "^${name}\$" -fuzztime "$fuzztime" "$pkg"; then
      failed+=("$pkg $name")
      if [ -d "$dir/testdata/fuzz/$name" ]; then
        find "$dir/testdata/fuzz/$name" -type f -newer "$marker" | while read -r input; do
          echo "failing input $input:"
          cat "$input"
        done
      fi
    fi
  done
done

echo "── fuzz: $ran targets for $fuzztime each, ${#failed[@]} failed ──"
for f in "${failed[@]+"${failed[@]}"}"; do echo "  FAILED: $f"; done
[ "${#failed[@]}" -eq 0 ]
