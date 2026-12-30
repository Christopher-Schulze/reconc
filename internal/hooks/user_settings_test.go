package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A hook in the settings of the user would run in every project, but its wrapper only
// exists in the repository it was installed in.
func TestInstallLeavesTheUsersOwnSettingsAlone(t *testing.T) {
	const settings = ".claude/settings.json"
	for _, test := range []struct {
		name, kind string
		arrange    func(t *testing.T, home, repo string) string
		refused    bool
	}{
		{name: "home directory", kind: KindClaudeCode, refused: true, arrange: func(_ *testing.T, home, _ string) string { return home }},
		{name: "home directory of Cursor", kind: KindCursor, refused: true, arrange: func(_ *testing.T, home, _ string) string { return home }},
		{name: "directory linked into a dotfiles repository", kind: KindClaudeCode, refused: true, arrange: func(t *testing.T, home, repo string) string {
			link(t, filepath.Join(repo, ".claude"), filepath.Join(home, ".claude"))
			return repo
		}},
		{name: "file linked into a dotfiles repository", kind: KindClaudeCode, refused: true, arrange: func(t *testing.T, home, repo string) string {
			if err := os.Mkdir(filepath.Join(home, ".claude"), 0o755); err != nil {
				t.Fatal(err)
			}
			link(t, filepath.Join(repo, settings), filepath.Join(home, settings))
			return repo
		}},
		{name: "configured directory", kind: KindClaudeCode, refused: true, arrange: func(t *testing.T, _, repo string) string {
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(repo, ".claude"))
			return repo
		}},
		{name: "another host in the dotfiles repository", kind: KindCursor, arrange: func(t *testing.T, home, repo string) string {
			link(t, filepath.Join(repo, ".claude"), filepath.Join(home, ".claude"))
			return repo
		}},
		{name: "ordinary repository", kind: KindClaudeCode, arrange: func(t *testing.T, home, repo string) string {
			if err := os.Mkdir(filepath.Join(home, ".claude"), 0o755); err != nil {
				t.Fatal(err)
			}
			return repo
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			if err := os.Mkdir(filepath.Join(repo, ".claude"), 0o755); err != nil {
				t.Fatal(err)
			}
			const own = "{\"model\":\"own\"}\n"
			if err := os.WriteFile(filepath.Join(repo, settings), []byte(own), 0o644); err != nil {
				t.Fatal(err)
			}
			root := test.arrange(t, home, repo)
			_, err := Install(test.kind, root, false)
			if (err != nil) != test.refused || err != nil && !strings.Contains(err.Error(), "every project") {
				t.Fatalf("install = %v, want refused %t", err, test.refused)
			}
			_, wrapperErr := os.Lstat(filepath.Join(root, filepath.FromSlash(WrapperPath)))
			body, readErr := os.ReadFile(filepath.Join(repo, settings))
			if test.refused && (wrapperErr == nil || readErr != nil || string(body) != own) {
				t.Fatalf("refused install left traces: wrapper %v, settings %q, %v", wrapperErr, body, readErr)
			}
		})
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
}
