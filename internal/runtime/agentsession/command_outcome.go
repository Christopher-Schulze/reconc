package agentsession

import (
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/runtime"
)

// commandUnfinished is a session-only outcome: the host reported the call, but
// the process had not ended. Policy evaluation never sees it as a result.
const commandUnfinished = "unfinished"

// unfinishedMarker is set by adapters of hosts that say only in their text that
// a command still runs.
const unfinishedMarker = "reconc_unfinished"

// hostCommandOutcome classifies a command call the host reported as completed.
// Hosts also complete the call when the command only started in the background,
// was moved there after a timeout, or was interrupted.
func hostCommandOutcome(payload *HookPayload) string {
	if payload == nil || !payload.IsCommandTool() {
		return runtime.CommandOutcomeSuccess
	}
	// Claude Code explains an exit code of 1 that some programs use as an
	// answer, such as grep without a match, instead of reporting an error.
	if truthy(payload.ToolResponse["hiddenRunFailure"]) || truthy(payload.ToolResponse["returnCodeInterpretation"]) {
		return runtime.CommandOutcomeFailure
	}
	for _, key := range []string{"backgroundTaskId", "timedOutAfterMs", "backgroundedAfterJob",
		"backgroundedToDeliverMessage", "backgroundedForAgentReport", "interrupted", unfinishedMarker} {
		if truthy(payload.ToolResponse[key]) {
			return commandUnfinished
		}
	}
	// An explicit exit code proves that the process ended.
	if truthy(payload.ToolInput["run_in_background"]) && payload.ExitCode() == nil {
		return commandUnfinished
	}
	return runtime.CommandOutcomeSuccess
}

// wrapperNotFound is what a shell says when a program that only starts another one is not
// installed, such as timeout on macOS.
var wrapperNotFound = lazyregexp.New(`(?m)(?:command not found: |(?:^|[:\s]))(g?timeout|g?stdbuf|caffeinate|g?nice|g?nohup|g?time|g?env|rtk)(?:$|: (?:command )?not found)`)

// missingWrapper reports a command whose wrapper does not exist. The program behind it
// never started, so the run says nothing about the tests.
func missingWrapper(payload *HookPayload) bool {
	if payload == nil || !payload.IsCommandTool() {
		return false
	}
	text := payload.Error
	for _, field := range []string{"stderr", "output", "stdout"} {
		if part, ok := payload.ToolResponse[field].(string); ok {
			text += "\n" + part
		}
	}
	if code := payload.ExitCode(); code != nil && *code != 127 || code == nil && !strings.Contains(text, "127") {
		return false
	}
	for line := range strings.Lines(text) {
		if found := wrapperNotFound.FindStringSubmatch(strings.TrimSpace(line)); found != nil && strings.Contains(line, "not found") {
			return strings.Contains(payload.Command(), found[1])
		}
	}
	return false
}

// truthy accepts what a host may send for a set marker: true, a non-empty
// text, a number, or an object.
func truthy(value interface{}) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return strings.TrimSpace(typed) != ""
	}
	return true
}

// recordedOutcome reports whether a session may hold the outcome.
func recordedOutcome(outcome string) bool {
	return outcome == runtime.CommandOutcomeSuccess || outcome == runtime.CommandOutcomeFailure || outcome == commandUnfinished
}

// settledCommandResults drops results whose process had not ended.
func settledCommandResults(results []CommandResult) []CommandResult {
	settled := make([]CommandResult, 0, len(results))
	for _, result := range results {
		if result.Outcome != commandUnfinished {
			settled = append(settled, result)
		}
	}
	return settled
}

// unfinishedCommands lists the commands whose latest recorded run has not
// ended as far as the host reported.
func unfinishedCommands(results []CommandResult) []string {
	latest := map[string]int{}
	for index, result := range results {
		latest[result.Command] = index
	}
	var commands []string
	for index, result := range results {
		if result.Outcome == commandUnfinished && latest[result.Command] == index {
			commands = append(commands, result.Command)
		}
	}
	return commands
}

// startedCommand spells a command from the repository root, using the
// directory the host reported before the command ran.
func startedCommand(root string, payload *HookPayload) string {
	return locateCommand(root, reportedDirectory(payload), payload.Command())
}

// finishedCommand does the same after the run. The command may have moved the
// host's shell, so a directory change makes the reported one unusable.
func finishedCommand(root string, payload *HookPayload) string {
	command := payload.Command()
	for _, word := range strings.Fields(command) {
		if word == "cd" || word == "pushd" || word == "popd" {
			return command
		}
	}
	return locateCommand(root, reportedDirectory(payload), command)
}

// reportedDirectory is the absolute directory the host names for a command
// call, or "" when it names none.
func reportedDirectory(payload *HookPayload) string {
	base, _ := payload.Raw["cwd"].(string)
	for _, key := range []string{"workdir", "cwd"} {
		value, _ := payload.ToolInput[key].(string)
		if value == "" {
			continue
		}
		if filepath.IsAbs(value) {
			return value
		}
		if filepath.IsAbs(base) {
			return filepath.Join(base, value)
		}
	}
	if filepath.IsAbs(base) {
		return base
	}
	return ""
}

// locateCommand expresses a command that ran in directory as one that runs at
// root. A command at root, or in an unknown directory, keeps its spelling.
func locateCommand(root, directory, command string) string {
	if directory == "" || command == "" || canonicalWriteTarget(directory) == root {
		return command
	}
	for {
		target, rest, moved := cutLeadingDirectory(command)
		if !moved {
			break
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(directory, target)
		}
		directory, command = target, rest
	}
	directory = canonicalWriteTarget(directory)
	relative, err := filepath.Rel(root, directory)
	switch {
	case err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)):
		relative = directory
	case relative == ".":
		return command
	}
	return "cd " + quoteDirectory(filepath.ToSlash(relative)) + " && " + command
}

// cutLeadingDirectory splits `cd DIR && REST` when DIR is literal.
func cutLeadingDirectory(command string) (string, string, bool) {
	remainder, isChange := strings.CutPrefix(command, "cd ")
	if !isChange {
		return "", "", false
	}
	target, rest, chained := strings.Cut(remainder, "&&")
	target, rest = strings.TrimSpace(target), strings.TrimSpace(rest)
	if !chained || rest == "" {
		return "", "", false
	}
	if len(target) >= 2 && (target[0] == '\'' || target[0] == '"') && target[len(target)-1] == target[0] {
		target = target[1 : len(target)-1]
	} else if strings.ContainsAny(target, " \t") {
		return "", "", false
	}
	if target == "" || target[0] == '-' || strings.ContainsAny(target, "~$`*?[]{}'\"\\;|&<>()") {
		return "", "", false
	}
	return target, rest, true
}

func quoteDirectory(directory string) string {
	for _, char := range directory {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("/._-+@", char)) {
			return "'" + strings.ReplaceAll(directory, "'", `'"'"'`) + "'"
		}
	}
	return directory
}
