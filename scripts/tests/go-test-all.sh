#!/usr/bin/env bash
# Runs every package of the root module once with a bounded number of test
# processes, and does not let the slowest package decide the total time.
#
# Usage: scripts/tests/go-test-all.sh PARALLELISM [go test flags...]
#
# At the end it says how much processor time the tests took and which packages
# took most of it, and it names every package that needs clearly more than
# scripts/tests/processor-seconds.txt expects. It fails if a test left a process
# behind, and removes what aborted runs left.
#
# The tests of internal/cli change the environment of their process, so they
# cannot run in parallel within it. With four or more processes the package
# runs in two processes: -run and -skip with the same pattern select each of
# its tests exactly once, also when tests are added or renamed.
#
# go test runs only what has no result yet. It does not know what the programs read
# that a test starts, so CI gives two digests, see scripts/tests/ci-test-cache.sh:
# RECONC_TEST_SOURCE for the packages whose tests build or list a program of this
# repository, and RECONC_TEST_OTHER for the rest. As the name of a test that nobody
# has they become a part of every result, and another digest needs a new one.

set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
# go takes the spelling of the directory from here. On a disk that ignores case another
# spelling would be another directory with its own builds and results.
PWD=$(/bin/pwd -P)
export PWD
[ "$#" -ge 1 ] || { printf 'usage: go-test-all.sh PARALLELISM [go test flags...]\n' >&2; exit 1; }
parallelism=$1
shift
go=${GO:-go}
# The tests and the programs that they build take the same settings as a release, so every
# package is compiled once for all of them and not once for each.
export CGO_ENABLED=0
# A test process that takes every core of the machine mostly wakes threads that find nothing to do.
set -- -trimpath -cpu="$parallelism" "$@"
# Without these packages some tests skip.
if [ -z "${RECONC_TEST_TYPESCRIPT:-}${RECONC_TEST_PYTEST:-}${RECONC_TEST_SCRIPT_RUNNERS:-}" ]; then
  if tools=$(./scripts/tests/fetch-test-tools.sh --place); then
    RECONC_TEST_TYPESCRIPT=$(cat "$tools/typescript.txt")
    RECONC_TEST_PYTEST=$(cat "$tools/pytest.txt")
    RECONC_TEST_SCRIPT_RUNNERS=$(cat "$tools/script-runners.txt")
    export RECONC_TEST_TYPESCRIPT RECONC_TEST_PYTEST RECONC_TEST_SCRIPT_RUNNERS
  else
    printf 'go-test-all: the tests with TypeScript, pytest, Vitest and Jest skip; scripts/tests/fetch-test-tools.sh fetches what they need\n' >&2
  fi
fi
slow=reconc.dev/reconc/internal/cli
# About half of the time of that package.
pattern='^Test[A-H]'

# The directories whose tests start go or make on the sources of this repository.
building=$(git ls-files '*_test.go' | xargs grep -lE '"(go|make)", *"(build|run|list)"' | xargs -n1 dirname | sort -u)
other_tests="^${RECONC_TEST_OTHER:-none}\$"
source_tests="^${RECONC_TEST_SOURCE:-none}\$"
builds_program() { grep -Fqx -- "${1#reconc.dev/reconc/}" <<<"$building"; }

roots=/private/tmp/reconc-go-test-
# The lock beside a root holds the number of its test process.
abandoned() {
  local owner=''
  [ ! -f "$1.lock" ] || owner=$(head -c 20 "$1.lock")
  case $owner in ''|*[!0-9]*) return 1 ;; esac
  ! kill -0 "$owner" 2>/dev/null
}
for root in "$roots"*; do
  if [ -d "$root" ] && abandoned "$root"; then
    chmod -R u+w "$root" && rm -rf -- "$root"
  fi
done

# The path never changes, and neither do cached results.
usage=$PWD/.build/test-processor-seconds.txt
mkdir -p .build
: >"$usage"
export RECONC_TEST_USAGE=$usage

report() {
  local seconds
  # In a pipe this would ask a new shell.
  times >"$usage.total"
  seconds=$(tail -n 1 "$usage.total" | tr 'ms' '  ' | awk '{ printf "%.0f", $1 * 60 + $2 + $3 * 60 + $4 }')
  printf 'processor time: %s s in total; the most expensive packages:\n' "$seconds"
  sort -rn "$usage" | head -n 10 | awk '{ printf "  %7.1f s  %s\n", $1, $2 }'
  awk 'NR == FNR { if ($0 !~ /^#/) limit[$2] = $1; next }
    { spent[$2] += $1 }
    END { for (name in spent) if (spent[name] > 1.5 * (name in limit ? limit[name] : 20))
      printf "  LOOK AT %s: %.0f s, expected are about %s s. Find the cause before you go on.\n", name, spent[name], (name in limit ? limit[name] : "20 or less") }' \
    scripts/tests/processor-seconds.txt "$usage"
  # Another checkout can be testing at the same time. Only a process whose test
  # program is gone was left behind.
  local left=0 line root
  while IFS= read -r line; do
    root=${line#*"$roots"}
    root=$roots${root%%[!a-zA-Z0-9_-]*}
    abandoned "$root" || continue
    printf 'go-test-all: this process outlived its test: %s\n' "$line" >&2
    left=1
  done < <(pgrep -fl -- "$roots[a-zA-Z0-9_-]+-[0-9]+" || true)
  return "$left"
}

if [ "$parallelism" -lt 4 ]; then
  status=0
  # So many processors in all: one for each package that runs or is compiled.
  export GOMAXPROCS=1
  "$go" test -p="$parallelism" "$@" ./... || status=1
  report || status=1
  exit "$status"
fi

listed=$("$go" list ./...)
others=()
programs=()
while IFS= read -r package; do
  if [ "$package" = "$slow" ]; then continue; fi
  if builds_program "$package"; then programs+=("$package"); else others+=("$package"); fi
done <<<"$listed"
[ "$((${#others[@]} + ${#programs[@]} + 1))" -eq "$(printf '%s\n' "$listed" | wc -l)" ] \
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

RECONC_TEST_PART=first "$go" test -p=1 "$@" -run "$pattern" -skip "$source_tests" "$slow" >"$logs/1" 2>&1 & jobs+=("$!")
RECONC_TEST_PART=second "$go" test -p=1 "$@" -skip "$pattern|$source_tests" "$slow" >"$logs/2" 2>&1 & jobs+=("$!")
status=0
"$go" test -p="$((parallelism - 2))" "$@" -skip "$other_tests" "${others[@]}" || status=1
"$go" test -p="$((parallelism - 2))" "$@" -skip "$source_tests" "${programs[@]}" || status=1
for index in 0 1; do
  wait "${jobs[$index]}" || status=1
  cat "$logs/$((index + 1))"
done
jobs=()
report || status=1
exit "$status"
