#!/usr/bin/env bash
# Prints the median time of ten cold and ten warm runs of the GitHub Action in
# the present repository. A cold run downloads the published release.
# Usage: scripts/tests/github-action-time.sh
set -euo pipefail

action="$(cd "$(dirname "${BASH_SOURCE[0]}")/../action" && pwd -P)/run.sh"
work="$(mktemp -d)"
trap 'rm -rf "${work:?}"' EXIT
export RUNNER_TEMP="$work" GITHUB_OUTPUT=/dev/null GITHUB_STEP_SUMMARY=/dev/null
export RECONC_ACTION_REF='' RECONC_INPUT_VERSION='' RECONC_INPUT_BASE='' RECONC_INPUT_HEAD=''
export RECONC_INPUT_RUN_TESTS=false RECONC_INPUT_STRICT=false RECONC_INPUT_SUMMARY=true RECONC_INPUT_ATTEST=false
export RECONC_EVENT_BEFORE='' RECONC_EVENT_PR_BASE='' RECONC_EVENT_PR_HEAD='' RECONC_EVENT_QUEUE_BASE=''
now() { python3 -c 'import time; print(int(time.time() * 1000))'; }

for kind in cold warm; do
  for run in 1 2 3 4 5 6 7 8 9 10; do
    cache="$work/$kind"
    [ "$kind" = warm ] || cache="$work/cold-$run"
    [ "$kind$run" != warm1 ] || RUNNER_TOOL_CACHE="$cache" bash "$action" > /dev/null || true
    start="$(now)"
    RUNNER_TOOL_CACHE="$cache" bash "$action" > /dev/null || true
    printf '%s\n' "$(($(now) - start))" >> "$work/$kind.times"
  done
  sort -n "$work/$kind.times" | awk -v kind="$kind" '{ times[NR] = $1 } END { printf "%s: median %d ms, slowest %d ms\n", kind, (times[5] + times[6]) / 2, times[10] }'
done
