package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The parent stands for a home directory with a global CLAUDE.md.
func TestCommandsStayInTheRepositoryTheyStartIn(t *testing.T) {
	parent := t.TempDir()
	repository := filepath.Join(parent, "code", "new")
	if output, err := exec.Command("git", "init", "-q", repository).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
	if err := os.WriteFile(filepath.Join(parent, "CLAUDE.md"), []byte("Global.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repository)
	for _, arguments := range [][]string{{"hook", "install", "claude-code", "."}, {"refresh"}, {"hook", "uninstall", "claude-code", "."}} {
		var stdout, stderr bytes.Buffer
		// Only the place matters: refresh has nothing to compile here.
		err := Run(arguments, "test", &stdout, &stderr)
		entries, readErr := os.ReadDir(parent)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if len(entries) != 2 {
			t.Fatalf("%v wrote into the parent directory: %v (%v)", arguments, entries, err)
		}
		if len(arguments) > 1 && arguments[1] == "install" {
			if _, err := os.Stat(filepath.Join(repository, ".claude", "settings.json")); err != nil {
				t.Fatalf("install did not write into the repository: %v\n%s%s", err, stdout.String(), stderr.String())
			}
		}
	}
}
