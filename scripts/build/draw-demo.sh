#!/usr/bin/env bash
# Draws assets/demo/reconc-demo.svg from a real run of `reconc demo`.
# Usage: scripts/build/draw-demo.sh [--check]
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
work="$(mktemp -d "${TMPDIR:-/tmp}/reconc-draw.XXXXXX")"
trap 'rm -rf "${work:?}"' EXIT

cd "$root"
go build -trimpath -o "$work/reconc" ./cmd/reconc
NO_COLOR=1 "$work/reconc" demo > "$work/demo.txt"
go run ./scripts/build/readme-demo --root "$root" "$@" < "$work/demo.txt"
