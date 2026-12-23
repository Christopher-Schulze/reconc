#!/usr/bin/env bash
# Runs every package of the root module once with a bounded number of test
# processes, and does not let the slowest package decide the total time.
#
# Usage: scripts/tests/go-test-all.sh PARALLELISM [go test flags...]
#
# The tests of internal/cli change the environment of their process, so they
# cannot run in parallel within it. With four or more processes the package
# runs in two processes: -run and -skip with the same pattern select each of
# its tests exactly once, also when tests are added or renamed.

set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
[ "$#" -ge 1 ] || { printf 'usage: go-test-all.sh PARALLELISM [go test flags...]\n' >&2; exit 1; }
parallelism=$1
shift
go=${GO:-go}
slow=reconc.dev/reconc/internal/cli
# About half of the time of that package.
pattern='^Test[A-H]'

if [ "$parallelism" -lt 4 ]; then
  exec "$go" test -p="$parallelism" "$@" ./...
fi

listed=$("$go" list ./...)
others=()
while IFS= read -r package; do
  [ "$package" = "$slow" ] || others+=("$package")
done <<<"$listed"
[ "$((${#others[@]} + 1))" -eq "$(printf '%s\n' "$listed" | wc -l)" ] \
  || { printf 'go-test-all: %s is not a package of this module\n' "$slow" >&2; exit 1; }

logs=$(mktemp -d "${TMPDIR:-/tmp}/reconc-go-test-all.XXXXXX")
jobs=()
finish() {
  for job in ${jobs[@]+"${jobs[@]}"}; do kill "$job" 2>/dev/null || true; done
  rm -rf -- "$logs"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

"$go" test -p=1 "$@" -run "$pattern" "$slow" >"$logs/1" 2>&1 & jobs+=("$!")
"$go" test -p=1 "$@" -skip "$pattern" "$slow" >"$logs/2" 2>&1 & jobs+=("$!")
status=0
"$go" test -p="$((parallelism - 2))" "$@" "${others[@]}" || status=1
for index in 0 1; do
  wait "${jobs[$index]}" || status=1
  cat "$logs/$((index + 1))"
done
jobs=()
exit "$status"
