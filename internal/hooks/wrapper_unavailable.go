package hooks

import (
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"strings"
)

const (
	posixInstallCommand      = "curl -fsSL https://github.com/Christopher-Schulze/reconc/releases/latest/download/install.sh | sh"
	powershellInstallCommand = "irm https://github.com/Christopher-Schulze/reconc/releases/latest/download/install.ps1 | iex"
)

// shellReasonPlaceholder stands for the reason inside a decision template. The
// wrapper only inserts its own fixed sentences, which need no JSON escaping.
const shellReasonPlaceholder = "%s"

func shellInstallCommand() string {
	return `reconc_install='` + posixInstallCommand + `'
if [ "${OS:-}" = "Windows_NT" ]; then
  reconc_install='` + powershellInstallCommand + `'
fi
`
}

// shellUnavailable defines reconc_unavailable, which answers an event that no
// Reconc binary can evaluate. The declared error policy of the route decides:
// a guarding route blocks in the form its host reads, Stop blocks once, and
// every other event continues, so a prompt always reaches the agent.
func shellUnavailable() string {
	var stops, prompts, messages []string
	decisions := map[string][]string{}
	var exitCode []string
	for _, name := range RuntimeEvents() {
		route, _ := RuntimeEvent(name)
		if route.ErrorPolicy != FailureBlock {
			if hostShowsSystemMessage(route) {
				messages = append(messages, name)
			} else if route.Event == EventUserPromptSubmit {
				prompts = append(prompts, name)
			}
			continue
		}
		if isStopEvent(route.Event) {
			stops = append(stops, name)
		}
		decision := FailureDecision(route, shellReasonPlaceholder)
		if decision == nil {
			exitCode = append(exitCode, name)
			continue
		}
		// Marshalling a map of strings cannot fail; keys come out sorted.
		body, _ := json.Marshal(decision)
		argument := strings.ReplaceAll(shellQuoted(string(body)), shellReasonPlaceholder, `'"$reconc_reason"'`)
		decisions[argument] = append(decisions[argument], name)
	}
	var script strings.Builder
	script.WriteString(shellInstallCommand())
	script.WriteString(`reconc_unavailable() {
  reconc_reason="Reconc: $1"
  case "$event" in
    __worker_v1__)
      printf '%s\n' "$reconc_reason" >&2
      exit 2
      ;;
    ` + shellPattern(stops) + `)
      # The host marks the first Stop of a turn. Any later or unmarked Stop is
      # released, because nothing the agent does here can restore the binary.
      reconc_first_stop=""
      while IFS= read -r reconc_line || [ -n "$reconc_line" ]; do
        case "$reconc_line" in
          *'"stop_hook_active":false'*|*'"stop_hook_active": false'*|*'"stopHookActive":false'*|*'"stopHookActive": false'*|*'"loop_count":0'*|*'"loop_count": 0'*) reconc_first_stop=1 ;;
        esac
      done
      if [ -z "$reconc_first_stop" ]; then
        printf '%s\n' "$reconc_reason - this session ends unchecked." >&2
        exit 0
      fi
      ;;
  esac
  case "$event" in
`)
	for _, argument := range slices.Sorted(maps.Keys(decisions)) {
		script.WriteString("    " + shellPattern(decisions[argument]) + `)
      printf '%s\n' "$reconc_reason" >&2
      printf '%s\n' `)
		script.WriteString(argument)
		script.WriteString(`
      exit 0
      ;;
`)
	}
	script.WriteString("    " + shellPattern(exitCode) + `)
      printf '%s\n' "$reconc_reason" >&2
      exit 2
      ;;
    ` + shellPattern(messages) + `)
      printf '%s\n' "$reconc_reason - checks are off until then." >&2
      printf '%s\n' '{"systemMessage":"'"$reconc_reason"' - checks are off until then."}'
      exit 0
      ;;
    ` + shellPattern(prompts) + `)
      printf '%s\n' "$reconc_reason - checks are off until then." >&2
      exit 0
      ;;
  esac
  printf '%s\n' "reconc hook wrapper: $1 - this event was not checked." >&2
  exit 0
}
`)
	return script.String()
}

// hostShowsSystemMessage reports the prompt routes of the hosts that display a
// systemMessage. The prompt is the one event per turn that tells the person;
// the others only leave a diagnostic.
func hostShowsSystemMessage(route RuntimeRoute) bool {
	return route.Event == EventUserPromptSubmit && (route.PlatformKind == KindClaudeCode || route.PlatformKind == KindCodex)
}

// shellQuoted returns text as one word of a POSIX shell.
func shellQuoted(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

func shellPattern(names []string) string {
	sort.Strings(names)
	return strings.Join(names, "|")
}
