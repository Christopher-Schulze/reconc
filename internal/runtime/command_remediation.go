package runtime

import (
	"strings"

	"reconc.dev/reconc/internal/policy"
)

// AttachStagedCommandRemediation keeps guidance and executable actions bound
// to the staged candidate. It changes no policy decision or evidence inputs.
func AttachStagedCommandRemediation(report *CheckReport) {
	if report == nil {
		return
	}
	report.stagedCommandRemediation = true
	for index := range report.Violations {
		violation := &report.Violations[index]
		if violation.Kind != policy.KindRequireCommandSuccess {
			continue
		}
		previous := violation.RecommendedAction
		violation.RecommendedAction = commandRecommendedAction(violation.RequiredCommands, report.RepoRoot, true)
		boundViolationText(violation)
		if report.NextAction == previous {
			report.NextAction = violation.RecommendedAction
		}
	}
	report.Finalize()
}

func commandRemediationArgv(command, repoRoot string, staged bool) []string {
	if repoRoot == "" {
		repoRoot = "."
	}
	args := []string{"reconc", "exec", repoRoot}
	if staged {
		args = append(args, "--staged")
	}
	return append(args, "--shell", "--", command)
}

// missingCommandsAction advises commands of a rule that combines several
// requirements.
func missingCommandsAction(commands []string, anySuffices bool) string {
	if anySuffices || len(commands) < 2 {
		return commandRecommendedAction(commands, ".", false)
	}
	collector := newViolationTextCollector(maxViolationListBytes, "; ", "commands")
	for _, command := range commands {
		collector.add(renderCommandLine(commandRemediationArgv(command, ".", false)))
	}
	return "Run each of: " + collector.text()
}

// commandRecommendedAction names the first of the commands, any of which is
// enough, so that the text after "Run:" is one command to paste.
func commandRecommendedAction(commands []string, repoRoot string, staged bool) string {
	collector := newViolationTextCollector(maxViolationListBytes, "; ", "commands")
	for _, command := range commands[:min(len(commands), 1)] {
		collector.add(renderCommandLine(commandRemediationArgv(command, repoRoot, staged)))
	}
	return "Run: " + collector.text()
}

// renderCommandLine quotes only what a shell would change.
func renderCommandLine(argv []string) string {
	words := make([]string, len(argv))
	for index, word := range argv {
		if words[index] = word; word == "" || strings.ContainsFunc(word, needsQuotes) {
			words[index] = renderActionArgv([]string{word})
		}
	}
	return strings.Join(words, " ")
}

func needsQuotes(char rune) bool {
	return (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') &&
		!strings.ContainsRune("_-./:=@,+", char)
}
