package hooks

import "strings"

// WrapperPath is the canonical repository-local hook launcher. Agent hook
// artifacts call this stable path and leave binary discovery to one small
// resolver.
const WrapperPath = "tools/reconc/bin/hook"

// WrapperAttributesPath keeps the wrapper a shell script in every checkout. Git for
// Windows writes CRLF line endings by default, and sh does not run such a script.
const WrapperAttributesPath = "tools/reconc/bin/.gitattributes"

// WrapperTargetPath is the optional install-time direct target used by the
// wrapper before invoking its portable recovery resolver.
const WrapperTargetPath = "tools/reconc/bin/hook-target"

// GenerateWrapper returns the version-independent repository-local hook
// launcher. A development binary wins without OS/architecture subprocesses;
// otherwise a stable platform artifact wins. Exactly one compatible versioned
// release artifact is accepted as a migration fallback; multiple matches fail
// closed instead of selecting a version by directory order.
func GenerateWrapper() *Artifact {
	var content strings.Builder
	content.WriteString(`#!/bin/sh
# Managed by Reconc. Repo-local agent hook wrapper.
#
# Usage: tools/reconc/bin/hook <event> [repo] [seconds]
# Reads the agent hook JSON payload from stdin and execs the best available
# repo-local Reconc binary. The final exec keeps hook processes single-layered
# so shells do not remain as idle parents after agent events.

set -eu

event="${1:-}"
repo="${2:-}"
# The host stops waiting after so many seconds.
if [ -n "${3:-}" ]; then
  RECONC_HOOK_SECONDS="$3"
  export RECONC_HOOK_SECONDS
fi

if [ -z "$event" ]; then
  echo "reconc hook wrapper: missing event" >&2
  exit 1
fi

if [ -z "$repo" ]; then
  repo="$(git rev-parse --show-toplevel 2>/dev/null || pwd)"
fi

if [ "${RECONC_HOOK_REPO_RESOLVED:-}" != "1" ] && [ ! -x "$repo/tools/reconc/bin/hook" ]; then
  repo="$(git -C "$repo" rev-parse --show-toplevel 2>/dev/null || printf "%s" "$repo")"
fi

`)
	content.WriteString(shellCandidateTrustFunction() + "\n" + shellPathLookup())
	content.WriteString(`
# A global installation needs nothing below: no repository-local binary can
# match, so the first reconc on PATH runs at once.
case "$event" in
  __worker_v1__|grok-pre-tool-use|grok-stop) ;;
  *)
    if [ ! -e "$repo/tools/reconc/.build" ] && [ ! -e "$repo/.build" ] && [ ! -e "$repo/reconc" ] &&
      [ ! -e "$repo/tools/reconc/bin/hook-target" ] && [ ! -e "$repo/tools/reconc/dist" ] && [ ! -e "$repo/dist" ] &&
      find_path_reconc; then
      exec "$path_reconc" hook runtime "$event" "$repo"
    fi
    ;;
esac

`)
	content.WriteString(shellUnavailable())
	content.WriteString(`
grok_fail_closed() {
  if [ "$event" = "grok-stop" ]; then
    printf '%s\n' '{"decision":"block","reason":"Reconc could not evaluate this Grok Stop. Repair the Reconc binary or hook installation before retrying."}'
  else
    printf '%s\n' '{"decision":"deny","reason":"Reconc could not evaluate this Grok tool call. Repair the Reconc binary or hook installation before retrying."}'
  fi
  exit 0
}

grok_output_is_single_line() {
  case "$1" in
    *'
'*) return 1 ;;
  esac
  if printf '%s' "$1" | LC_ALL=C grep -q '[[:cntrl:]]'; then
    return 1
  fi
}

grok_pre_tool_decision_valid() {
  [ "$1" != '{"decision":"allow"}' ] || return 0
  grok_output_is_single_line "$1" || return 1
  printf '%s\n' "$1" | grep -Eq '^\{"decision":"deny","reason":"([^"\\]|\\(["\\/bfnrt]|u[0-9A-Fa-f]{4}))*"\}$'
}

grok_stop_decision_valid() {
  grok_output_is_single_line "$1" || return 1
  printf '%s\n' "$1" | grep -Eq '^\{"decision":"block","reason":"([^"\\]|\\(["\\/bfnrt]|u[0-9A-Fa-f]{4}))+"\}$'
}

run_reconc_hook() {
  reconc_binary="$1"
  if [ "$event" = "__worker_v1__" ]; then
    exec "$reconc_binary" hook worker
  fi
  if [ "$event" = "grok-pre-tool-use" ] || [ "$event" = "grok-stop" ]; then
    set +e
    if [ "$event" = "grok-pre-tool-use" ]; then
      grok_output=$("$reconc_binary" hook grok-pre-tool-guard "$repo")
    else
      grok_output=$("$reconc_binary" hook runtime grok-stop "$repo")
    fi
    grok_status=$?
    set -e
    if [ "$grok_status" -ne 0 ]; then
      grok_fail_closed
    fi
    if [ "$event" = "grok-stop" ]; then
      if [ -z "$grok_output" ]; then
        exit 0
      fi
      grok_stop_decision_valid "$grok_output" || grok_fail_closed
    else
      if [ -z "$grok_output" ]; then
        grok_fail_closed
      fi
      grok_pre_tool_decision_valid "$grok_output" || grok_fail_closed
    fi
    printf '%s\n' "$grok_output"
    exit 0
  fi
  exec "$reconc_binary" hook runtime "$event" "$repo"
}

for dev_reconc in "$repo/tools/reconc/.build/bin/reconc" "$repo/.build/bin/reconc" "$repo/reconc"; do
  if reconc_candidate_trusted "$dev_reconc"; then
    run_reconc_hook "$dev_reconc"
  fi
done

reconc_target=""
target_receipt="$repo/tools/reconc/bin/hook-target"
if [ -f "$target_receipt" ] && [ ! -L "$target_receipt" ]; then
  if exec 3< "$target_receipt"; then
    # shellcheck disable=SC2034 # The second read detects an unexpected extra line.
    if IFS= read -r reconc_target <&3 && ! IFS= read -r reconc_target_extra <&3; then
      case "$reconc_target" in
        tools/reconc/dist/reconc-darwin-amd64|tools/reconc/dist/reconc-darwin-arm64|tools/reconc/dist/reconc-linux-amd64|tools/reconc/dist/reconc-linux-arm64|tools/reconc/dist/reconc-windows-amd64.exe) ;;
        *) reconc_target="" ;;
      esac
    else
      reconc_target=""
    fi
    exec 3<&-
  fi
fi
if [ -n "$reconc_target" ]; then
  # A checkout shared with another platform may carry its pin. Identify the
  # host without a subprocess; an unknown host skips the pin for the resolver.
  reconc_host_os=""
  if [ "${OS:-}" = "Windows_NT" ]; then
    reconc_host_os="windows"
  elif [ -d /proc/self ]; then
    reconc_host_os="linux"
  elif [ -d /System/Library/CoreServices ]; then
    reconc_host_os="darwin"
  fi
  reconc_host_machine="${HOSTTYPE:-}"
  if [ -z "$reconc_host_machine" ] && [ -r /proc/sys/kernel/arch ]; then
    IFS= read -r reconc_host_machine < /proc/sys/kernel/arch || reconc_host_machine=""
  fi
  case "$reconc_host_os/$reconc_host_machine" in
    darwin/arm64|darwin/aarch64) reconc_host_target="tools/reconc/dist/reconc-darwin-arm64" ;;
    darwin/x86_64|darwin/amd64) reconc_host_target="tools/reconc/dist/reconc-darwin-amd64" ;;
    linux/arm64|linux/aarch64) reconc_host_target="tools/reconc/dist/reconc-linux-arm64" ;;
    linux/x86_64|linux/amd64) reconc_host_target="tools/reconc/dist/reconc-linux-amd64" ;;
    windows/x86_64|windows/amd64) reconc_host_target="tools/reconc/dist/reconc-windows-amd64.exe" ;;
    *) reconc_host_target="" ;;
  esac
  if [ "$reconc_target" != "$reconc_host_target" ]; then
    reconc_target=""
  fi
fi
if [ -n "$reconc_target" ]; then
  direct_reconc="$repo/$reconc_target"
  if reconc_candidate_trusted "$direct_reconc"; then
    run_reconc_hook "$direct_reconc"
  fi
fi

`)
	content.WriteString(shellLazyBinaryResolver())
	content.WriteString(`
for reconc_dir in "$repo/tools/reconc/dist" "$repo/dist"; do
  resolve_status=0
  resolve_reconc_dir "$reconc_dir" || resolve_status=$?
  if [ "$resolve_status" -eq 0 ]; then
    run_reconc_hook "$resolved_reconc"
  fi
  if [ "$resolve_status" -eq 2 ]; then
    reconc_unavailable "several Reconc binaries fit this machine; keep one under tools/reconc/dist"
  fi
done

if find_path_reconc; then
  run_reconc_hook "$path_reconc"
fi

reconc_unavailable "no executable Reconc binary found. Install it: $reconc_install"
`)
	return &Artifact{Kind: "hook-wrapper", TargetPath: WrapperPath, Executable: true, Content: content.String()}
}

// shellPathLookup defines find_path_reconc, which sets path_reconc to what
// `command -v reconc` selects, the first executable regular file on PATH,
// without the subshell a command substitution forks on every hook event. A
// package manager may link that file; whoever controls PATH controls the target
// as well, so only repository-local candidates refuse links. The
// default installation directory follows PATH, because a desktop application
// does not inherit the PATH a login shell sets.
func shellPathLookup() string {
	return `find_path_reconc() {
  path_reconc=""
  reconc_path_rest="${PATH:-}"
  if [ -n "$reconc_path_rest" ]; then
    reconc_path_rest="$reconc_path_rest:"
  fi
  if [ -n "${HOME:-}" ]; then
    reconc_path_rest="$reconc_path_rest$HOME/.local/bin:"
  fi
  while [ -n "$reconc_path_rest" ]; do
    path_reconc="${reconc_path_rest%%:*}"
    reconc_path_rest="${reconc_path_rest#*:}"
    path_reconc="${path_reconc:-.}/reconc"
    if [ -f "$path_reconc" ] && [ -x "$path_reconc" ]; then
      return 0
    fi
    if [ "${OS:-}" = "Windows_NT" ] && [ -f "$path_reconc.exe" ] && [ -x "$path_reconc.exe" ]; then
      path_reconc="$path_reconc.exe"
      return 0
    fi
  done
  path_reconc=""
  return 1
}
`
}

func shellCandidateTrustFunction() string {
	return `reconc_candidate_trusted() {
  [ -f "$1" ] && [ ! -L "$1" ] && [ -x "$1" ]
}
`
}

// shellBinaryResolver detects the host platform and defines
// resolve_reconc_dir for the git pre-commit hook.
func shellBinaryResolver() string {
	return shellPlatformDetection() + "\n" + shellDirectoryResolver()
}

// shellLazyBinaryResolver is shellBinaryResolver for the hook wrapper: the
// platform is detected only when a repo-local binary directory exists, so a
// global installation reaches PATH without spawning uname.
func shellLazyBinaryResolver() string {
	return `# The platform only selects a binary in a repo-local binary directory.
reconc_os=""
reconc_arch=""
reconc_ext=""
if [ -d "$repo/tools/reconc/dist" ] || [ -d "$repo/dist" ]; then
` + indentShellBlock(shellPlatformDetection()) + `fi

` + shellDirectoryResolver()
}

// indentShellBlock indents every non-empty line of block by two spaces.
func indentShellBlock(block string) string {
	var indented strings.Builder
	for _, line := range strings.SplitAfter(block, "\n") {
		if line != "" && line != "\n" {
			indented.WriteString("  ")
		}
		indented.WriteString(line)
	}
	return indented.String()
}

func shellPlatformDetection() string {
	return `reconc_uname="$(uname -sm)"
case "$reconc_uname" in
  Darwin*) reconc_os="darwin" ;;
  Linux*) reconc_os="linux" ;;
  CYGWIN*|MINGW*|MSYS*) reconc_os="windows" ;;
  *) reconc_os="" ;;
esac

case "$reconc_uname" in
  *arm64|*aarch64) reconc_arch="arm64" ;;
  *x86_64|*amd64) reconc_arch="amd64" ;;
  *) reconc_arch="" ;;
esac

reconc_ext=""
if [ "$reconc_os" = "windows" ]; then
  reconc_ext=".exe"
fi
`
}

func shellDirectoryResolver() string {
	return `resolve_reconc_dir() {
  resolved_reconc=""
  if [ -z "$reconc_os" ] || [ -z "$reconc_arch" ]; then
    return 1
  fi
  reconc_dir="$1"
  stable_reconc="$reconc_dir/reconc-$reconc_os-$reconc_arch$reconc_ext"
  if reconc_candidate_trusted "$stable_reconc"; then
    resolved_reconc="$stable_reconc"
    return 0
  fi
  reconc_matches=0
  for reconc_candidate in "$reconc_dir"/reconc-*-"${reconc_os}-${reconc_arch}${reconc_ext}"; do
    if ! reconc_candidate_trusted "$reconc_candidate"; then
      continue
    fi
    reconc_matches=$((reconc_matches + 1))
    resolved_reconc="$reconc_candidate"
  done
  if [ "$reconc_matches" -gt 1 ]; then
    echo "reconc binary resolution is ambiguous under $reconc_dir for $reconc_os/$reconc_arch" >&2
    echo "install the stable reconc-$reconc_os-$reconc_arch$reconc_ext artifact or keep exactly one versioned candidate" >&2
    return 2
  fi
  [ "$reconc_matches" -eq 1 ]
}
`
}

// GenerateWrapperAttributes returns the Git attributes of the wrapper.
func GenerateWrapperAttributes() *Artifact {
	return &Artifact{
		Kind: "hook-wrapper-attributes", TargetPath: WrapperAttributesPath,
		Content: "# sh does not run a script with CRLF line endings.\nhook text eol=lf\n",
	}
}
