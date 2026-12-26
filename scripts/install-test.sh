#!/usr/bin/env bash
# Tests an installed dispatchyard as a new person meets it (plan task P5-01):
#
#   scripts/install-test.sh
#
# With an empty home folder it runs `dispatchyard up`, connects an agent
# with the command that up printed, looks at the agents, and stops the
# broker. It needs dispatchyard on the PATH, and neither Go nor this
# repository's code.
set -euo pipefail

home="$(mktemp -d /tmp/dy.XXXXXX)" # short, as a socket's path is
broker=""
clean() {
  if [ -n "$broker" ]; then kill "$broker" 2>/dev/null || true; fi
  rm -rf "$home"
}
trap clean EXIT
export HOME="$home" XDG_CONFIG_HOME="$home/.config"
unset DISPATCHYARD_HOME DISPATCHYARD_SOCKET DISPATCHYARD_MODE

fail() {
  echo "install-test: $1" >&2
  cat "$home/out" "$home/err" >&2 2>/dev/null || true
  exit 1
}

dispatchyard version
started=$SECONDS
dispatchyard up >"$home/out" 2>"$home/err" &
broker=$!
until grep -q "Press Ctrl-C" "$home/out"; do
  kill -0 "$broker" 2>/dev/null || fail "dispatchyard up ended"
  [ $((SECONDS - started)) -lt 60 ] || fail "dispatchyard up did not say that it runs within a minute"
  sleep 0.2
done
echo "running after $((SECONDS - started)) s"

# An agent's first words over MCP, then a call of a tool.
answer="$({
  echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"install-test","version":"1"}}}'
  echo '{"jsonrpc":"2.0","method":"notifications/initialized"}'
  echo '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"register","arguments":{"label":"install test"}}}'
  sleep 3
} | dispatchyard mcp 2>>"$home/err")" || fail "dispatchyard mcp failed: $answer"
grep -q '"session_id"' <<<"$answer" || fail "register gave no session: $answer"

agents="$(dispatchyard agents list)" || fail "dispatchyard agents list failed"
[ "$(wc -l <<<"$agents")" -eq 2 ] || fail "agents list does not show the one agent: $agents"

kill -INT "$broker"
wait "$broker" || fail "dispatchyard up did not stop cleanly"
broker=""
grep -q "Dispatchyard stopped." "$home/out" || fail "dispatchyard up did not say that it stopped"
echo "install-test: passed"
