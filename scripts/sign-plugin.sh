#!/usr/bin/env bash
# Signs one plugin program that a release builds, with the manifest that
# ships beside it (plan item B4). GoReleaser runs it after building each
# plugin, from the repository's root:
#
#   scripts/sign-plugin.sh PROGRAM MANIFEST OS ARCH
#
# It writes dist/plugin-sigs/OS_ARCH/NAME.sig, which the plugins archive
# carries beside the program as NAME.sig. The private key is the file that
# PLUGIN_SIGNING_KEY_FILE names. Without it the plugin is left unsigned and
# the archive step then fails, unless DISPATCHYARD_SKIP_PLUGIN_SIGNING is set,
# as it is for a build that makes no archive (the reproduce job).
set -euo pipefail

if [ "$#" -ne 4 ]; then
  echo "usage: scripts/sign-plugin.sh PROGRAM MANIFEST OS ARCH" >&2
  exit 2
fi
program="$1" manifest="$2" os="$3" arch="$4"
name="$(basename "$program")"

if [ -n "${DISPATCHYARD_SKIP_PLUGIN_SIGNING:-}" ]; then
  exit 0
fi
if [ -z "${PLUGIN_SIGNING_KEY_FILE:-}" ]; then
  echo "sign-plugin.sh: PLUGIN_SIGNING_KEY_FILE is not set, so $name cannot be signed" >&2
  exit 1
fi

out="dist/plugin-sigs/${os}_${arch}"
mkdir -p "$out"
# The signer runs here, so it is built for this machine, not the target.
env -u GOOS -u GOARCH -u GOARM -u GOAMD64 go run ./cmd/dispatchyard plugins sign \
  --key "$PLUGIN_SIGNING_KEY_FILE" --manifest "$manifest" --out "$out/$name.sig" "$program" >&2
