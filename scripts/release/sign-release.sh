#!/usr/bin/env bash
# Builds the release of a tag on this machine and prints its signature.
# The release workflow builds the same tag again and publishes it only with a
# signature that matches its own bytes, so the key never leaves this machine.
# Usage: scripts/release/sign-release.sh reconc-vX.Y.Z
set -euo pipefail

fail() {
  printf 'sign-release: %s\n' "$1" >&2
  exit 1
}

[ "$#" -eq 1 ] || fail "usage: $0 reconc-vX.Y.Z"
tag="$1"
[[ "$tag" =~ ^reconc-v[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "not a stable release tag: $tag"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
key="${RECONC_RELEASE_SIGNING_KEY:-$HOME/Library/Application Support/Reconc/release-signing-key}"
[ -f "$key" ] || fail "no signing key at $key"

work="$(mktemp -d "${TMPDIR:-/tmp}/reconc-sign.XXXXXX")"
trap 'rm -rf "${work:?}"' EXIT
git clone --quiet --shared --branch "$tag" "$root" "$work/source" 2>/dev/null \
  || fail "tag $tag does not exist in $root"
printf 'sign-release: building %s\n' "$tag" >&2
if ! RELEASE_TAG="$tag" RECONC_RELEASE_SIGNING_KEY="$key" make -C "$work/source" release > "$work/build.log" 2>&1; then
  tail -n 20 "$work/build.log" >&2
  fail "the build of $tag failed"
fi
cat "$work/source/dist/reconc-${tag#reconc-v}.sig"
