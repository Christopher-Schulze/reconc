package repositoryignore

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The wrapper and the lockfile belong into every clone, also where the
// repository ignores each bin directory. What Reconc writes at work does not.
func TestBodyKeepsWhatEveryCloneNeeds(t *testing.T) {
	repo := t.TempDir()
	if output, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("bin/\n[Bb]in/\n*.json\n"+Body()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for path, ignored := range map[string]bool{
		"tools/reconc/bin/hook":              false,
		"tools/reconc/bin/.gitattributes":    false,
		".reconc/policy.lock.json":           false,
		".reconc/install.lock.json":          false,
		"tools/reconc/bin/hook-target":       true,
		"tools/reconc/bin/reconc":            true,
		"tools/reconc/dist/reconc":           true,
		".reconc/reports/latest":             true,
		"AGENTS.md.reconc-candidate-1":       true,
		"AGENTS.md.reconc-remove-candidate-": true,
		"other/bin/hook":                     true,
	} {
		output, err := exec.Command("git", "-C", repo, "check-ignore", "--", path).Output()
		if got := err == nil && strings.TrimSpace(string(output)) == path; got != ignored {
			t.Errorf("%s ignored = %t, want %t", path, got, ignored)
		}
	}
}
