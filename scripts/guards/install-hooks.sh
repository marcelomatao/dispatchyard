#!/usr/bin/env bash
# install-hooks.sh: point this clone's git hooks at the repository's .githooks/.
# Run once per clone (`make hooks` does it). It changes only this clone's
# .git/config, never the global git config, and it is safe to run again.
set -euo pipefail
root="$(git rev-parse --show-toplevel)"
cd "$root"
chmod +x .githooks/* scripts/guards/*.sh 2>/dev/null || true
current="$(git config --local --get core.hooksPath || true)"
if [ "$current" = ".githooks" ]; then
  echo "hooks already installed (core.hooksPath=.githooks)"
else
  git config --local core.hooksPath .githooks
  echo "hooks installed: core.hooksPath=.githooks${current:+ (was $current)}"
fi
