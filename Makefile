# Installed by the open-source harness (oss-skills). Each test target runs one
# layer through scripts/guards/test-layers.sh, so the commands live in one place:
# harness.conf.

.PHONY: hooks check test test-static test-unit test-integration test-e2e

hooks:            ## install the git hooks for this clone
	@scripts/guards/install-hooks.sh

check:            ## every layer, in order, on the files on disk
	@scripts/guards/test-layers.sh --worktree

test: check

test-static:
	@scripts/guards/test-layers.sh --worktree --layer static
test-unit:
	@scripts/guards/test-layers.sh --worktree --layer unit
test-integration:
	@scripts/guards/test-layers.sh --worktree --layer integration
test-e2e:
	@scripts/guards/test-layers.sh --worktree --layer e2e
