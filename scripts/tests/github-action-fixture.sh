#!/usr/bin/env bash
# Turns a directory into a small repository with a policy and one change, using
# the latest published Reconc release. For the workflow of the GitHub Action.
# Usage: scripts/tests/github-action-fixture.sh DIRECTORY
set -euo pipefail

cd "$1"
[ ! -e .git ] || { printf 'github-action-fixture: %s is already a repository\n' "$1" >&2; exit 1; }
case "$(uname -s)" in Darwin) os=darwin ;; *) os=linux ;; esac
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; *) arch=arm64 ;; esac
releases=https://github.com/Christopher-Schulze/reconc/releases
version="$(curl -fsSL -o /dev/null -w '%{url_effective}' "$releases/latest")"
version="${version##*/reconc-v}"
binary="$(mktemp)"
trap 'rm -f "${binary:?}"' EXIT
curl -fsSL -o "$binary" "$releases/download/reconc-v$version/reconc-$version-$os-$arch"
chmod +x "$binary"

git init -q
git config user.name test
git config user.email test@example.com
mkdir src
printf 'action/\n' > .gitignore
printf 'test -f src/b.txt\n' > check.sh
printf 'a\n' > src/a.txt
cat > .reconc.yml <<'POLICY'
rules:
  - id: tests
    kind: require_command_success
    mode: block
    when_paths: ["src/**"]
    commands: ["sh check.sh"]
    message: Run the tests.
  - id: vendor
    kind: deny_write
    mode: block
    paths: ["vendor/**"]
    message: Do not edit vendored code.
POLICY
"$binary" refresh . > /dev/null
git add -A
git add -f .reconc/policy.lock.json
git commit -qm base
printf 'b\n' > src/b.txt
git add src
git commit -qm change
