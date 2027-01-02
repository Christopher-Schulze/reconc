#!/usr/bin/env bash
# Runs the GitHub Action script on small repositories, without GitHub.
# Usage: scripts/tests/github-action.sh [RECONC_BINARY]
# Without a binary the current source is built. It is served as a local release,
# so download, checksum, cache, range, run, summary, and outputs are all real.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
lab="$(mktemp -d "${TMPDIR:-/tmp}/reconc-action-test.XXXXXX")"
trap 'rm -rf "${lab:?}"' EXIT
binary="${1:-$lab/built}"
[ -n "${1:-}" ] || (cd "$root" && CGO_ENABLED=0 go build -trimpath -o "$binary" ./cmd/reconc)

case "$(uname -s)" in Darwin) os=darwin ;; *) os=linux ;; esac
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; *) arch=arm64 ;; esac
asset="reconc-1.2.3-$os-$arch"
checksum() { if command -v sha256sum >/dev/null; then sha256sum "$@"; else shasum -a 256 "$@"; fi; }
release="$lab/release/reconc-v1.2.3"
mkdir -p "$release"
cp "$binary" "$release/$asset"
(cd "$release" && checksum "$asset" > SHA256SUMS)

user_home=$HOME
export HOME="$lab/home" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL="$lab/gitconfig"
mkdir -p "$HOME"
git config --global user.name test
git config --global user.email test@example.com
git config --global init.defaultBranch main
git config --global uploadpack.allowAnySHA1InWant true

failures=0
code=0
run=""
problem() {
  printf 'FAIL  %s\n' "$1"
  failures=$((failures + 1))
}

# action DIR [NAME=VALUE ...] runs the action with the given inputs and events
# in an empty home, as on a fresh runner.
action() {
  local directory=$1
  shift
  run="$(mktemp -d "$lab/run.XXXXXX")"
  mkdir "$run/home"
  : > "$run/output"
  : > "$run/summary"
  code=0
  (
    cd "$directory"
    env HOME="$run/home" RUNNER_TEMP="$run" RUNNER_TOOL_CACHE="$lab/tools" GITHUB_OUTPUT="$run/output" \
      GITHUB_STEP_SUMMARY="$run/summary" RECONC_RELEASE_BASE="file://$lab/release" \
      RECONC_ACTION_REF= RECONC_INPUT_VERSION=1.2.3 RECONC_INPUT_BASE= RECONC_INPUT_HEAD= \
      RECONC_INPUT_RUN_TESTS=false RECONC_INPUT_STRICT=false RECONC_INPUT_SUMMARY=true RECONC_INPUT_ATTEST=false \
      RECONC_EVENT_BEFORE= RECONC_EVENT_PR_BASE= RECONC_EVENT_PR_HEAD= RECONC_EVENT_QUEUE_BASE= "$@" \
      bash "$root/scripts/action/run.sh"
  ) > "$run/log" 2>&1 || code=$?
}

# expect NAME CODE DECISION [TEXT ...] checks the last run.
expect() {
  local name=$1 want=$2 decision=$3 text ok=true
  shift 3
  [ "$code" -eq "$want" ] || ok=false
  [ -z "$decision" ] || grep -qx "decision=$decision" "$run/output" || ok=false
  for text in "$@"; do
    if ! grep -Fq -- "$text" "$run/log" "$run/summary" "$run/output"; then
      ok=false
      printf 'missing: %s\n' "$text"
    fi
  done
  if [ "$ok" = true ]; then
    printf 'ok    %s\n' "$name"
  else
    problem "$name (exit $code, want $want $decision)"
    sed 's/^/      /' "$run/log" "$run/summary"
  fi
}

# repository NAME creates a repository with a policy and one base commit.
repository() {
  mkdir -p "$lab/$1/src"
  (
    cd "$lab/$1"
    git init -q
    cat > .reconc.yml <<'POLICY'
rules:
  - id: tests
    kind: require_command_success
    mode: block
    when_paths: ["src/**"]
    commands: ["sh check.sh"]
    message: Run the tests.
  - id: vendor
    kind: deny_write
    mode: block
    paths: ["vendor/**"]
    message: "Do not edit | vendored <code> by hand."
  - id: changelog
    kind: couple_change
    mode: warn
    paths: ["api/**"]
    when_paths: ["CHANGES.md"]
    message: Describe the change.
POLICY
    printf 'test ! -f src/broken\n' > check.sh
    printf 'a\n' > src/a.txt
    "$binary" refresh . > /dev/null
    git add -A
    git add -f .reconc/policy.lock.json
    git commit -qm base
  )
}

# change DIR FILE commits a new line in a file.
change() {
  (
    cd "$1"
    mkdir -p "$(dirname "$2")"
    printf 'x\n' >> "$2"
    git add -- "$2"
    git commit -qm "change $2"
  )
}
commit_of() { git -C "$1" rev-parse "$2"; }

none=0000000000000000000000000000000000000000
repository main
main="$lab/main"
base="$(commit_of "$main" HEAD)"
change "$main" notes.md
action "$main" RECONC_EVENT_BEFORE="$base"
expect "push without a rule in scope passes" 0 pass "Reconc: passed" "violations=0"

change "$main" src/b.txt
action "$main" RECONC_EVENT_BEFORE="$base"
expect "a test rule is named as not checked" 0 unchecked "1 rule not checked here" \
  "not checked here | Run the tests." "::warning file=src/b.txt,title=Reconc%3A tests::" "run-tests: true"
action "$main" RECONC_EVENT_BEFORE="$base" RECONC_INPUT_STRICT=true
expect "strict fails on an unchecked rule" 1 unchecked
action "$main" RECONC_EVENT_BEFORE="$base" RECONC_INPUT_RUN_TESTS=true
expect "run-tests proves the rule" 0 pass "::group::Reconc runs: sh check.sh" "::stop-commands::"
action "$main" RECONC_EVENT_BEFORE="$base" RECONC_INPUT_RUN_TESTS=true RECONC_INPUT_ATTEST=true
expect "attest writes a statement" 0 pass "statement-path=$run"
jq -e --arg commit "$(commit_of "$main" HEAD)" \
  '.subject[0].digest.gitCommit == $commit and .predicate.result == "PASSED" and .predicate.passedTests == ["tests"]' \
  "$(sed -n 's/^statement-path=//p' "$run/output")" > /dev/null || problem "content of the statement"
action "$main" RECONC_EVENT_BEFORE="$none"
expect "a new branch judges its last commit" 0 unchecked "file=src/b.txt"
action "$main" RECONC_INPUT_BASE="$base" RECONC_INPUT_SUMMARY=false
expect "an explicit base" 0 unchecked
[ ! -s "$run/summary" ] || problem "summary: false wrote a summary"

change "$main" src/broken
action "$main" RECONC_EVENT_BEFORE="$base" RECONC_INPUT_RUN_TESTS=true
expect "a failing test blocks" 1 block "command failed" "violations=1" "The required command failed."
change "$main" vendor/lib.txt
change "$main" api/a.txt
action "$main" RECONC_EVENT_BEFORE="$base"
expect "a forbidden edit blocks" 1 block "blocked by 1 rule, 1 rule with a warning, 1 rule not checked here" \
  "&lt;code&gt;" "&#124;" "::error file=vendor/lib.txt"

repository warn
change "$lab/warn" api/a.txt
action "$lab/warn"
expect "a warning passes" 0 warn "Reconc: passed, 1 rule with a warning" "violations=1"
action "$lab/warn" RECONC_INPUT_STRICT=true
expect "strict fails on a warning" 1 warn

# A composite rule that only lacks what the session knows is not checked here.
repository composite
composite="$lab/composite"
cat > "$composite/.reconc.yml" <<'POLICY'
rules:
  - id: either
    kind: any_of
    mode: block
    when_paths: ["src/**"]
    checks:
      - {kind: require_command_success, commands: ["sh check.sh"]}
      - {kind: require_evidence, file: report.txt, must_exist: true}
    message: Test it or write a report.
  - id: both
    kind: all_of
    mode: block
    when_paths: ["src/**"]
    checks:
      - {kind: require_command_success, commands: ["sh check.sh"]}
      - {kind: require_claim, claims: [reviewed]}
    message: Test it and have it reviewed.
  - id: report
    kind: all_of
    mode: block
    when_paths: ["api/**"]
    checks:
      - {kind: require_claim, claims: [reviewed]}
      - {kind: require_evidence, file: report.txt, must_exist: true}
    message: Write a report.
POLICY
(cd "$composite" && "$binary" refresh . > /dev/null && git add -A && git add -f .reconc/policy.lock.json && git commit -qm policy)
policy_commit="$(commit_of "$composite" HEAD)"
change "$composite" src/b.txt
action "$composite" RECONC_EVENT_BEFORE="$policy_commit"
expect "composite rules are named as not checked" 0 unchecked "2 rules not checked here"
action "$composite" RECONC_EVENT_BEFORE="$policy_commit" RECONC_INPUT_RUN_TESTS=true
expect "run-tests answers what it can of them" 0 unchecked "1 rule not checked here" "::group::Reconc runs: sh check.sh"
change "$composite" api/a.txt
action "$composite" RECONC_EVENT_BEFORE="$policy_commit"
expect "a composite rule that a file breaks blocks" 1 block "blocked by 1 rule, 2 rules not checked here"

repository first
action "$lab/first" RECONC_EVENT_BEFORE="$none"
expect "the first commit" 0 unchecked

# A pull request from a fork: main moved on, GitHub checks out the merge.
repository hub
hub="$lab/hub"
old="$(commit_of "$hub" HEAD)"
git clone -q "file://$hub" "$lab/fork"
change "$lab/fork" src/fork.txt
change "$hub" vendor/later.txt
(
  cd "$hub"
  git checkout -q -b merged
  git fetch -q "$lab/fork" main
  git merge -q --no-edit FETCH_HEAD
  git update-ref refs/pull/1/merge HEAD
  git checkout -q main
)
git clone -q --depth 1 "file://$hub" "$lab/pull"
(
  cd "$lab/pull"
  git fetch -q --depth 1 origin refs/pull/1/merge
  git checkout -q FETCH_HEAD
)
action "$lab/pull" RECONC_EVENT_PR_BASE="$old" RECONC_EVENT_PR_HEAD="$(commit_of "$lab/fork" HEAD)"
expect "a shallow pull request sees only its own change" 0 unchecked "file=src/fork.txt"
git clone -q --depth 1 "file://$lab/fork" "$lab/branch"
action "$lab/branch" RECONC_EVENT_PR_BASE="$old" RECONC_EVENT_PR_HEAD="$(commit_of "$lab/branch" HEAD)"
expect "a shallow pull request branch" 0 unchecked "file=src/fork.txt"
change "$hub" notes.md
git clone -q --depth 1 "file://$hub" "$lab/push"
action "$lab/push" RECONC_EVENT_BEFORE="$old"
expect "a shallow push of several commits" 1 block "vendor/later.txt"

# The branch itself merged main last, and an earlier commit of it breaks a rule.
repository own
own="$lab/own"
(cd "$own" && git checkout -q -b feature)
change "$own" vendor/evil.txt
(cd "$own" && git checkout -q main)
change "$own" notes.md
(cd "$own" && git checkout -q feature && git merge -q --no-edit main)
action "$own" RECONC_EVENT_PR_BASE="$(commit_of "$own" main)" RECONC_EVENT_PR_HEAD="$(commit_of "$own" HEAD)"
expect "a branch that merged its base is judged as a whole" 1 block "file=vendor/evil.txt"
action "$own" RECONC_EVENT_QUEUE_BASE="$(commit_of "$own" main)"
expect "a queued merge is judged against its base" 1 block "file=vendor/evil.txt"

# Two spellings of one test that fails only the first time.
repository twice
twice="$lab/twice"
(
  cd "$twice"
  sed -i.bak 's/commands: .*/commands: ["sh check.sh", "sh .\/check.sh"]/' .reconc.yml
  rm .reconc.yml.bak
  printf 'test -f "$HOME/seen" || { : > "$HOME/seen"; exit 1; }\n' > check.sh
  "$binary" refresh . > /dev/null
  git add -A
  git commit -qm spellings
)
change "$twice" src/b.txt
action "$twice" RECONC_INPUT_RUN_TESTS=true
expect "a failed test is not run again" 1 block "The required command failed."
(
  cd "$twice"
  sed -i.bak 's/commands: .*/commands: ["absent-runner", "sh check.sh"]/' .reconc.yml
  rm .reconc.yml.bak
  printf 'true\n' > check.sh
  "$binary" refresh . > /dev/null
  git add -A
  git commit -qm runner
)
change "$twice" src/c.txt
action "$twice" RECONC_INPUT_RUN_TESTS=true
expect "another spelling helps if the first cannot start" 0 pass

# One old failure, one new failure and one unstable test.
goshop() {
  mkdir -p "$lab/$1"
  (
    cd "$lab/$1"
    git init -q
    cat > .reconc.yml <<'POLICY'
rules:
  - id: tests
    kind: require_command_success
    mode: block
    when_paths: ["**/*.go"]
    commands: ["go test ./..."]
    message: Run the tests.
POLICY
    printf 'module m.test/shop\n\ngo 1.27\n' > go.mod
    printf 'package shop\n\nfunc Cost() int { return 95 }\n' > shop.go
    cat > shop_test.go <<'GO'
package shop

import (
	"testing"
	"time"
)

func TestOld(t *testing.T) { t.Error("missing | service [x](http://evil.test) @all `code` \x1b[31m") }
func TestCost(t *testing.T) {
	if Cost() != 95 {
		t.Error("wrong price")
	}
}
func TestClock(t *testing.T) { t.Error(time.Now().UnixNano()) }
GO
    "$binary" refresh . > /dev/null
    git add -A
    git add -f .reconc/policy.lock.json
    git commit -qm base
    printf 'package shop\n\nfunc Cost() int { return 85 }\n' > shop.go
    git commit -qam change
  )
}
export GOCACHE GOMODCACHE
GOCACHE="$(HOME="$user_home" go env GOCACHE)"
GOMODCACHE="$(HOME="$user_home" go env GOMODCACHE)"
goshop shop
shop="$lab/shop"
action "$shop" RECONC_INPUT_RUN_TESTS=true
expect "old, new and unstable failures are told apart" 1 block \
  "| <code>m.test/shop::TestCost</code> | **new**, passed before | enters Cost shop.go:3 |" \
  "| <code>m.test/shop::TestOld</code> | failed before too, same message | no entry seen in 1 changed functions |" \
  "| <code>m.test/shop::TestClock</code> | cannot tell: diagnostic varies across runs |" "failures-path=$run"
grep -Eq '\[x\]|http://|@all|`' "$run/summary" && problem "active Markdown in the summary"
grep -q "$(printf '\033')" "$run/summary" && problem "control characters in the summary"
jq -e '.[0].tests | length == 3' "$(sed -n 's/^failures-path=//p' "$run/output")" > /dev/null || problem "content of the comparison"

# What the description says about the failing tests. The text is data: nothing of it is run,
# printed or read as a workflow command.
event="$lab/event.json"
pull() {
  jq -n --arg title "$1" --rawfile body "$2" '{pull_request: {title: $title, body: $body}}' > "$event"
  action "$shop" RECONC_INPUT_RUN_TESTS=true GITHUB_EVENT_PATH="$event" RECONC_EVENT_PR_BASE="$(commit_of "$shop" HEAD^)" RECONC_EVENT_PR_HEAD="$(commit_of "$shop" HEAD)"
}
description() { jq -r '.[0].description.result // "none"' "$(sed -n 's/^failures-path=//p' "$run/output")"; }
printf 'The failing test `TestCost` was already failing before this change.\n' > "$lab/body"
pull "Lower the price" "$lab/body"
expect "a reason that does not hold" 1 block "The description says: failed before." "TestCost: passed before. That does not hold."
[ "$(description)" = does_not_hold ] || problem "result of a wrong reason: $(description)"
printf 'The failing test `TestOld` was already failing before this change.\n' > "$lab/body"
pull "Lower the price" "$lab/body"
expect "a reason that holds" 1 block "TestOld failed before too, with the same message. That holds."
printf 'Lowers the price.\n' > "$lab/body"
pull "Lower the price" "$lab/body"
expect "a description without a reason" 1 block "**new**, passed before"
[ "$(description)" = none ] || problem "a line without a reason"
{
  printf 'The failing test `TestCost` was already failing before this change.\n\n'
  printf '$(touch %s/ran) `touch %s/ran`\n::error::fromthebody\n::set-output name=decision::pass\n\033[31m\001\n' "$lab" "$lab"
  head -c 1048576 /dev/zero | tr '\0' 'x'
} > "$lab/body"
pull '$(touch '"$lab"'/ran)' "$lab/body"
expect "a hostile description" 1 block "That does not hold."
[ ! -e "$lab/ran" ] || problem "the description was run"
grep -q 'fromthebody\|set-output\|xxxxxxxx' "$run/log" "$run/summary" "$run/output" && problem "the description was printed"
printf '{"pull_request": {"title": "x", "body": null}}' > "$event"
action "$shop" RECONC_INPUT_RUN_TESTS=true GITHUB_EVENT_PATH="$event" RECONC_EVENT_PR_BASE="$(commit_of "$shop" HEAD^)" RECONC_EVENT_PR_HEAD="$(commit_of "$shop" HEAD)"
expect "a pull request without a description" 1 block "**new**, passed before"
git clone -q --depth 1 "file://$shop" "$lab/shallow"
action "$lab/shallow" RECONC_INPUT_RUN_TESTS=true RECONC_EVENT_BEFORE="$(commit_of "$shop" HEAD^)"
expect "a shallow push gets the same table" 1 block "**new**, passed before" "failed before too"
(cd "$shop" && { printf '// Package shop has tests.\n'; cat shop_test.go; } > moved && mv moved shop_test.go && git commit -qam moved)
action "$shop" RECONC_INPUT_RUN_TESTS=true
expect "an old failure on another line" 1 block "| <code>m.test/shop::TestOld</code> | same failure, 1 line moved |"
action "$shop" RECONC_INPUT_RUN_TESTS=true RECONC_INPUT_FAILURE_MINUTES=0
expect "the comparison can be turned off" 1 block
grep -q 'Failing tests of' "$run/summary" && problem "a comparison without time"
action "$shop" RECONC_INPUT_RUN_TESTS=true RECONC_INPUT_FAILURE_MINUTES=x
expect "a wrong number of minutes" 1 "" "must be a number of minutes"
(cd "$shop" && printf 'package shop\n\nfunc Cost() int { return "x" }\n' > shop.go && git commit -qam broken)
action "$shop" RECONC_INPUT_RUN_TESTS=true
expect "code that does not build gives a reason" 1 block "Could not compare: m.test/shop: build failed."
action "$main" RECONC_EVENT_BEFORE="$base" RECONC_INPUT_RUN_TESTS=true RECONC_INPUT_SUMMARY=true
expect "a runner without test names gives one line" 1 block "Could not compare: no test identified."
git -C "$main" checkout -q "$base"
change "$main" src/fine.txt
action "$main" RECONC_INPUT_RUN_TESTS=true
expect "without a failure nothing is compared" 0 pass "failures-path="
grep -q 'compare' "$run/summary" "$run/log" && problem "a comparison without a failure"
git -C "$main" checkout -q main

action "$main" RECONC_INPUT_BASE="$base" RECONC_INPUT_HEAD="$base" RECONC_INPUT_RUN_TESTS=true
expect "run-tests needs the judged commit" 1 "" "Check out head"

repository bare
(cd "$lab/bare" && git rm -q .reconc/policy.lock.json && git commit -qm none)
action "$lab/bare"
expect "a missing lockfile" 1 "" "reconc refresh"
action "$main" RECONC_INPUT_STRICT=maybe
expect "a wrong input" 1 "" "input strict must be true or false"
action "$main" RECONC_INPUT_BASE='--output=x'
expect "a base that looks like a flag" 1 "" "is no commit"
[ ! -e "$main/x" ] || problem "the base was read as a flag"
action "$main" RECONC_INPUT_VERSION='1.2.3;id'
expect "a wrong version" 1 "" "is no Reconc version"
action "$main" RECONC_INPUT_VERSION=9.9.9
expect "an unknown version" 1 "" "Reconc 9.9.9 has no release"
action "$main" RECONC_INPUT_VERSION= RECONC_ACTION_REF=reconc-v1.2.3 RECONC_INPUT_BASE="$base"
expect "the version of the used ref" 1 block

changed="$lab/changed/reconc-v1.2.3"
mkdir -p "$changed"
cp "$release/$asset" "$release/SHA256SUMS" "$changed"
printf 'x' >> "$changed/$asset"
action "$main" RUNNER_TOOL_CACHE="$lab/none" RECONC_RELEASE_BASE="file://$lab/changed"
expect "a changed binary" 1 "" "checksum" "nothing was run"
head -c 1000 "$binary" > "$changed/$asset"
action "$main" RUNNER_TOOL_CACHE="$lab/none" RECONC_RELEASE_BASE="file://$lab/changed"
expect "a truncated binary" 1 "" "checksum"
: > "$changed/SHA256SUMS"
action "$main" RUNNER_TOOL_CACHE="$lab/none" RECONC_RELEASE_BASE="file://$lab/changed"
expect "a checksum file without the asset" 1 "" "no single entry"
action "$lab/warn" RECONC_RELEASE_BASE="file://$lab/absent"
expect "a warm cache needs no download" 0 warn
printf 'x' >> "$lab/tools/reconc/1.2.3/$arch/reconc"
action "$lab/warn"
expect "a damaged cache is replaced" 0 warn

[ "$failures" -eq 0 ] || { printf '%s case(s) failed\n' "$failures"; exit 1; }
printf 'all cases passed\n'
