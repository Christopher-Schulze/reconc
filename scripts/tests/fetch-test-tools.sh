#!/usr/bin/env bash
# Keeps the packages that some tests need in one fixed place in the cache directory of the
# user, where scripts/tests/go-test-all.sh finds them. A place that changes would be another
# input of those tests, and go test would run all of them again.
#
# Usage: scripts/tests/fetch-test-tools.sh          fetches what is missing or outdated
#        scripts/tests/fetch-test-tools.sh --place  prints the directory if it is complete
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

case "$(uname -s)" in
  Darwin) cache=$HOME/Library/Caches ;;
  *) cache=${XDG_CACHE_HOME:-$HOME/.cache} ;;
esac
place=$cache/reconc-test-tools
tools="typescript pytest script-runners"
version=$(for tool in $tools; do cat "scripts/tests/fetch-$tool.sh"; done | git hash-object --stdin)

complete() {
  local tool
  [ -f "$place/version" ] && [ "$(cat "$place/version")" = "$version" ] || return 1
  for tool in $tools; do
    [ -s "$place/$tool.txt" ] || return 1
  done
}

case "${1:-}" in
  '') ;;
  --place) complete || exit 1; printf '%s\n' "$place"; exit ;;
  *) printf 'usage: fetch-test-tools.sh [--place]\n' >&2; exit 2 ;;
esac
if complete; then exit; fi
rm -rf -- "${place:?}"
for tool in $tools; do
  mkdir -p "$place/$tool"
  "./scripts/tests/fetch-$tool.sh" "$place/$tool" > "$place/$tool.path"
  mv "$place/$tool.path" "$place/$tool.txt"
done
printf '%s\n' "$version" > "$place/version"
