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
# RECONC_TEST_FRESH says which tests run although go has a result for them. With
# "programs" these are the packages whose tests build or list a program of this
# repository, because go does not know what such a command reads. With "all" it is
# every package. Without it go decides alone.

set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
[ "$#" -ge 1 ] || { printf 'usage: go-test-all.sh PARALLELISM [go test flags...]\n' >&2; exit 1; }
parallelism=$1
shift
go=${GO:-go}
slow=reconc.dev/reconc/internal/cli
# About half of the time of that package.
pattern='^Test[A-H]'

# The directories whose tests start go or make on the sources of this repository.
building=$(git ls-files '*_test.go' | xargs grep -lE '"(go|make)", *"(build|run|list)"' | xargs -n1 dirname | sort -u)
fresh=()
case ${RECONC_TEST_FRESH:-} in
  '') ;;
  # The short way below has one call for all packages.
  programs) [ "$parallelism" -ge 4 ] || fresh=(-count=1) ;;
  all) fresh=(-count=1) ;;
  *) printf 'go-test-all: RECONC_TEST_FRESH is all, programs or empty\n' >&2; exit 1 ;;
esac
# is_fresh tells whether the tests of a package have to run in any case.
is_fresh() {
  [ "${RECONC_TEST_FRESH:-}" = programs ] && grep -Fqx -- "${1#reconc.dev/reconc/}" <<<"$building"
}

roots=/private/tmp/reconc-go-test-
# A root carries the number of its test process.
for root in "$roots"*; do
  owner=${root#"$roots"}
  case $owner in *-*) owner=${owner%%-*} ;; *) continue ;; esac
  case $owner in ''|*[!0-9]*) continue ;; esac
  if [ -d "$root" ] && ! kill -0 "$owner" 2>/dev/null; then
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
  local left=0 line owner
  while IFS= read -r line; do
    owner=${line#*"$roots"}
    owner=${owner%%-*}
    case $owner in ''|*[!0-9]*) continue ;; esac
    kill -0 "$owner" 2>/dev/null && continue
    printf 'go-test-all: this process outlived its test: %s\n' "$line" >&2
    left=1
  done < <(pgrep -fl -- "$roots[0-9]+-" || true)
  return "$left"
}

if [ "$parallelism" -lt 4 ]; then
  status=0
  "$go" test -p="$parallelism" "$@" ${fresh[@]+"${fresh[@]}"} ./... || status=1
  report || status=1
  exit "$status"
fi

listed=$("$go" list ./...)
others=()
programs=()
while IFS= read -r package; do
  if [ "$package" = "$slow" ]; then continue; fi
  if is_fresh "$package"; then programs+=("$package"); else others+=("$package"); fi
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

slow_fresh=(${fresh[@]+"${fresh[@]}"})
if is_fresh "$slow"; then slow_fresh=(-count=1); fi
"$go" test -p=1 "$@" ${slow_fresh[@]+"${slow_fresh[@]}"} -run "$pattern" "$slow" >"$logs/1" 2>&1 & jobs+=("$!")
"$go" test -p=1 "$@" ${slow_fresh[@]+"${slow_fresh[@]}"} -skip "$pattern" "$slow" >"$logs/2" 2>&1 & jobs+=("$!")
status=0
"$go" test -p="$((parallelism - 2))" "$@" ${fresh[@]+"${fresh[@]}"} "${others[@]}" || status=1
if [ "${#programs[@]}" -gt 0 ]; then
  "$go" test -p="$((parallelism - 2))" "$@" -count=1 "${programs[@]}" || status=1
fi
for index in 0 1; do
  wait "${jobs[$index]}" || status=1
  cat "$logs/$((index + 1))"
done
jobs=()
report || status=1
exit "$status"
