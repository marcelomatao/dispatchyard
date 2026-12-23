#!/usr/bin/env bash
# run-tests.sh: proves each guard catches the failure it claims to catch, and
# lets the good case through. A guard without a test here is not trusted.
# Needs git and go. Runs in throwaway repositories under $TMPDIR.
set -uo pipefail

HERE="$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")" && pwd)"
GUARDS="$(cd "$HERE/.." && pwd)"
# The hooks sit beside the guards in the harness source (oss/githooks) and at the
# repository root in an installed project (.githooks).
if [ -d "$GUARDS/../githooks" ]; then HOOKS="$(cd "$GUARDS/../githooks" && pwd)"
else HOOKS="$(cd "$GUARDS/../../.githooks" && pwd)"; fi
pass=0; fail=0
ok()  { pass=$((pass+1)); printf '  ok    %s\n' "$1"; }
bad() { fail=$((fail+1)); printf '  FAIL  %s\n' "$1"; [ -n "${2:-}" ] && sed 's/^/        /' <<< "$2" | tail -15; }

# expect <name> <want: pass|refuse> <command...>; also checks an optional text in the output via $EXPECT_TEXT.
expect() {
  local name="$1" want="$2" out rc
  shift 2
  out="$("$@" 2>&1)"; rc=$?
  if { [ "$want" = pass ] && [ $rc -eq 0 ]; } || { [ "$want" = refuse ] && [ $rc -ne 0 ]; }; then
    if [ -n "${EXPECT_TEXT:-}" ] && ! grep -qF -- "$EXPECT_TEXT" <<< "$out"; then
      bad "$name (missing text: $EXPECT_TEXT)" "$out"
    else
      ok "$name"
    fi
  else
    bad "$name (wanted $want, exit $rc)" "$out"
  fi
  EXPECT_TEXT=""
}

TMP="$(mktemp -d "${TMPDIR:-/tmp}/harness-tests.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

# A fresh project with the kit installed and a test config whose static layer
# skips the linters (the guards are under test here, not golangci-lint).
new_repo() {
  local d="$TMP/$1"
  mkdir -p "$d/scripts" && cd "$d" || exit 1
  git init -q -b main
  cp -r "$GUARDS" scripts/guards && rm -rf scripts/guards/tests
  cp -r "$HOOKS" .githooks
  cat > harness.conf <<'CONF'
HARNESS_SIZE_TARGET=200
HARNESS_TEST_GLOBS=( '*_test.go' '*/testdata/*' 'testdata/*' 'test/*' )
HARNESS_IGNORED_GLOBS=( '*.md' 'docs/*' 'scripts/guards/*' '.githooks/*' 'harness.conf' 'go.sum' )
HARNESS_SOURCE_GLOBS=( '*.go' )
HARNESS_LAYERS=( static unit integration e2e )
HARNESS_OMITTED_LAYERS=( 'integration: none yet' 'e2e: none yet' )
harness_has_code() { [ -f go.mod ]; }
layer_static() { [ -z "$(gofmt -l .)" ] && go vet -tags=integration,e2e ./...; }
layer_unit() { go test -count=1 -short ./...; }
layer_integration() { go test -count=1 -tags=integration ./...; }
layer_e2e() { go test -count=1 -tags=e2e ./...; }
git_ls_tests() { find . -name '*_test.go'; }
layer_has_tests_static() { harness_has_code; }
layer_has_tests_unit() { git_ls_tests | grep -q .; }
layer_has_tests_integration() { git_ls_tests | xargs -r grep -lE '^//go:build .*\bintegration\b' | grep -q .; }
layer_has_tests_e2e() { git_ls_tests | xargs -r grep -lE '^//go:build .*\be2e\b' | grep -q .; }
CONF
  scripts/guards/install-hooks.sh >/dev/null
  git add -A && git commit -q -m "chore: install the harness" -m "Tests-omitted: tooling only"
}
lines() { local i; for i in $(seq 1 "$1"); do echo "var _ = $i"; done; }
commit() { git add -A && git commit -q "$@"; }

echo "check-commit.sh (commit-msg hook)"
new_repo commits
mkdir -p lease
printf 'package lease\n\nfunc Ok() bool { return true }\n' > lease/lease.go
printf 'package lease\n\nimport "testing"\n\nfunc TestOk(t *testing.T) {\n\tif !Ok() {\n\t\tt.Fatal("not ok")\n\t}\n}\n' > lease/lease_test.go
expect "code with its test is accepted" pass commit -m "lease: add Ok"

EXPECT_TEXT="limit is 72"
expect "a subject over 72 characters is refused" refuse commit --allow-empty -m "$(printf 'x%.0s' $(seq 1 80))"

printf 'package lease\n\nfunc Two() int { return 2 }\n' > lease/two.go
EXPECT_TEXT="no test change in the same package"
expect "code without a test change is refused" refuse commit -m "lease: add Two"
expect "Tests-omitted trailer lets it through" pass commit -m "lease: add Two" -m "Tests-omitted: covered by a later commit"

{ echo "package lease"; lines 250; } > lease/big.go
printf 'package lease\n\nimport "testing"\n\nfunc TestBig(t *testing.T) {}\n' > lease/big_test.go
EXPECT_TEXT="the target is 200"
expect "251 lines of code is refused" refuse commit -m "lease: big change"
expect "Large-commit trailer lets it through" pass commit -m "lease: big change" -m "Large-commit: generated table, cannot split"

mkdir -p board
printf 'package board\n\nfunc B() {}\n' > board/board.go
{ echo "package board"; echo 'import "testing"'; for i in $(seq 1 300); do echo "func TestN$i(t *testing.T) {}"; done; } > board/board_test.go
expect "300 lines of tests do not count toward the size" pass commit -m "board: add B with many tests"

mkdir -p docs && { for i in $(seq 1 500); do echo "line $i"; done; } > docs/guide.md
expect "500 lines of docs do not count either" pass commit -m "docs: add the guide"

git rm -q lease/two.go
expect "deleting code needs no new test" pass commit -m "lease: drop Two"

mkdir -p store/testdata && echo '{}' > store/testdata/a.json && printf 'package store\n\nfunc S() {}\n' > store/store.go
expect "a testdata change counts as a test change for its package" pass commit -m "store: add S with fixture"

echo "check-commit.sh --range (CI)"
base="$(git rev-list --max-parents=0 HEAD)"
expect "a clean range passes" pass scripts/guards/check-commit.sh --range "$base" HEAD
printf 'package board\n\nfunc C() {}\n' > board/c.go
git add -A && git commit -q --no-verify -m "board: add C"
EXPECT_TEXT="no test change in the same package"
expect "a commit made with --no-verify is caught in the range" refuse scripts/guards/check-commit.sh --range "$base" HEAD

echo "test-layers.sh"
new_repo layers
expect "no code yet: nothing to test, passes" pass scripts/guards/test-layers.sh
cat > go.mod <<'MOD'
module example.com/x

go 1.22
MOD
mkdir -p a
printf 'package a\n\nfunc Add(x, y int) int { return x + y }\n' > a/a.go
printf 'package a\n\nimport "testing"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 4 {\n\t\tt.Fatal("wrong")\n\t}\n}\n' > a/a_test.go
commit -m "a: add Add"
EXPECT_TEXT="layer 'unit' is red"
expect "a failing unit test makes the run red" refuse scripts/guards/test-layers.sh
sed -i 's/!= 4/!= 3/' a/a_test.go && commit -m "a: fix the test"
EXPECT_TEXT="omitted: none yet"
expect "green unit layer with integration and e2e listed as omitted passes" pass scripts/guards/test-layers.sh
EXPECT_TEXT="already passed"
expect "the same tree is answered from the cache" pass scripts/guards/test-layers.sh

echo 'package a' > a/untracked_broken.go; echo 'func ( {' >> a/untracked_broken.go
expect "uncommitted files on disk do not change the result" pass scripts/guards/test-layers.sh --no-cache
rm a/untracked_broken.go

# A probe like `find | grep -q .` stops reading at the first match; with more
# names than a pipe holds, find then dies of SIGPIPE, and under pipefail the
# probe reported "no tests" for a project that has thousands of them.
mkdir -p a/testdata/many
for i in $(seq 1 3000); do : > "a/testdata/many/a_long_enough_name_to_fill_the_pipe_buffer_$i"_test.go; done
commit -m "a: add many test files"
expect "a has-tests probe that stops reading early still finds the tests" pass scripts/guards/test-layers.sh --layer unit
git rm -rqf a/testdata && commit -m "a: drop the many test files"

sed -i "s/^HARNESS_OMITTED_LAYERS=.*/HARNESS_OMITTED_LAYERS=( 'e2e: none yet' )/" harness.conf
commit -m "chore: stop omitting integration" -m "Tests-omitted: config only"
EXPECT_TEXT="layer 'integration' has no tests"
expect "a layer with no tests that is not listed as omitted fails" refuse scripts/guards/test-layers.sh

printf '//go:build integration\n\npackage a\n\nimport "testing"\n\nfunc TestIntegrationAdd(t *testing.T) {}\n' > a/a_integration_test.go
printf '//go:build e2e\n\npackage a\n\nimport "testing"\n\nfunc TestE2E(t *testing.T) {}\n' > a/a_e2e_test.go
commit -m "a: add integration and e2e tests"
EXPECT_TEXT="still lists it as omitted"
expect "a layer listed as omitted but with tests fails" refuse scripts/guards/test-layers.sh
sed -i "s/^HARNESS_OMITTED_LAYERS=.*/HARNESS_OMITTED_LAYERS=()/" harness.conf
commit -m "chore: no layer omitted" -m "Tests-omitted: config only"
EXPECT_TEXT="e2e"
expect "all four layers green passes" pass scripts/guards/test-layers.sh
expect "--layer runs one layer" pass scripts/guards/test-layers.sh --worktree --layer unit

echo "pre-push hook"
git init -q --bare "$TMP/remote.git" && git remote add origin "$TMP/remote.git"
expect "a green branch is pushed" pass git push -q origin main
sed -i 's/!= 3/!= 5/' a/a_test.go && commit -m "a: break the test"
EXPECT_TEXT="layer 'unit' is red"
expect "a red tip is refused at the push" refuse git push -q origin main
EXPECT_TEXT="HARNESS_ALLOW_RED_PUSH"
HARNESS_ALLOW_RED_PUSH=1 expect "HARNESS_ALLOW_RED_PUSH=1 lets one push through, loudly" pass git push -q origin main
sed -i 's/!= 5/!= 3/' a/a_test.go && commit -m "a: fix the test again"
printf 'package a\n\nfunc Sub() {}\n' > a/sub.go && git add -A && git commit -q --no-verify -m "a: add Sub"
EXPECT_TEXT="no test change in the same package"
expect "a --no-verify commit is refused at the push" refuse git push -q origin main
git reset -q --hard HEAD~1   # drop "a: add Sub": main is green again
git checkout -q -b feature
printf 'package a\n\nfunc Two() int { return 2 }\n' > a/two.go
printf 'package a\n\nimport "testing"\n\nfunc TestTwo(t *testing.T) {\n\tif Two() != 2 {\n\t\tt.Fatal()\n\t}\n}\n' > a/two_test.go
commit -m "a: add Two"
expect "a branch is pushed" pass git push -q origin feature
# main moves on, as a pull request merged on GitHub moves it, with a commit
# the hook would refuse on its own.
git checkout -q main
printf 'package a\n\nfunc Three() {}\n' > a/three.go && git add -A && git commit -q --no-verify -m "a: add Three"
git push -q --no-verify origin main
git checkout -q feature && git merge -q --no-edit main
expect "main merged into a branch is pushed: main's commits were checked where they were published" pass git push -q origin feature
printf 'package a\n\nfunc Four() {}\n' > a/four.go && git add -A && git commit -q --no-verify -m "a: add Four"
EXPECT_TEXT="no test change in the same package"
expect "a --no-verify commit after a merge is still refused" refuse git push -q origin feature

echo "secret-scan.sh (pre-commit hook, pre-push, CI)"
new_repo secrets
# A token in the shape of a GitHub personal access token, made at run time so
# no secret-shaped string sits in this file; it was never a real token.
token="ghp_$(LC_ALL=C tr -dc 'A-Za-z0-9' < /dev/urandom | head -c 36)"
nogl="$TMP/nogitleaks" && mkdir -p "$nogl"
for t in git bash sed grep cat head printf mkdir dirname; do ln -sf "$(command -v "$t")" "$nogl/$t"; done
printf 'url = "https://example.invalid"\n' > clean.toml
EXPECT_TEXT="secret scan did NOT run"
PATH="$nogl" expect "without gitleaks the guard says so and lets the commit through" pass \
  scripts/guards/secret-scan.sh --staged
EXPECT_TEXT="no secret scan ran"
CI=true PATH="$nogl" expect "without gitleaks under CI=true the guard fails" refuse \
  scripts/guards/secret-scan.sh --all
if command -v gitleaks >/dev/null; then
  expect "a commit with no secret is accepted" pass commit -m "config: add the address"
  printf 'token = "%s"\n' "$token" > leak.toml
  EXPECT_TEXT="gitleaks found what looks like a secret"
  expect "a commit with a token in it is refused" refuse commit -m "config: add the token"
  out="$(scripts/guards/secret-scan.sh --staged 2>&1)"
  if grep -qF "$token" <<< "$out"; then bad "the finding names no secret" "$out"; else ok "the finding names no secret"; fi
  git commit -q --no-verify -m "config: add the token"
  EXPECT_TEXT="gitleaks found what looks like a secret"
  expect "a token committed with --no-verify is caught by the history scan" refuse \
    scripts/guards/secret-scan.sh --all
  git init -q --bare "$TMP/secrets-remote.git" && git remote add origin "$TMP/secrets-remote.git"
  EXPECT_TEXT="gitleaks found what looks like a secret"
  HARNESS_ALLOW_RED_PUSH=1 expect "and refused at the push" refuse git push -q origin main
  mkdir -p fixtures && git mv leak.toml fixtures/leak.toml
  git commit -q --no-verify -m "config: move the token to fixtures"
  expect "a token moved away is still caught in the history" refuse scripts/guards/secret-scan.sh --all

  new_repo secrets-allowed
  mkdir -p fixtures && printf 'token = "%s"\n' "$token" > fixtures/leak.toml
  printf "[extend]\nuseDefault = true\n\n[[allowlists]]\npaths = [ '''^fixtures/''' ]\n" > .gitleaks.toml
  expect "a path the project's .gitleaks.toml allows is accepted" pass commit -m "fixtures: add a fake token"
  expect "and passes the history scan" pass scripts/guards/secret-scan.sh --all
else
  echo "  skip  gitleaks is not installed: the scans themselves were not tested"
fi

echo
echo "passed $pass, failed $fail"
[ "$fail" -eq 0 ]
