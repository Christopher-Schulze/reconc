package agentsession

import (
	goruntime "runtime"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/policy"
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

// startNotes are the lines that an agent reads at the start of a session and after its
// context was compacted.
func startNotes(root, runtimeName string, evaluator *runtime.Evaluator) string {
	notes := slices.DeleteFunc([]string{countedRunNote(root, runtimeName, evaluator), handoffNote(root, runtimeName, evaluator), openNotesLine(root, runtimeName)},
		func(note string) bool { return note == "" })
	return strings.Join(notes, "\n")
}

// handoffNote says how work ends with a failing test that is not part of it, if a blocking
// rule allows that and the host sends the last message.
func handoffNote(root, runtimeName string, evaluator *runtime.Evaluator) string {
	if runtimeName != "claude" && runtimeName != "codex" {
		return ""
	}
	compiled, _, err := evaluator.CurrentCompiledPolicyEvaluator(root)
	if err != nil || !slices.ContainsFunc(compiled.CommandSuccessRules(), func(rule policy.Rule) bool { return rule.Mode.IsBlocking() && rule.Handoff }) {
		return ""
	}
	return LeaveOpenNote
}

func plainCommand(command string) bool {
	if len(command) > maxNotedCommand || strings.ContainsAny(command, "|><\n`") {
		return false
	}
	calls := shellcommand.SuccessfulCalls(command)
	return len(calls) == 1 && calls[0].Alone
}
