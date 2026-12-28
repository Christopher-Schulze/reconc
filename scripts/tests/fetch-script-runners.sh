#!/usr/bin/env bash
# Installs the Vitest, Jest and typescript packages that the tests of
# `reconc failures` run, and prints the value for RECONC_TEST_SCRIPT_RUNNERS.
# Reconc itself needs none of them: it uses what a project installed.
# Usage: scripts/tests/fetch-script-runners.sh EMPTY_DIRECTORY
set -euo pipefail

[ "$#" -eq 1 ] && [ -d "$1" ] || { printf 'usage: %s EMPTY_DIRECTORY\n' "$0" >&2; exit 2; }
target="$(cd "$1" && pwd -P)"
printf '{"private":true}\n' > "$target/package.json"
npm install --prefix "$target" --silent --ignore-scripts --no-audit --no-fund --save-exact vitest@5.1.2 jest@30.5.2 typescript@5.9.3 >&2
printf '%s\n' "$target/node_modules"
