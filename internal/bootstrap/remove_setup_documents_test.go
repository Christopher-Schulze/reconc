package bootstrap

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSetupKeepsEmptyCodexConfigAndPublishesHooks(t *testing.T) {
	root := existingRepository(t, map[string]string{".codex/config.toml": "", ".gitignore": "bin/\n*.json"})
	initWith(t, InitRequest{RepoRoot: root, Hooks: []string{"codex"}, HooksExplicit: true})
	testGit(t, root, "add", "-A")
	for _, path := range []string{"tools/reconc/bin/hook", "tools/reconc/bin/.gitattributes", ".reconc/install.lock.json", ".reconc/policy.lock.json"} {
		testGit(t, root, "ls-files", "--error-unmatch", path)
	}
	if result, err := RemoveSetup(root); err != nil || result.Status != RemovalComplete {
		t.Fatalf("remove: %v %+v", err, result)
	}
	if readTestFile(t, root, ".codex/config.toml") != "" || readTestFile(t, root, ".gitignore") != "bin/\n*.json" {
		t.Fatal("setup changed the original files")
	}
}

func TestRemoveSetupRestoresDocuments(t *testing.T) {
	bootstrapTestHome(t)
	for _, tc := range []struct {
		name, agents, ignore string
	}{
		{"both absent", "", ""},
		{"absent", "# Mine\n", ""},
		{"empty", "", ""},
		{"no final newline", "# Mine", "*.log"},
		{"trailing blanks", "# Mine\r\n\r\n", "vendor/\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			original := map[string]string{}
			if tc.name != "both absent" {
				original["AGENTS.md"] = tc.agents
			}
			if tc.name != "absent" && tc.name != "both absent" {
				original[".gitignore"] = tc.ignore
			}
			for path, body := range original {
				if err := os.WriteFile(filepath.Join(root, path), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			request := InitRequest{RepoRoot: root, Profile: ProfileMinimal, NoHooks: true}
			for range 2 {
				if result, err := Initialize(request, "test-version"); err != nil || result.Status != InitComplete {
					t.Fatalf("setup: %v %+v", err, result)
				}
			}
			if result, err := RemoveSetup(root); err != nil || result.Status != RemovalComplete {
				t.Fatalf("remove: %v %+v", err, result)
			}
			for path, want := range original {
				if got, err := os.ReadFile(filepath.Join(root, path)); err != nil || string(got) != want {
					t.Errorf("%s: got %q, want %q (%v)", path, got, want, err)
				}
			}
			for _, path := range []string{"AGENTS.md", ".gitignore"} {
				if _, existed := original[path]; existed {
					continue
				}
				if _, err := os.Lstat(filepath.Join(root, path)); !os.IsNotExist(err) {
					t.Errorf("generated %s left behind: %v", path, err)
				}
			}
		})
	}
}
