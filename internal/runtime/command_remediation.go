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
		violation.RecommendedAction = commandRecommendedAction(violation.RequiredCommands, report.RepoRoot, true, true)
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
	action := commandRecommendedAction(commands, ".", false, true)
	if anySuffices || len(commands) == 1 {
		return action
	}
	return strings.Replace(action, "with one of:", "with each of:", 1)
}

func commandRecommendedAction(commands []string, repoRoot string, staged, success bool) string {
	collector := newViolationTextCollector(maxViolationListBytes, "; ", "commands")
	for _, command := range commands {
		args := commandRemediationArgv(command, repoRoot, staged)
		collector.add("reconc exec " + renderActionArgv(args[2:]))
	}
	if staged {
		return "Record index-bound success with one of: " + collector.text() + ". Session history does not prove staged content."
	}
	if success {
		return "Record session success with one of: " + collector.text() + ". Only authoritative exits certify success."
	}
	return "Record command execution with one of: " + collector.text() + "."
}
