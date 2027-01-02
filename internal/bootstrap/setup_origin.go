package bootstrap

import (
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/semver"
)

// lastSeparatedSetup is the last release that wrote a blank line before its block and the
// header of the Codex features above it. Nothing in the file says so.
const lastSeparatedSetup = "0.14.0"

const (
	codexConfigPath          = ".codex/config.toml"
	codexActivationComponent = "hook-activation:codex"
)

// setupOrigin is what the local records of a setup prove about the files around a block.
type setupOrigin struct {
	created   map[string]bool
	separated bool
}

// readSetupOrigin reads every valid local plan. An upgrade renews the committed receipt and
// leaves the plan of the first setup as it was. A clone has none, so it proves no creation.
func readSetupOrigin(root string, receipt *RepositoryReceipt) setupOrigin {
	origin := setupOrigin{created: map[string]bool{}, separated: writesSeparator(receipt.ProductVersion)}
	paths, err := filepath.Glob(filepath.Join(root, ".reconc", "bootstrap-plan-*.json"))
	if err != nil {
		return origin
	}
	for _, path := range paths {
		plan, err := LoadPlan(path)
		if err != nil || plan.RepoRoot != root {
			continue
		}
		if _, _, err := loadInstallReceipt(plan); err != nil {
			continue
		}
		origin.separated = origin.separated || writesSeparator(plan.ProductVersion)
		for _, action := range plan.Actions {
			if action.State == ActionCreate {
				origin.created[action.Path] = true
			}
		}
	}
	return origin
}

// writesSeparator compares releases. A development build has no version to compare.
func writesSeparator(version string) bool {
	writer, err := semver.Parse(version)
	last, lastErr := semver.Parse(lastSeparatedSetup)
	return err == nil && lastErr == nil && semver.Compare(writer, last) <= 0
}

// restore takes back what the setup wrote outside of its block, and the whole file if the
// setup created it and nothing else came in.
func (origin setupOrigin) restore(block ManagedBlock, mutation *removalMutation) {
	rest := string(mutation.after)
	head := ""
	switch block.Component {
	case "agent-doc":
		head = documentHead(agentDocumentTitle)
	case "documentation":
		head = documentHead(documentationTitle)
	case "ignore-policy", codexActivationComponent:
	default:
		return
	}
	created := origin.created[block.Path]
	if created && strings.ReplaceAll(rest, "\r\n", "\n") == head {
		mutation.remove, mutation.after = true, nil
		return
	}
	if !origin.separated {
		return
	}
	at := strings.Index(string(mutation.before), block.BlockStart)
	if at < 0 || at > len(rest) || rest[:at] != string(mutation.before[:at]) {
		return
	}
	before, after := rest[:at], rest[at:]
	if head != "" && strings.ReplaceAll(before, "\r\n", "\n") == head {
		// The blank line belongs to the title that the setup wrote.
		return
	}
	if block.Component == codexActivationComponent {
		var written bool
		if before, written = withoutFeaturesHeader(before, after); !written {
			return
		}
	}
	before = withoutBlankLine(before)
	mutation.after = []byte(before + after)
	mutation.remove = created && before+after == ""
}

// withoutBlankLine removes one blank line at the end, never the end of a written line.
func withoutBlankLine(text string) string {
	for _, ending := range []string{"\r\n", "\n"} {
		if rest, found := strings.CutSuffix(text, ending); found {
			if strings.HasSuffix(rest, "\n") {
				return rest
			}
			return text
		}
	}
	return text
}

// withoutFeaturesHeader removes the header that an earlier setup wrote directly above its
// block at the end of the file. A table that holds anything keeps it.
func withoutFeaturesHeader(before, after string) (string, bool) {
	if next := strings.TrimSpace(after); next != "" && !strings.HasPrefix(next, "[") {
		return before, false
	}
	for _, ending := range []string{"\r\n", "\n"} {
		rest, found := strings.CutSuffix(before, hooks.CodexFeaturesHeader+ending)
		if found && (rest == "" || withoutBlankLine(rest) != rest) {
			return rest, true
		}
	}
	return before, false
}
