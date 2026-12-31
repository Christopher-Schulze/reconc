package agentsession

import (
	goruntime "runtime"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/shellcommand"
)

// maxNotedCommand bounds the command that the note repeats.
const maxNotedCommand = 200

// countedRunNote tells the agent which form of a required test run counts, before it
// writes the first one. It is empty without a blocking rule that asks for a passing
// command, for a command that is more than one plain call, and where the shell may not
// know pipefail. It says nothing about the result.
func countedRunNote(root, runtimeName string, evaluator *runtime.Evaluator) string {
	if goruntime.GOOS == "windows" || runtimeName != "claude" && runtimeName != "codex" {
		return ""
	}
	compiled, _, err := evaluator.CurrentCompiledPolicyEvaluator(root)
	if err != nil {
		// Every other hook reports a policy that cannot be read.
		return ""
	}
	for _, rule := range compiled.CommandSuccessRules() {
		index := slices.IndexFunc(rule.Commands, plainCommand)
		if !rule.Mode.IsBlocking() || index < 0 {
			continue
		}
		command := strings.TrimSpace(rule.Commands[index])
		return "Reconc reads the exit status of `" + command + "`. A plain pipe hides it. To shorten the output write `set -o pipefail; " +
			command + " 2>&1 | tail -20`."
	}
	return ""
}

func plainCommand(command string) bool {
	if len(command) > maxNotedCommand || strings.ContainsAny(command, "|><\n`") {
		return false
	}
	calls := shellcommand.SuccessfulCalls(command)
	return len(calls) == 1 && calls[0].Alone
}
