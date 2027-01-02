#!/usr/bin/env bash

set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/reconc-release-trust.XXXXXX")
trap 'rm -rf "$tmp"' EXIT INT HUP TERM
receipt_home="$tmp/reconc-home"
export RECONC_HOME="$receipt_home"
# An exported Claude Code directory would lead out of the temporary homes.
unset CLAUDE_CONFIG_DIR

fail() {
  printf 'release-trust: %s\n' "$1" >&2
  exit 1
}

sha256_file() {
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    sha256sum "$1" | awk '{print $1}'
  fi
}

expect_failure() {
  if "$@" >/dev/null 2>&1; then
    fail "command unexpectedly succeeded: $*"
  fi
}

# expect_failure only proves that something went wrong. Where the reason is the
# point of the check, assert the reason too, so a scenario cannot pass because
# an unrelated earlier check happened to fail first.
expect_failure_reason() {
  reason="$1"
  shift
  output=$("$@" 2>&1) && fail "command unexpectedly succeeded: $*"
  case "$output" in
    *"$reason"*) ;;
    *) fail "expected failure mentioning '$reason', got: $output" ;;
  esac
}

require_text() {
  file="$1"
  value="$2"
  grep -Fq -- "$value" "$file" || fail "$file is missing required release-trust text: $value"
}

verify_shell_syntax() {
  local script shebang
  while IFS= read -r script; do
    IFS= read -r shebang < "$root/$script" || true
    case "$shebang" in
      '#!/bin/bash'|'#!/usr/bin/env bash')
        bash -n "$root/$script" || return 1
        ;;
      '#!/bin/sh'|'#!/usr/bin/env sh')
        sh -n "$root/$script" || return 1
        ;;
    esac
  done < <(git -C "$root" grep -Il '^#!' -- .)
}

verify_shell_syntax || fail "tracked shell-script syntax check failed"

action_refs() {
  sed -nE 's/^[[:space:]]*(-[[:space:]]+)?uses:[[:space:]]+([^[:space:]#]+).*/\2/p' "$1"
}

verify_action_pins() {
  local workflow="$1"
  local ref action revision
  local found=false
  while IFS= read -r ref; do
    [ -n "$ref" ] || continue
    found=true
    case "$ref" in
      ./*) continue ;;
    esac
    action="${ref%@*}"
    revision="${ref##*@}"
    if [ "$action" = "$ref" ]; then
      printf '%s\n' "$workflow contains an action without a revision: $ref" >&2
      return 1
    fi
    case "$action" in
      actions/cache|actions/cache/restore|actions/cache/save|actions/checkout|actions/setup-go|actions/setup-node|actions/setup-python|actions/attest-build-provenance|github/codeql-action/init|github/codeql-action/analyze) ;;
      *)
        printf '%s\n' "$workflow uses an action outside the allowlist: $action" >&2
        return 1
        ;;
    esac
    if [[ ! "$revision" =~ ^[0-9a-f]{40}$ ]]; then
      printf '%s\n' "$workflow action $action is not pinned to a full commit SHA: $revision" >&2
      return 1
    fi
  done < <(action_refs "$workflow")
  if [ "$found" != true ]; then
    printf '%s\n' "$workflow contains no actions" >&2
    return 1
  fi
}

require_action() {
  local workflow="$1"
  local action="$2"
  action_refs "$workflow" | grep -Eq "^${action}@[0-9a-f]{40}$" \
    || fail "$workflow is missing required SHA-pinned action: $action"
}

verify_manual_dispatch_only() {
  local workflow="$1"
  local trigger_keys
  trigger_keys=$(
    sed -n '/^on:$/,/^[^[:space:]#][^:]*:/p' "$workflow" \
      | sed -nE 's/^  ([[:alnum:]_-]+):.*/\1/p' \
      | sort -u
  )
  if [ "$trigger_keys" != "workflow_dispatch" ]; then
    printf '%s\n' "$workflow release triggers must contain only workflow_dispatch" >&2
    return 1
  fi
}

(cd "$root" && CGO_ENABLED=0 go test -trimpath -vet=off -p="${TEST_PARALLELISM:-2}" -parallel="${TEST_PARALLELISM:-2}" ./scripts/audits/publication \
  -run 'TestGitHubCommunitySurfaceIsSubstantive|TestCodeQLWorkflowHasBoundedAdvancedSetup|TestCIWorkflowRunsOnCandidateRefs|TestMacOSWorkflowRouting|TestCIResultRequiresSelectedPlatforms|TestDependabotCoversBoundedDependencySurfaces|TestBuildIdentityRequiresExplicitExistingTagAtCleanHEAD') \
  || fail "GitHub trust-surface contract failed"

require_text "$root/cmd/reconc/main.go" 'var Version = "dev"'
require_text "$root/Makefile" './scripts/build/resolve-version.sh'
require_text "$root/install.sh" "sh install.sh                      # install the latest stable release"
require_text "$root/install.sh" "sh install.sh --version X.Y.Z"
# shellcheck disable=SC2016 # Match the installer expression literally.
require_text "$root/install.sh" 'LC_ALL=C awk -v left="$1" -v right="$2"'
# shellcheck disable=SC2016 # Match the PowerShell declaration literally.
require_text "$root/install.ps1" '[string]$Version = ""'
# shellcheck disable=SC2016 # Match the PowerShell declaration literally.
require_text "$root/install.ps1" '[switch]$AllowDowngrade'
require_text "$root/README.md" "has no assigned product release version."
require_text "$root/SECURITY.md" "only to the latest GitHub Release when one exists"
require_text "$root/AGENTS.md" "has no assigned product release version."
require_text "$root/docs/documentation.md" "has no assigned product release version."
require_text "$root/Makefile" "publication-audit:"
require_text "$root/Makefile" "reference-docs-check:"
# shellcheck disable=SC2016 # Match the Make expression literally.
require_text "$root/Makefile" '$(GO_RUN) ./scripts/build/reference-docs --root . --check'
(cd "$root" && make --no-print-directory reference-docs-check) \
  || fail "generated reference drift check failed"
require_text "$root/Makefile" "TEST_PARALLELISM ?= 2"
require_text "$root/Makefile" "test-fast: check-test-parallelism"
# shellcheck disable=SC2016 # Match the Make expression literally.
require_text "$root/Makefile" './scripts/tests/go-test-all.sh $(TEST_PARALLELISM) -vet=off -timeout $(TEST_TIMEOUT)'
require_text "$root/Makefile" "make coverage           -- measure root and template coverage"
require_text "$root/scripts/tests/coverage.sh" "root module coverage: %s%%"
# shellcheck disable=SC2016 # Match the shell expression literally.
require_text "$root/scripts/tests/coverage.sh" '-p="$test_parallelism" -parallel="$test_parallelism"'

# Build once: the same portable classifier checks controls and the entire tree.
coverage_auditor="$tmp/publication-audit"
(cd "$root" && "${GO:-go}" build -o "$coverage_auditor" ./scripts/audits/publication) \
  || fail "coverage auditor build failed"

verify_coverage_review_only() {
  "$coverage_auditor" --coverage-review-only -- "$1" >/dev/null
}

coverage_fixture="$tmp/coverage-policy.md"
for measurement in \
  'Coverage is measured as review evidence.' \
  'Historical whole-module coverage: 82.3484% root and 84.0628% template.' \
  'The run measured 82.3484 percent whole-module coverage.' \
  'Coverage increased from 81% to 83%, above the previous measurement.' \
  'Coverage was 83%; no numeric coverage gate is imposed.' \
  'No minimum coverage is required.' \
  'Coverage after the integration gate: 82.3484%.' \
  'No minimum coverage is required; measured coverage was 82.3484%.' \
  'No minimum coverage is required and measured coverage was 82.3484%.' \
  'No minimum coverage is required. Coverage was 82.3484%.' \
  'Coverage is not required to reach 80%; the measurement was 82.3484%.' \
  'No minimum coverage of 80% is required; measured coverage was 82.3484%.' \
  'Minimum coverage of 80% is not required; measured coverage was 82.3484%.' \
  'The integration gate failed; measured coverage was 82.3484%.' \
  'COVERAGE AFTER THE INTEGRATION GATE: 82.3484 PERCENT.' \
  'The coverage threshold is descriptive, not an enforced target.'; do
  printf '%s\n' "$measurement" > "$coverage_fixture"
  verify_coverage_review_only "$coverage_fixture" || fail "factual coverage fixture failed: $measurement"
done
for requirement in \
  'Coverage must stay above 9%.' \
  'Coverage shall be at least 80 percent.' \
  'Minimum coverage: 80%.' \
  'Require at least 80% coverage.' \
  'CI fails when coverage drops below 80%.' \
  'Coverage must not fall below 80%.' \
  'Coverage threshold must be 80%.' \
  'Coverage floor should be 80%.' \
  'At least 80% coverage.' \
  'Coverage at least 80%.' \
  '80% coverage is required.' \
  'No minimum coverage is required; however, coverage must reach 80%.' \
  'No minimum coverage is required and coverage must reach 80%.' \
  'No minimum coverage of 80% is required but coverage must reach 85%.' \
  'Minimum coverage of 80% is not required and coverage must reach 85%.' \
  'Coverage was 82.3484%. Coverage must reach 85%.' \
  'No minimum coverage is required; COVERAGE_MIN=80' \
  'No minimum coverage is required; coverage >= 80' \
  'Coverage floor: 80%.' \
  'COVERAGE_MIN=80' \
  'MIN_COVERAGE=80' \
  '"coverage_threshold": 80' \
  'coverage: {minimum: 80}' \
  'coverage >= 80' \
  'if coverage -lt 80; then exit 1; fi'; do
  printf '%s\n' "$requirement" > "$coverage_fixture"
  expect_failure_reason 'contains a numeric coverage pass/fail contract' verify_coverage_review_only "$coverage_fixture"
done

# Repository caches can use a text extension for non-UTF-8 content. Scan bytes
# consistently across hosts without suppressing either contracts or read errors.
printf '\340\001 Coverage after the integration gate: 82.3484%%.\n' > "$coverage_fixture"
verify_coverage_review_only "$coverage_fixture" || fail "non-UTF-8 measurement fixture failed"
printf '\340\001 Coverage must reach 80%%.\n' > "$coverage_fixture"
expect_failure_reason 'contains a numeric coverage pass/fail contract' verify_coverage_review_only "$coverage_fixture"

if verify_coverage_review_only "$tmp/missing-coverage-policy.md" > "$tmp/coverage-read-error.log" 2>&1; then
  fail "missing coverage policy file was accepted"
else
  coverage_read_status=$?
  [ "$coverage_read_status" -ne 1 ] || fail "coverage read error became a policy rejection"
fi
if grep -Fq 'contains a numeric coverage pass/fail contract' "$tmp/coverage-read-error.log"; then
  fail "coverage read error was mislabeled as a policy rejection"
fi

"$coverage_auditor" --coverage-review-only --root "$root"

ci_workflow="$root/.github/workflows/reconc-ci.yml"
macos_workflow="$root/.github/workflows/reconc-macos.yml"
release_workflow="$root/.github/workflows/reconc-release.yml"
codeql_workflow="$root/.github/workflows/codeql.yml"
dependabot_config="$root/.github/dependabot.yml"

action_fixture="$tmp/action-pins.yml"
printf '%s\n' 'steps:' '  - uses: actions/checkout@de0fac2e4500dabe0009e67214ff5f5447ce83dd' > "$action_fixture"
verify_action_pins "$action_fixture" || fail "valid action pin fixture failed"
printf '%s\n' 'steps:' '  - uses: actions/checkout@v7' > "$action_fixture"
expect_failure verify_action_pins "$action_fixture"
printf '%s\n' 'steps:' '  - uses: third-party/example@0123456789012345678901234567890123456789' > "$action_fixture"
expect_failure verify_action_pins "$action_fixture"
printf '%s\n' 'steps:' '  - uses: oven-sh/setup-bun@0c5077e51419868618aeaa5fe8019c62421857d6' > "$action_fixture"
expect_failure verify_action_pins "$action_fixture"

trigger_fixture="$tmp/release-trigger.yml"
printf '%s\n' 'on:' '  workflow_dispatch:' 'jobs:' > "$trigger_fixture"
verify_manual_dispatch_only "$trigger_fixture" || fail "valid manual release trigger fixture failed"
printf '%s\n' 'on:' '  workflow_dispatch:' '  push:' 'jobs:' > "$trigger_fixture"
expect_failure verify_manual_dispatch_only "$trigger_fixture"

for workflow in "$ci_workflow" "$macos_workflow" "$release_workflow" "$codeql_workflow"; do
  verify_action_pins "$workflow" || fail "$workflow action trust validation failed"
  require_action "$workflow" "actions/checkout"
done
require_action "$ci_workflow" "actions/setup-go"
require_action "$release_workflow" "actions/setup-go"
for workflow in "$ci_workflow" "$macos_workflow" "$release_workflow"; do
  if grep -Eq 'setup-python|langchain' "$workflow"; then
    fail "$workflow runs the LangChain consumer, which runs only locally"
  fi
done
require_action "$codeql_workflow" "actions/setup-go"
require_action "$codeql_workflow" "github/codeql-action/init"
require_action "$codeql_workflow" "github/codeql-action/analyze"
require_action "$ci_workflow" "actions/setup-node"
require_action "$release_workflow" "actions/attest-build-provenance"
[ "$(grep -Fc 'uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0' "$ci_workflow")" -eq 3 ] \
  || fail "$ci_workflow must provision pinned Go in all three inline Go jobs"
[ "$(grep -Fc 'go-version-file: go.mod' "$ci_workflow")" -eq 3 ] \
  || fail "$ci_workflow must derive Go from go.mod in all three inline Go jobs"
[ "$(grep -Fc 'fetch-depth: 0' "$ci_workflow")" -eq 3 ] \
  || fail "$ci_workflow must fetch full history in all three inline Go jobs"
require_action "$macos_workflow" "actions/setup-go"
require_text "$macos_workflow" "go-version-file: go.mod"
require_text "$macos_workflow" "fetch-depth: 0"
# shellcheck disable=SC2016 # Match the workflow expression literally.
require_text "$macos_workflow" 'ref: ${{ github.sha }}'
[ "$(grep -Fc 'uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0' "$release_workflow")" -eq 5 ] \
  || fail "$release_workflow must provision pinned Go in all five Go jobs"
[ "$(grep -Fc 'go-version-file: go.mod' "$release_workflow")" -eq 5 ] \
  || fail "$release_workflow must derive Go from go.mod in all five Go jobs"
[ "$(grep -Fc 'fetch-depth: 0' "$release_workflow")" -eq 6 ] \
  || fail "$release_workflow must fetch full history in the preflight and all five Go jobs"
[ "$(grep -Fc 'ref: ${{ inputs.tag }}' "$release_workflow")" -eq 6 ] \
  || fail "$release_workflow must check out the release tag in the preflight and all five Go jobs"
for workflow in "$ci_workflow" "$macos_workflow"; do
  require_text "$workflow" "uses: actions/setup-node@820762786026740c76f36085b0efc47a31fe5020 # v7.0.0"
  [ "$(grep -Fc 'node-version: 24.18.0' "$workflow")" -eq 1 ] \
    || fail "$workflow must provision Node.js 24.18.0 in its executable-test job"
  [ "$(grep -Fc 'package-manager-cache: false' "$workflow")" -eq 1 ] \
    || fail "$workflow must disable implicit package-manager caching in its executable-test job"
done
if grep -Eq 'go-test-all\.sh|go-test-shard\.sh 1 1|make self-host|make test' "$release_workflow"; then
  fail "$release_workflow repeats commit-gate suites that CI already ran on the release commit"
fi
bun_integrity='sha512-aB6GVd42x1Y5ie1K16SF+oLGtgSkwX9hgoDdIW88pjvfTccU8F1vfpoOt34QLv0dZ1v3XimtaxPlZUG81Gx9Zg=='
for workflow in "$ci_workflow" "$macos_workflow"; do
  require_text "$workflow" "BUN_VERSION: 1.3.14"
  require_text "$workflow" "BUN_INTEGRITY: $bun_integrity"
  # shellcheck disable=SC2016 # Match the workflow expression literally.
  require_text "$workflow" 'test "$actual_bun_integrity" = "$BUN_INTEGRITY"'
  if grep -Fq 'npm install --global bun@' "$workflow"; then
    fail "$workflow installs Bun directly without verifying the packed artifact"
  fi
  # shellcheck disable=SC2016 # Match the workflow expression literally.
  [ "$(grep -Fc 'npm pack "bun@$BUN_VERSION"' "$workflow")" -eq 1 ] \
    || fail "$workflow must fetch the exact Bun package in its executable-test job"
  # shellcheck disable=SC2016 # Match the workflow expression literally.
  [ "$(grep -Fc 'npm install --global "$bun_package_dir/bun-$BUN_VERSION.tgz"' "$workflow")" -eq 1 ] \
    || fail "$workflow must install only the verified Bun tarball in its executable-test job"
  # shellcheck disable=SC2016 # Match the workflow expression literally.
  [ "$(grep -Fc 'test "$(bun --version)" = "$BUN_VERSION"' "$workflow")" -eq 1 ] \
    || fail "$workflow must verify the exact Bun version in its executable-test job"
done
require_text "$release_workflow" "subject-checksums: dist/SHA256SUMS"
# shellcheck disable=SC2016 # Match the workflow expression literally.
require_text "$release_workflow" 'RECONC_RELEASE_SIGNATURE: ${{ inputs.signature }}'
if grep -Eq 'RECONC_RELEASE_SIGNING_KEY|RECONC_RELEASE_TEST_PUBLIC_KEY' "$release_workflow"; then
  fail "$release_workflow must receive only the signature, never a key"
fi
[ "$(grep -Fc 'make publication-audit' "$ci_workflow")" -eq 1 ] \
  || fail "$ci_workflow must run the publication audit exactly once"
require_text "$release_workflow" "  workflow_dispatch:"
require_text "$release_workflow" "      tag:"
require_text "$release_workflow" "      replace_published:"
require_text "$release_workflow" "        type: boolean"
# shellcheck disable=SC2016 # Match workflow expressions literally.
require_text "$release_workflow" 'ref: ${{ inputs.tag }}'
verify_manual_dispatch_only "$release_workflow" \
  || fail "$release_workflow must be manual-dispatch only"
# shellcheck disable=SC2016 # Match workflow shell expressions literally.
require_text "$release_workflow" './scripts/build/resolve-version.sh'
# shellcheck disable=SC2016 # Match the script expression literally.
require_text "$root/scripts/release/verify-release-selection.sh" '[ "${GITHUB_REF:-}" = "refs/tags/$tag" ]'
# shellcheck disable=SC2016 # Match the script expression literally.
require_text "$root/scripts/release/verify-release-selection.sh" 'version=$("$root/scripts/build/resolve-version.sh" "$root")'
[ "$(grep -Fc 'run: ./scripts/release/verify-release-selection.sh' "$release_workflow")" -eq 2 ] \
  || fail "$release_workflow must verify the release selection in the preflight and the release job"
expect_failure_reason "is not a stable reconc release tag" \
  env RELEASE_TAG=reconc-v1.2 GITHUB_REF=refs/tags/reconc-v1.2 "$root/scripts/release/verify-release-selection.sh"
expect_failure_reason "must run from refs/tags/reconc-v1.2.3" \
  env RELEASE_TAG=reconc-v1.2.3 GITHUB_REF=refs/heads/main "$root/scripts/release/verify-release-selection.sh"
# shellcheck disable=SC2016 # Match workflow shell expressions literally.
[ "$(grep -Fc './scripts/release/require-green-checks.sh "$(git rev-parse HEAD)"' "$release_workflow")" -eq 2 ] \
  || fail "$release_workflow must require green checks in the preflight and the release job"
[ "$(grep -Fc '    needs: [preflight]' "$release_workflow")" -eq 3 ] \
  || fail "$release_workflow must start every gate job only after the preflight"
# Two operator inputs may waive the race, Vet, Staticcheck and Govulncheck
# gates and the green-check wait for one dispatch; both default to the
# enforcing behavior, and the trust gate can never be skipped.
for input in skip_heavy_gates skip_green_checks; do
  awk -v input="      $input:" '
    $0 == input { found = 1; next }
    found && /^      [a-z_]+:/ { exit }
    found && $0 == "        default: false" { ok = 1 }
    END { exit ok ? 0 : 1 }
  ' "$release_workflow" || fail "$release_workflow input $input must default to false"
done
# shellcheck disable=SC2016 # Match workflow expressions literally.
[ "$(grep -Fc 'if: ${{ !inputs.skip_heavy_gates }}' "$release_workflow")" -eq 3 ] \
  || fail "$release_workflow may skip only the static job, the race job and the vulnerability step"
# shellcheck disable=SC2016 # Match workflow expressions literally.
[ "$(grep -Fc 'if: ${{ !inputs.skip_green_checks }}' "$release_workflow")" -eq 2 ] \
  || fail "$release_workflow may skip only the two green-check steps"
require_text "$release_workflow" "needs.gate-trust.result == 'success'"
# shellcheck disable=SC2016 # Match workflow shell expressions literally.
require_text "$release_workflow" 'REPLACE_PUBLISHED: ${{ inputs.replace_published }}'
require_text "$release_workflow" './scripts/release/publish-github-release.sh'
require_text "$release_workflow" 'go run ./scripts/release/schema-assets verify-published'
# shellcheck disable=SC2016 # Match workflow shell expressions literally.
require_text "$release_workflow" './scripts/release/require-green-checks.sh "$(git rev-parse HEAD)"'
require_text "$release_workflow" "  checks: read"
require_text "$release_workflow" "go run ./scripts/build/legacy-hook-generators --check"
require_text "$ci_workflow" "    name: CI result"
require_text "$ci_workflow" "    needs: [checks, linux, macos]"
require_text "$release_workflow" "    needs: [gate-static, gate-race, gate-trust]"
require_text "$release_workflow" "run: ./scripts/tests/release-trust.sh"
# shellcheck disable=SC2016 # Match the workflow expression literally.
[ "$(grep -Fc 'npm install --global "$bun_package_dir/bun-$BUN_VERSION.tgz"' "$release_workflow")" -eq 1 ] \
  || fail "$release_workflow must install only the verified Bun tarball in the race gate"
for gate in "go vet ./..." "-race" "go mod tidy -diff"; do
  if [ "$gate" = "go mod tidy -diff" ]; then
    require_text "$ci_workflow" "$gate"
  else
    grep -Fq -- "$gate" "$ci_workflow" && fail "$ci_workflow runs the release-only gate $gate on every commit"
    require_text "$release_workflow" "$gate"
  fi
done
require_text "$root/scripts/release/require-green-checks.sh" 'for check in "CI result" "Go security analysis"; do'
for workflow in "$ci_workflow" "$release_workflow"; do
  awk '
    /^      windows_smoke:$/ { in_block = 1; found = 1; next }
    in_block && /^      [[:alnum:]_-]+:$/ { in_block = 0 }
    in_block && /^        default: false$/ { safe_default = 1 }
    in_block && /^        type: boolean$/ { boolean_type = 1 }
    END { exit !(found && safe_default && boolean_type) }
  ' "$workflow" || fail "$workflow windows_smoke must be a default-false boolean"
  windows_job="$tmp/windows-job.yml"
  awk '/^  windows-runtime:$/ { active = 1; print; next }
    active && /^  [[:alnum:]_-]+:$/ { exit }
    active { print }' "$workflow" > "$windows_job"
  require_text "$windows_job" "    runs-on: windows-2025"
  require_text "$windows_job" "    timeout-minutes: 2"
  # shellcheck disable=SC2016 # Match the workflow expression literally.
  require_text "$windows_job" '    if: ${{ github.event_name == '\''workflow_dispatch'\'' && inputs.windows_smoke }}'
  require_text "$windows_job" "run: ./scripts/tests/windows-runtime-preflight.sh"
  require_text "$windows_job" "make release-one TARGET=windows/amd64"
  # shellcheck disable=SC2016 # Match the workflow shell expressions literally.
  require_text "$windows_job" '"$artifact" --version'
  # shellcheck disable=SC2016
  require_text "$windows_job" '"$artifact" --help >/dev/null'
  if grep -Eq 'go test|setup-node|Set up Bun|test-windows-installer|FULL_WINDOWS_SUITE' "$windows_job"; then
    fail "$workflow Windows checks exceed the optional smoke contract"
  fi
  if grep -Eq 'full_windows:|live_release:|needs:.*windows-runtime' "$workflow"; then
    fail "$workflow retains a mandatory or long Windows gate"
  fi
done
require_text "$root/scripts/tests/windows-runtime-preflight.sh" 'test -p=2 -count=1 -timeout=90s'
require_text "$root/scripts/tests/windows-runtime-preflight.sh" 'TestTaskPathGuardRejectsReplacementAfterRead'
# shellcheck disable=SC2016 # Match the workflow shell expression literally.
require_text "$release_workflow" 'make verify-release'
if grep -Fq './scripts/release/verify-artifacts.sh dist reconc' "$release_workflow"; then
  fail "$release_workflow duplicates the canonical Makefile release matrix"
fi
require_text "$root/Makefile" './scripts/release/generated-assets.sh generate completion'
require_text "$root/Makefile" './scripts/release/generated-assets.sh generate manpage'
require_text "$root/Makefile" './scripts/release/generated-assets.sh generate sbom'
require_text "$root/Makefile" './scripts/release/generated-assets.sh generate notices'
require_text "$root/Makefile" './scripts/release/generated-assets.sh generate skill'
require_text "$root/scripts/release/verify-artifacts.sh" 'scripts/release/generated-assets.sh" list'
require_text "$root/scripts/release/copy-assets.sh" 'scripts/release/schema-assets list-release'
require_text "$root/scripts/release/verify-artifacts.sh" 'scripts/release/schema-assets list-release'
if grep -Fq '.schema.json' "$root/scripts/release/copied-assets.tsv"; then
  fail "copied-assets.tsv duplicates the typed schema registry"
fi
for duplicated_name in reconc.bash reconc.zsh reconc.fish release-manifest.json '.spdx.json' '.cdx.json' THIRD_PARTY_NOTICES.txt 'reconc-skill-'; do
  if grep -Fq "$duplicated_name" "$root/Makefile" || grep -Fq "$duplicated_name" "$root/scripts/release/verify-artifacts.sh"; then
    fail "generated release asset $duplicated_name escaped the canonical generated-assets inventory"
  fi
done
for runner in ubuntu-24.04 windows-2025; do
  require_text "$ci_workflow" "$runner"
done
require_text "$macos_workflow" "runs-on: macos-15"
require_text "$ci_workflow" "  push:"
require_text "$ci_workflow" "  pull_request:"
require_text "$ci_workflow" "  workflow_dispatch:"
if grep -Eq 'pull-requests:[[:space:]]*write|issues:[[:space:]]*write' "$ci_workflow"; then
  fail "$ci_workflow must not create or mutate pull requests or issues"
fi
[ -f "$dependabot_config" ] || fail "bounded Dependabot configuration is missing"
# shellcheck disable=SC2016 # Match the workflow shell expression literally.
require_text "$release_workflow" './scripts/tests/go-test-shard.sh "$SHARD" 3 -p="$TEST_PARALLELISM" -vet=off -race -count=1'
# shellcheck disable=SC2016 # Match the workflow shell expression literally.
require_text "$ci_workflow" './scripts/tests/go-test-all.sh "$TEST_PARALLELISM" -vet=off -count=1'
# shellcheck disable=SC2016 # Match the workflow expression literally.
require_text "$ci_workflow" "EVERYTHING: \${{ github.ref_type == 'tag' || github.event_name == 'workflow_dispatch' }}"
# shellcheck disable=SC2016 # Match the workflow shell expression literally.
require_text "$ci_workflow" '(cd harness/template && CGO_ENABLED=0 GOFLAGS=-trimpath go test -p="$TEST_PARALLELISM" -vet=off -count=1 ./...)'
root_go_version=$(sed -n 's/^go //p' "$root/go.mod")
template_go_version=$(sed -n 's/^go //p' "$root/harness/template/go.mod")
[ "$root_go_version" = "1.27" ] \
  || fail "$root/go.mod must declare Go 1.27"
[ "$template_go_version" = "$root_go_version" ] \
  || fail "$root/harness/template/go.mod must match root Go version $root_go_version"
require_text "$ci_workflow" "go mod tidy -diff"
require_text "$root/Makefile" "STATICCHECK_VERSION := latest"
require_text "$root/Makefile" "GOVULNCHECK_VERSION := latest"
require_text "$release_workflow" "staticcheck@latest"
require_text "$release_workflow" "govulncheck@latest"
for workflow in "$ci_workflow" "$macos_workflow"; do
  [ "$(grep -Fc 'run: make self-host' "$workflow")" -eq 1 ] \
    || fail "$workflow must self-host its tested platform"
done
require_text "$root/scripts/tests/self-hosting.sh" "--profile governed"
require_text "$root/scripts/tests/self-hosting.sh" "--profile existing"
require_text "$root/scripts/tests/self-hosting.sh" "--hook all"
if grep -Eq '(staticcheck|govulncheck)@v[0-9]' "$release_workflow"; then
  fail "$release_workflow pins an analysis tool instead of its newest release"
fi
bash -n "$root/scripts/release/publish-github-release.sh" \
  || fail "release publication helper has invalid Bash syntax"
bash -n "$root/scripts/tests/windows-runtime-preflight.sh" \
  || fail "Windows runtime preflight has invalid Bash syntax"
"$root/scripts/tests/release-publication.sh" \
  || fail "release publication transition tests failed"

# Build the real release target from an isolated snapshot of all current source
# changes. The synthetic tag never touches or assigns a release to the product
# checkout. All subsequent artifact and installer checks use this same snapshot.
fixture_root="$tmp/source"
git clone --quiet --no-hardlinks "$root" "$fixture_root"
git -C "$root" diff --binary HEAD > "$tmp/source.patch"
if [ -s "$tmp/source.patch" ]; then
  git -C "$fixture_root" apply --index --binary "$tmp/source.patch"
fi
while IFS= read -r -d '' source_file; do
  mkdir -p "$fixture_root/$(dirname "$source_file")"
  cp -p "$root/$source_file" "$fixture_root/$source_file"
done < <(git -C "$root" ls-files --others --exclude-standard -z)
git -C "$fixture_root" add -A
if ! git -C "$fixture_root" diff --cached --quiet; then
  git -C "$fixture_root" -c user.name='Reconc Test' -c user.email='reconc-test@example.invalid' \
    commit --quiet -m 'isolated release trust source'
fi
export RELEASE_TAG=reconc-v12.34.56
git -C "$fixture_root" tag "$RELEASE_TAG"
root="$fixture_root"
project_version=$("$root/scripts/build/resolve-version.sh" "$root")

# The scripts sign with a key of this run; the pinned key stays out of tests.
export RECONC_RELEASE_SIGNING_KEY="$tmp/release-signing-key"
RECONC_RELEASE_TEST_PUBLIC_KEY=$(go -C "$root" run ./scripts/release/manifest --new-key "$RECONC_RELEASE_SIGNING_KEY")
export RECONC_RELEASE_TEST_PUBLIC_KEY

copy_collision_dir="$tmp/copy-collision"
mkdir -p "$copy_collision_dir"
printf 'sentinel\n' > "$copy_collision_dir/install.sh"
expect_failure_reason "destination already exists: install.sh" \
  "$root/scripts/release/copy-assets.sh" "$copy_collision_dir"
[ "$(cat "$copy_collision_dir/install.sh")" = "sentinel" ] \
  || fail "copied release asset overwrote an existing destination"

copy_race_dir="$tmp/copy-race"
copy_race_bin="$tmp/copy-race-bin"
mkdir -p "$copy_race_dir" "$copy_race_bin"
real_cp=$(command -v cp)
cat > "$copy_race_bin/cp" <<'SCRIPT'
#!/usr/bin/env sh
set -eu
destination=""
for argument in "$@"; do
  destination="$argument"
done
printf 'concurrent-sentinel\n' > "$(dirname "$destination")/LICENSE"
exec "$RECONC_TEST_REAL_CP" "$@"
SCRIPT
chmod +x "$copy_race_bin/cp"
expect_failure_reason "destination was created concurrently: LICENSE" \
  env PATH="$copy_race_bin:$PATH" RECONC_TEST_REAL_CP="$real_cp" \
  "$root/scripts/release/copy-assets.sh" "$copy_race_dir"
[ "$(cat "$copy_race_dir/LICENSE")" = "concurrent-sentinel" ] \
  || fail "create-only release publication overwrote a concurrent destination"

release_dir="$tmp/release"
mkdir -p "$release_dir"
expect_failure "$root/scripts/release/write-checksums.sh" "$release_dir"
release_commit=$(git -C "$root" rev-parse HEAD)
release_epoch=$(git -C "$root" show -s --format=%ct "$release_commit")
release_target="$(go env GOOS)/$(go env GOARCH)"
release_started=$SECONDS
(cd "$root" && RELEASE_TAG= make --no-print-directory release RELEASE_TAG="$RELEASE_TAG" \
  DISTDIR="$release_dir" \
  RELEASE_TARGETS="$release_target") \
  || fail "the shipped release target failed while building the trust fixture"
release_build_seconds=$((SECONDS - release_started))

generate_sbom() {
  (
    cd "$root"
    CGO_ENABLED=0 go run -trimpath ./scripts/release/sbom generate \
      --root "$root" \
      --output-dir "$1" \
      --version "$2" \
      --commit "$release_commit" \
      --source-date-epoch "$release_epoch"
  )
}
generate_sbom "$release_dir" "$project_version"
verify_release_artifacts() {
  "$root/scripts/release/verify-artifacts.sh" "$1" reconc "$project_version" "$release_target"
}
verify_release_artifacts "$release_dir"

# The workflow gets the finished signature and no key. It must produce the same
# bytes, and any other signature, content, or key stops the release.
release_signature=$(cat "$release_dir/reconc-$project_version.sig")
signed_checksums=$(cat "$release_dir/SHA256SUMS")
env -u RECONC_RELEASE_SIGNING_KEY RECONC_RELEASE_SIGNATURE="$release_signature" \
  "$root/scripts/release/write-checksums.sh" "$release_dir"
[ "$(cat "$release_dir/SHA256SUMS")" = "$signed_checksums" ] \
  || fail "a release with a handed signature differs from the signed one"
verify_release_artifacts "$release_dir"
expect_failure_reason "a release needs RECONC_RELEASE_SIGNING_KEY or RECONC_RELEASE_SIGNATURE" \
  env -u RECONC_RELEASE_SIGNING_KEY "$root/scripts/release/write-checksums.sh" "$release_dir"
printf '\nother bytes\n' >> "$release_dir/reconc.1"
expect_failure_reason "does not match the release key" \
  env -u RECONC_RELEASE_SIGNING_KEY RECONC_RELEASE_SIGNATURE="$release_signature" \
  "$root/scripts/release/write-checksums.sh" "$release_dir"
GO=go "$root/scripts/release/generated-assets.sh" generate manpage \
  "$release_dir" "$project_version" "$release_commit" "$release_epoch"
"$root/scripts/release/write-checksums.sh" "$release_dir"
verify_release_artifacts "$release_dir"
expect_failure_reason "does not match the release key" \
  env -u RECONC_RELEASE_TEST_PUBLIC_KEY "$root/scripts/release/verify-artifacts.sh" \
  "$release_dir" reconc "$project_version" "$release_target"

skill_archive="$release_dir/reconc-skill-$project_version.zip"
printf '\ncorrupt skill archive\n' >> "$skill_archive"
"$root/scripts/release/write-checksums.sh" "$release_dir"
expect_failure verify_release_artifacts "$release_dir"
GO=go "$root/scripts/release/generated-assets.sh" generate skill \
  "$release_dir" "$project_version" "$release_commit" "$release_epoch"
"$root/scripts/release/write-checksums.sh" "$release_dir"
verify_release_artifacts "$release_dir"
printf '\n# stale despite a valid checksum\n' >> "$release_dir/LICENSE"
"$root/scripts/release/write-checksums.sh" "$release_dir"
expect_failure verify_release_artifacts "$release_dir"
cp "$root/LICENSE" "$release_dir/LICENSE"
"$root/scripts/release/write-checksums.sh" "$release_dir"
verify_release_artifacts "$release_dir"
printf '\ncorrupt notice\n' >> "$release_dir/THIRD_PARTY_NOTICES.txt"
"$root/scripts/release/write-checksums.sh" "$release_dir"
expect_failure verify_release_artifacts "$release_dir"
GO=go "$root/scripts/release/generated-assets.sh" generate notices \
  "$release_dir" "$project_version" "$release_commit" "$release_epoch" "$release_target"
"$root/scripts/release/write-checksums.sh" "$release_dir"
verify_release_artifacts "$release_dir"
printf '\n# stale despite a valid checksum\n' >> "$release_dir/install.ps1"
"$root/scripts/release/write-checksums.sh" "$release_dir"
expect_failure verify_release_artifacts "$release_dir"
cp "$root/install.ps1" "$release_dir/install.ps1"
"$root/scripts/release/write-checksums.sh" "$release_dir"
verify_release_artifacts "$release_dir"
printf '\n' >> "$release_dir/completion-report.schema.json"
"$root/scripts/release/write-checksums.sh" "$release_dir"
expect_failure verify_release_artifacts "$release_dir"
schema_asset_rows=$(go -C "$root" run ./scripts/release/schema-assets list-release)
completion_schema_source=$(
  printf '%s\n' "$schema_asset_rows" \
    | awk -F '\t' '$1 == "completion-report.schema.json" { print $2 }'
)
[ -n "$completion_schema_source" ] \
  || fail "typed schema registry omits completion-report.schema.json"
cp "$root/$completion_schema_source" "$release_dir/completion-report.schema.json"
"$root/scripts/release/write-checksums.sh" "$release_dir"
verify_release_artifacts "$release_dir"
printf '\n# stale despite a valid checksum\n' >> "$release_dir/reconc.bash"
"$root/scripts/release/write-checksums.sh" "$release_dir"
expect_failure verify_release_artifacts "$release_dir"
(cd "$root" && CGO_ENABLED=0 go run -trimpath ./cmd/reconc completion bash > "$release_dir/reconc.bash")
"$root/scripts/release/write-checksums.sh" "$release_dir"
verify_release_artifacts "$release_dir"
release_os=${release_target%/*}
release_arch=${release_target##*/}
release_extension=""
[ "$release_os" = "windows" ] && release_extension=".exe"
release_binary="$release_dir/reconc-$project_version-$release_os-$release_arch$release_extension"
release_binary_backup="$tmp/release-binary"
cp "$release_binary" "$release_binary_backup"
printf 'corrupt\n' >> "$release_binary"
expect_failure verify_release_artifacts "$release_dir"
cp "$release_binary_backup" "$release_binary"
"$root/scripts/release/write-checksums.sh" "$release_dir"
verify_release_artifacts "$release_dir"
printf 'unlisted\n' > "$release_dir/unlisted"
expect_failure verify_release_artifacts "$release_dir"
rm "$release_dir/unlisted"

# The failure that shipped a broken v0.9.4 build: the release carries an
# artifact the verifier does not expect, or misses one it requires. Both are
# now proved by mutating a copy of the real shipped-target output. No second
# target matrix or copied-asset manifest participates in this test.
drift_dir="$tmp/release-drift"
mkdir -p "$drift_dir"
cp "$release_dir"/* "$drift_dir/"
policy_lock_schema_source=$(
  printf '%s\n' "$schema_asset_rows" \
    | awk -F '\t' '$1 == "policy-lock.schema.json" { print $2 }'
)
[ -n "$policy_lock_schema_source" ] \
  || fail "typed schema registry omits policy-lock.schema.json"
cp "$root/$policy_lock_schema_source" "$drift_dir/unexpected-policy-lock.schema.json"
"$root/scripts/release/write-checksums.sh" "$drift_dir"
expect_failure_reason "expected exactly" \
  verify_release_artifacts "$drift_dir"
rm "$drift_dir/unexpected-policy-lock.schema.json"
rm "$drift_dir/policy-lock.schema.json"
"$root/scripts/release/write-checksums.sh" "$drift_dir"
expect_failure_reason "required release artifact is absent from manifest: policy-lock.schema.json" \
  verify_release_artifacts "$drift_dir"
rm -rf "$drift_dir"

# The build must copy through the shared script instead of listing artifacts
# again in the Makefile.
require_text "$root/Makefile" "./scripts/release/copy-assets.sh"
grep -Fq '.schema.json' "$root/Makefile" \
  && fail "Makefile lists schema artifacts again instead of using the typed registry"

spdx="$release_dir/reconc-$project_version.spdx.json"
cyclonedx="$release_dir/reconc-$project_version.cdx.json"
mv "$spdx" "$spdx.missing"
expect_failure verify_release_artifacts "$release_dir"
mv "$spdx.missing" "$spdx"

duplicate_manifest_line=$(head -n 1 "$release_dir/SHA256SUMS")
printf '%s\n' "$duplicate_manifest_line" >> "$release_dir/SHA256SUMS"
expect_failure verify_release_artifacts "$release_dir"
"$root/scripts/release/write-checksums.sh" "$release_dir"

printf '{\n' >> "$cyclonedx"
"$root/scripts/release/write-checksums.sh" "$release_dir"
expect_failure verify_release_artifacts "$release_dir"
generate_sbom "$release_dir" "$project_version"
"$root/scripts/release/write-checksums.sh" "$release_dir"

stale_dir="$tmp/stale-sbom"
generate_sbom "$stale_dir" "9.8.7"
cp "$stale_dir/reconc-9.8.7.spdx.json" "$spdx"
cp "$stale_dir/reconc-9.8.7.cdx.json" "$cyclonedx"
"$root/scripts/release/write-checksums.sh" "$release_dir"
expect_failure verify_release_artifacts "$release_dir"
generate_sbom "$release_dir" "$project_version"
"$root/scripts/release/write-checksums.sh" "$release_dir"

grep -v "  reconc-$project_version.spdx.json$" "$release_dir/SHA256SUMS" > "$release_dir/SHA256SUMS.filtered"
mv "$release_dir/SHA256SUMS.filtered" "$release_dir/SHA256SUMS"
expect_failure verify_release_artifacts "$release_dir"

rm "$release_dir/SHA256SUMS"
mkdir -p "$tmp/broken-hash-bin"
cat > "$tmp/broken-hash-bin/shasum" <<'SCRIPT'
#!/usr/bin/env sh
exit 9
SCRIPT
chmod +x "$tmp/broken-hash-bin/shasum"
expect_failure env PATH="$tmp/broken-hash-bin:$PATH" "$root/scripts/release/write-checksums.sh" "$release_dir"
[ ! -e "$release_dir/SHA256SUMS" ] || fail "checksum failure published a manifest"

make_dir="$tmp/make-release"
mkdir -p "$make_dir"
cat > "$make_dir/fail-go" <<'SCRIPT'
#!/usr/bin/env sh
printf '%s\n' "$*" >> "$GO_CALL_LOG"
exit 23
SCRIPT
chmod +x "$make_dir/fail-go"
if (cd "$root" && GO_CALL_LOG="$make_dir/go-calls" make release GO="$make_dir/fail-go" DISTDIR="$make_dir/dist") >/dev/null 2>&1; then
  fail "release target hid a failed build"
fi
# Targets build concurrently, so each starts its first Go call; a failed
# build must still end the release before completions, manpages, notices,
# SBOMs, or checksums run, which would add further Go calls.
release_target_count=$(awk '/^RELEASE_TARGETS :=/ { active = 1; next }
  active && /^[[:space:]]+[a-z0-9]+\/[a-z0-9]+/ { count++; next }
  active { exit } END { print count + 0 }' "$root/Makefile")
[ "$release_target_count" -ge 2 ] || fail "release target matrix could not be read"
[ "$(wc -l < "$make_dir/go-calls" | tr -d ' ')" -eq "$release_target_count" ] \
  || fail "release target continued after a failed build"
if grep -Fvq 'run -trimpath ./cmd/reconc-build-provenance' "$make_dir/go-calls"; then
  fail "release target ran a later step after a failed build"
fi

fixture="$tmp/installer-fixture"
fake_bin="$tmp/fake-bin"
install_dir="$tmp/install"
installer_user_home="$tmp/installer-user-home"
mkdir -p "$fixture" "$fake_bin" "$install_dir" "$installer_user_home/.claude"

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) fail "installer test does not support this host OS" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) fail "installer test does not support this host architecture" ;;
esac
asset="reconc-${project_version}-${os}-${arch}"

(cd "$root" && make --no-print-directory build)
cp "$root/.build/bin/reconc" "$fixture/$asset"
printf '%s  %s\n' "$(sha256_file "$fixture/$asset")" "$asset" > "$fixture/SHA256SUMS"

cat > "$fake_bin/curl" <<'SCRIPT'
#!/usr/bin/env sh
set -eu
destination=""
url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o)
      destination="$2"
      shift 2
      ;;
    *)
      url="$1"
      shift
      ;;
  esac
done
[ -n "$destination" ] && [ -n "$url" ]
cp "$RECONC_TEST_FIXTURE/${url##*/}" "$destination"
SCRIPT
chmod +x "$fake_bin/curl"

run_installer() {
  HOME="$installer_user_home" \
    RECONC_HOME="$receipt_home" \
    PATH="$fake_bin:$PATH" \
    RECONC_TEST_FIXTURE="$fixture" \
    RECONC_RELEASE_BASE="https://release.invalid" \
    RECONC_INSTALL_DIR="${RECONC_TEST_INSTALL_DIR:-$install_dir}" \
    sh "$root/install.sh" "$project_version"
}

# The installer needs no GitHub CLI: a call of it would leave this file.
cat > "$fake_bin/gh" <<SCRIPT
#!/usr/bin/env sh
touch "$tmp/gh-was-called"
exit 1
SCRIPT
chmod +x "$fake_bin/gh"

expect_failure sh "$root/install.sh" --channel stable
expect_failure sh "$root/install.sh" --version "$project_version-preview.01"
sh "$root/install.sh" --help >/dev/null

printf '#!/usr/bin/env sh\nprintf "old\\n"\n' > "$install_dir/reconc"
chmod +x "$install_dir/reconc"
# Nothing puts the install directory on PATH on a new Mac. The installation is
# complete all the same and names the one line that is left. A Reconc of this computer
# would hide the new one.
path_without_reconc=""
while IFS= read -r directory; do
  [ -x "$directory/reconc" ] || path_without_reconc="$path_without_reconc${path_without_reconc:+:}$directory"
done <<<"${PATH//:/$'\n'}"
if ! installer_output=$(PATH="$path_without_reconc" run_installer 2>&1); then
  fail "installer failed because PATH does not find the binary yet: $installer_output"
fi
[ "$("$install_dir/reconc" --version)" = "reconc ${project_version}" ] \
  || fail "installation without PATH did not publish the verified binary"
printf '%s\n' "$installer_output" | grep -Fq "export PATH='$install_dir':\$PATH" \
  || fail "installation without PATH does not name the missing line"
[ -f "$receipt_home/install/receipt.json" ] && [ -f "$installer_user_home/.agents/skills/reconc/SKILL.md" ] \
  || fail "installation without PATH left out the receipt or the skill"

# Another command of that name in front keeps the installation from being used.
shadow_bin="$tmp/shadow-bin"
shadow_install="$tmp/shadow-install"
mkdir -p "$shadow_bin" "$shadow_install"
printf '#!/usr/bin/env sh\nprintf "other\\n"\n' > "$shadow_bin/reconc"
chmod +x "$shadow_bin/reconc"
if installer_output=$(PATH="$shadow_bin:$PATH" RECONC_HOME="$tmp/shadow-receipt" receipt_home="$tmp/shadow-receipt" \
  RECONC_TEST_INSTALL_DIR="$shadow_install" run_installer 2>&1); then
  fail "installer reported success while another reconc comes first on PATH"
fi
# TMPDIR can end with a slash, and the message has clean paths.
advice="Move '$shadow_install' before '$shadow_bin' on PATH"
printf '%s\n' "$installer_output" | grep -Fq "${advice//\/\///}" \
  || fail "installer does not name the command that comes first on PATH: $installer_output"

if ! receipt_install_output=$(
  HOME="$installer_user_home" \
    PATH="$fake_bin:$install_dir:$PATH" \
    RECONC_HOME="$receipt_home" \
    RECONC_TEST_FIXTURE="$fixture" \
    RECONC_RELEASE_BASE="https://release.invalid" \
    RECONC_INSTALL_DIR="$install_dir" \
    sh "$root/install.sh" "$project_version" 2>&1
); then
  fail "PATH-ready POSIX installer failed: $receipt_install_output"
fi
[ -f "$receipt_home/install/receipt.json" ] \
  || fail "PATH-ready POSIX installer did not publish an ownership receipt"
[ -f "$installer_user_home/.agents/skills/reconc/SKILL.md" ] \
  || fail "PATH-ready POSIX installer did not publish the embedded skill"
for skill_file in SKILL.md references/install-and-bootstrap.md references/workflow-and-evidence.md references/platform-integration.md references/completion-and-boundaries.md; do
  cmp -s "$root/skills/reconc/$skill_file" "$installer_user_home/.agents/skills/reconc/$skill_file" \
    || fail "installed skill differs from the release source: $skill_file"
done
grep -Fq '"skill": {' "$receipt_home/install/receipt.json" \
  || fail "PATH-ready POSIX installer did not bind skill ownership"
[ "$installer_user_home/.claude/skills/reconc/SKILL.md" -ef "$installer_user_home/.agents/skills/reconc/SKILL.md" ] \
  || fail "PATH-ready POSIX installer did not link the skill for Claude Code"
global_report=$(
  HOME="$installer_user_home" PATH="$install_dir:$PATH" RECONC_HOME="$receipt_home" \
    "$install_dir/reconc" doctor --global --json
)
printf '%s\n' "$global_report" | grep -Fq '"status": "healthy"' \
  || fail "PATH-ready POSIX install is not globally healthy"
printf '%s\n' "$global_report" | grep -Fq '"owner": "direct"' \
  || fail "POSIX installer did not retain direct ownership"
printf '%s\n' "$global_report" | grep -Fq '"channel": "exact"' \
  || fail "POSIX installer did not retain the exact channel"
printf '%s\n' "$global_report" | grep -Fq '"provenance_state": "embedded-verified"' \
  || fail "POSIX installer did not record the checked binary identity"
printf '%s\n' "$global_report" | grep -Fq '"name": "skill-installation"' \
  || fail "POSIX installer diagnosis omitted skill integrity"

binary_only_home="$tmp/binary-only-home"
binary_only_receipt="$tmp/binary-only-receipt"
binary_only_install="$tmp/binary-only-bin"
mkdir -p "$binary_only_home" "$binary_only_receipt" "$binary_only_install"
if ! binary_only_output=$(
  HOME="$binary_only_home" \
    PATH="$fake_bin:$binary_only_install:$PATH" \
    RECONC_HOME="$binary_only_receipt" \
    RECONC_TEST_FIXTURE="$fixture" \
    RECONC_RELEASE_BASE="https://release.invalid" \
    RECONC_INSTALL_DIR="$binary_only_install" \
    sh "$root/install.sh" "$project_version" --no-skill 2>&1
); then
  fail "POSIX binary-only installer failed: $binary_only_output"
fi
[ -f "$binary_only_install/reconc" ] \
  || fail "POSIX binary-only installer omitted the CLI"
[ ! -e "$binary_only_home/.agents/skills/reconc" ] \
  || fail "POSIX binary-only installer published a skill"
if grep -Fq '"skill": {' "$binary_only_receipt/install/receipt.json"; then
  fail "POSIX binary-only installer claimed skill ownership"
fi

installed_digest=$(sha256_file "$install_dir/reconc")
dd if=/dev/zero of="$fixture/SHA256SUMS" bs=1048576 count=3 2>/dev/null
expect_failure run_installer
[ "$(sha256_file "$install_dir/reconc")" = "$installed_digest" ] \
  || fail "oversized checksum download replaced the installed binary"
printf '%s  %s\n' "$(sha256_file "$fixture/$asset")" "$asset" > "$fixture/SHA256SUMS"

printf '#!/usr/bin/env sh\nprintf "sentinel\\n"\n' > "$install_dir/reconc"
chmod +x "$install_dir/reconc"
printf '%064d  %s\n' 0 "$asset" > "$fixture/SHA256SUMS"
expect_failure run_installer
[ "$("$install_dir/reconc")" = "sentinel" ] \
  || fail "checksum failure replaced the installed binary"

printf '%s  other-asset\n' "$(sha256_file "$fixture/$asset")" > "$fixture/SHA256SUMS"
expect_failure run_installer
[ "$("$install_dir/reconc")" = "sentinel" ] \
  || fail "missing manifest entry replaced the installed binary"

hash=$(sha256_file "$fixture/$asset")
printf '%s  %s\n%s  %s\n' "$hash" "$asset" "$hash" "$asset" > "$fixture/SHA256SUMS"
expect_failure run_installer
[ "$("$install_dir/reconc")" = "sentinel" ] \
  || fail "duplicate manifest entry replaced the installed binary"

printf '#!/usr/bin/env sh\nexit 17\n' > "$fixture/$asset"
chmod +x "$fixture/$asset"
printf '%s  %s\n' "$(sha256_file "$fixture/$asset")" "$asset" > "$fixture/SHA256SUMS"
expect_failure run_installer
[ "$("$install_dir/reconc")" = "sentinel" ] \
  || fail "non-executable release payload replaced the installed binary"

# A candidate that publishes bytes and then returns non-zero is never reported
# as success, regardless of whether this is a first install or an upgrade.
cat > "$fixture/$asset" <<SCRIPT
#!/usr/bin/env sh
set -eu
case "\${1:-}" in
  --version) printf '%s\\n' 'reconc ${project_version}' ;;
  install-cli)
    [ "\${2:-}" = "--install-dir" ] && [ -n "\${3:-}" ]
    mkdir -p "\$3"
    cp "\$0" "\$3/reconc"
    chmod +x "\$3/reconc"
    printf '%s\\n' '{"partial":true}'
    exit 23
    ;;
  *) exit 2 ;;
esac
SCRIPT
chmod +x "$fixture/$asset"
printf '%s  %s\n' "$(sha256_file "$fixture/$asset")" "$asset" > "$fixture/SHA256SUMS"
failed_install_dir="$tmp/install-cli-failure"
if failure_output=$(RECONC_TEST_INSTALL_DIR="$failed_install_dir" run_installer 2>&1); then
  fail "first install reported success after install-cli returned non-zero"
fi
printf '%s\n' "$failure_output" | grep -Fq 'ownership receipt may be incomplete' \
  || fail "first-install partial publication lacked exact recovery status"
printf '#!/usr/bin/env sh\nprintf "previous\\n"\n' > "$failed_install_dir/reconc"
chmod +x "$failed_install_dir/reconc"
if failure_output=$(RECONC_TEST_INSTALL_DIR="$failed_install_dir" run_installer 2>&1); then
  fail "upgrade reported success after install-cli returned non-zero"
fi
printf '%s\n' "$failure_output" | grep -Fq 'ownership receipt may be incomplete' \
  || fail "upgrade partial publication lacked exact recovery status"

[ ! -e "$installer_user_home/.reconc/install/receipt.json" ] \
  || fail "installer test escaped its explicit RECONC_HOME isolation"

[ ! -e "$tmp/gh-was-called" ] || fail "installer called the GitHub CLI"

printf 'release-trust: ok (real release target: %ss)\n' "$release_build_seconds"
