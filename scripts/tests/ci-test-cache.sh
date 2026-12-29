#!/usr/bin/env bash
# Lets CI use the results of an earlier test run again. go test knows a file that a
# test read by its size and time, and a fresh checkout gives every file a new time.
#
# Usage: scripts/tests/ci-test-cache.sh prepare
#          gives every tracked file and directory a time that only its content
#          decides, and prints the parts of the cache key as name=value.
#        scripts/tests/ci-test-cache.sh age DIRECTORY
#          makes every entry of a restored build cache old.
#        scripts/tests/ci-test-cache.sh prune DIRECTORY
#          removes the entries that no command has used since then.
#
# What go does not see decides which tests run in any case, see RECONC_TEST_FRESH in
# scripts/tests/go-test-all.sh:
#   tools   the programs of the machine that tests start
#   other   the same and every tracked file that is no Go source and no documentation, such as a
#           script or a workflow
#   source  the same and every Go source

set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."

digest() { git hash-object --stdin | cut -c1-16; }

prepare() {
  local tracked tools other source
  [ -z "$(git status --porcelain)" ] || { printf 'ci-test-cache: the checkout has changes\n' >&2; exit 1; }
  # Test runs write here. The directory has to exist before its parent gets a time.
  mkdir -p .build
  git ls-tree -r -t -z HEAD | perl -0ne '
    chomp; my ($head, $path) = split /\t/, $_, 2; my $name = (split / /, $head)[2];
    next if -l $path;
    my $time = 1000000000 + hex(substr($name, 0, 7));
    utime($time, $time, $path) or die "$path: $!\n"'
  touch -t 200109090146.40 .git .build .
  tracked=$(git ls-files -s | grep -Ev $'\t(docs/|\\.github/releases/|.*\\.md$)')
  tools=$(tools | digest)
  other=$({ printf '%s\n' "$tracked" | grep -v '\.go$'; printf '%s\n' "$tools"; } | digest)
  source=$(printf '%s\n%s\n' "$other" "$tracked" | digest)
  printf 'tools=%s\nother=%s\nsource=%s\n' "$tools" "$other" "$source"
}

# tools names what the tests start and go does not know.
tools() {
  printf '%s\n' "${ImageOS:-} ${ImageVersion:-}" "$(uname -sm)"
  go version
  git --version
  node --version
  bun --version
  python3 --version
}

case "${1:-}:$#" in
  prepare:1) prepare ;;
  # Two days: go removes what nobody used for five, and renews what it uses.
  age:2) [ ! -d "$2" ] || find "$2" -type f -print0 | perl -0ne 'chomp; my $time = time - 172800; utime($time, $time, $_) or die "$_: $!\n"' ;;
  prune:2) find "$2" -type f -mtime +0 ! -name trim.txt -delete ;;
  *) printf 'usage: ci-test-cache.sh prepare | age DIRECTORY | prune DIRECTORY\n' >&2; exit 2 ;;
esac
