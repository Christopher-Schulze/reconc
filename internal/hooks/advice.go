package hooks

import (
	"path/filepath"
	"strings"
)

// InPlace reports whether everything that Reconc writes for a host is there. The
// host can still have its hooks turned off or wait for an approval. That is a
// decision of the user and no fault of the repository.
func (report PlatformStatus) InPlace() bool {
	return report.State == StateConfigured || report.State == StateInstalled && !report.remediation.installs()
}

// Skipped reports a complete setup whose hooks the host does not run at the moment.
func (report PlatformStatus) Skipped() bool {
	return report.InPlace() && (report.State == StateInstalled || report.remediation.Disposition != remediationNone)
}

// Hint is what a person has to do in the host after the first setup, where Reconc
// cannot see whether it is done.
func (report PlatformStatus) Hint() string { return report.hint }

// Advice is the remediation on one line, for somebody in the checkout.
func (report PlatformStatus) Advice() string {
	plan := report.remediation
	if plan.Command.Program == "" {
		return plan.Message
	}
	words := append([]string{plan.Command.Program}, plan.Command.Args...)
	for index, word := range words {
		if filepath.IsAbs(word) {
			word = "."
		}
		words[index] = quotePOSIXArgument(word)
	}
	command := "`" + strings.Join(words, " ") + "`"
	if plan.Message == "" {
		return "run " + command
	}
	return plan.Message + " " + command
}

func (plan remediationPlan) installs() bool {
	return plan.Disposition == remediationInstall || plan.Disposition == remediationForceRepair
}
