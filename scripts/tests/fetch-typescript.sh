#!/usr/bin/env bash
# Fetches the two typescript packages that the tests of `reconc challenge` parse
# with, and prints the value for RECONC_TEST_TYPESCRIPT. Version 7 has another
# interface than the versions before it. Reconc itself needs neither: it uses the
# package that a project installed.
# Usage: scripts/tests/fetch-typescript.sh EMPTY_DIRECTORY
set -euo pipefail

[ "$#" -eq 1 ] && [ -d "$1" ] || { printf 'usage: %s EMPTY_DIRECTORY\n' "$0" >&2; exit 2; }
target="$(cd "$1" && pwd -P)"
platform="$(node -p 'process.platform + "-" + process.arch')"

fetch() {
  local directory="$1" name="$2" version="$3" integrity="$4" actual
  mkdir -p "$directory/node_modules/$name"
  npm pack "$name@$version" --pack-destination "$directory" --json > "$directory/pack.json"
  actual="$(node -p 'JSON.parse(require("fs").readFileSync(process.argv[1], "utf8"))[0].integrity' "$directory/pack.json")"
  [ "$actual" = "$integrity" ] || { printf 'fetch-typescript: %s@%s has another content\n' "$name" "$version" >&2; exit 1; }
  tar -xzf "$directory"/*.tgz -C "$directory/node_modules/$name" --strip-components=1
  rm "$directory"/*.tgz "$directory/pack.json"
}

fetch "$target/classic" typescript 5.9.3 'sha512-jl1vZzPDinLr9eUt3J/t7V6FgNEw9QjvBPdysz9KfQDD41fQrC2Y4vKQdiaUpFT4bXlb1RHhLpp8wtm6M5TgSw=='
fetch "$target/native" typescript 7.1.2 'sha512-cdQgy9zeZD9/O33DgeCRmRCC2Krndfwy28I/iE3smiIe94nXIxVHOHTWDa/uVFOXVjsUlc6IWAgtn7cGAVIEog=='
case "$platform" in
  linux-x64) fetch "$target/native" "@typescript/typescript-$platform" 7.1.2 'sha512-LSv/JtN5OWFCbptROBUlqgGaYF1f7oF8jDCvrZiGIUQJZZEfCWI6QPVzV3L/o8at0PavPSzrjVhfUPdpJvg0cg==' ;;
  darwin-arm64) fetch "$target/native" "@typescript/typescript-$platform" 7.1.2 'sha512-ROVgh8dtipoZEPF/9iT0KXjmSYYqEvJkE0lZ04hCOXuJM7aaZk/cqorkjTTxTg5flNNmgTkinIMKLso7xsqQAA==' ;;
  *) printf 'fetch-typescript: no pinned package for %s\n' "$platform" >&2; exit 1 ;;
esac
printf '%s:%s\n' "$target/classic" "$target/native"
