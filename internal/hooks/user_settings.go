package hooks

import (
	"os"
	"path/filepath"
	"strings"
)

// userSettingsVariables name the environment variables that move a host's own settings.
var userSettingsVariables = map[string]string{KindClaudeCode: "CLAUDE_CONFIG_DIR", KindCodex: "CODEX_HOME"}

// UserHome reports whether a repository root is the home directory of the user.
func UserHome(root string) bool {
	home, err := os.UserHomeDir()
	return err == nil && sameEntry(root, home)
}

// UserSettings returns the settings file of a host in this repository if the host reads
// it in every project, because it belongs to the user, as in the home directory or behind
// a link into a dotfiles repository. A hook there calls a wrapper that only exists here.
func UserSettings(kind, root string) string {
	definition, ok := lookupPlatformDefinition(kind)
	if !ok || !definition.Activation.RequiresWrapper {
		return ""
	}
	directory, file, _ := strings.Cut(definition.TargetPath, "/")
	own := []string{}
	if home, err := os.UserHomeDir(); err == nil {
		if sameEntry(root, home) {
			return definition.TargetPath
		}
		own = append(own, filepath.Join(home, directory))
	}
	if configured := os.Getenv(userSettingsVariables[kind]); configured != "" {
		own = append(own, configured)
	}
	for _, settings := range own {
		if sameEntry(filepath.Join(root, directory), settings) ||
			sameEntry(filepath.Join(root, filepath.FromSlash(definition.TargetPath)), filepath.Join(settings, filepath.FromSlash(file))) {
			return definition.TargetPath
		}
	}
	return ""
}

// sameEntry follows links. An entry that does not exist is none.
func sameEntry(one, other string) bool {
	left, err := os.Stat(one)
	if err != nil {
		return false
	}
	right, err := os.Stat(other)
	return err == nil && os.SameFile(left, right)
}
