package bootstrap

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/runtime"
)

func existingRepository(t *testing.T, files map[string]string) string {
	t.Helper()
	bootstrapTestHome(t)
	repo := t.TempDir()
	writeBootstrapTestFile(t, repo, ".gitignore", "node_modules/\n", 0o644)
	if err := os.Mkdir(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, body := range files {
		// A umask of 002 is the default on several Linux distributions.
		writeBootstrapTestFile(t, repo, path, body, 0o664)
		if err := os.Chmod(filepath.Join(repo, path), 0o664); err != nil {
			t.Fatal(err)
		}
	}
	testGit(t, repo, "init", "-q")
	testGit(t, repo, "config", "user.name", "t")
	testGit(t, repo, "config", "user.email", "t@example.com")
	return repo
}

func testGit(t *testing.T, repo string, args ...string) {
	t.Helper()
	if output, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

func initializeTwice(t *testing.T, repo string) *InitReport {
	t.Helper()
	first, err := Initialize(InitRequest{RepoRoot: repo}, "test-version")
	if err != nil || first.Status != InitComplete || len(first.Candidates) != 0 {
		t.Fatalf("init: %v\n%+v", err, first)
	}
	before := bootstrapTreeSnapshot(t, repo)
	second, err := Initialize(InitRequest{RepoRoot: repo}, "test-version")
	if err != nil || second.Status != InitComplete || second.Changed {
		t.Fatalf("second init: %v\n%+v", err, second)
	}
	if after := bootstrapTreeSnapshot(t, repo); strings.Join(before, "\n") != strings.Join(after, "\n") {
		t.Fatal("second init changed the repository")
	}
	if err := runtime.ValidatePolicyLockfile(repo); err != nil {
		t.Fatal(err)
	}
	return first
}

func TestInitializeKeepsExistingHostSettings(t *testing.T) {
	repo := existingRepository(t, map[string]string{
		".claude/settings.json": `{"permissions":{"allow":["Bash(ls:*)"]},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`,
		".codex/config.toml":    "model = \"x\"\n\n[features]\nweb = true\n",
	})
	initializeTwice(t, repo)
	settings := readTestFile(t, repo, ".claude/settings.json")
	var decoded struct {
		Permissions struct{ Allow []string }
		Hooks       map[string]json.RawMessage
	}
	if err := json.Unmarshal([]byte(settings), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Permissions.Allow) != 1 || !strings.Contains(string(decoded.Hooks["Stop"]), "say done") || !strings.Contains(string(decoded.Hooks["Stop"]), "claude-stop") {
		t.Fatalf("merged settings:\n%s", settings)
	}
	if codex := readTestFile(t, repo, ".codex/config.toml"); !strings.HasPrefix(codex, "model = \"x\"") || !strings.Contains(codex, "web = true") || !strings.Contains(codex, "hooks = true") {
		t.Fatalf("Codex settings:\n%s", codex)
	}
	writeBootstrapTestFile(t, repo, ".claude/settings.json", strings.Replace(settings, "Bash(ls:*)", "Bash(cat:*)", 1), 0o600)
	if err := os.Chmod(filepath.Join(repo, ".claude/settings.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	initializeTwice(t, repo)

	plan, err := BuildSyncPlan(repo, "next-version")
	if err != nil {
		t.Fatal(err)
	}
	report, err := ApplySyncPlan(plan, plan.PlanDigest, "next-version")
	if err != nil || report.Status != SyncComplete {
		t.Fatalf("sync: %v\n%+v", err, report)
	}
	if synced := readTestFile(t, repo, ".claude/settings.json"); !strings.Contains(synced, "say done") || !strings.Contains(synced, "Bash(cat:*)") {
		t.Fatalf("sync lost user settings:\n%s", synced)
	}
}

func TestInitializeRefusesToReplaceUnreadableSettings(t *testing.T) {
	repo := existingRepository(t, map[string]string{".claude/settings.json": "{broken"})
	report, err := Initialize(InitRequest{RepoRoot: repo}, "test-version")
	if err != nil || report.Status != InitDrift || readTestFile(t, repo, ".claude/settings.json") != "{broken" || readTestFile(t, repo, ".gitignore") != "node_modules/\n" {
		t.Fatalf("init: %v\n%+v", err, report)
	}
}

func TestInitializeKeepsForeignGitHooks(t *testing.T) {
	for _, test := range []struct{ name, hooksPath, config, named string }{
		{"Husky", ".husky/_", "", ".husky/pre-commit"},
		{"core.hooksPath", "hooks", "", "hooks"},
		{"existing pre-commit", "", "", ".git/hooks/pre-commit"},
		{"Lefthook", "", "lefthook.yml", "to lefthook.yml"},
		{"Lefthook below .config", "", ".config/lefthook.toml", "to .config/lefthook.toml"},
		{"pre-commit", "", ".pre-commit-config.yaml", "to .pre-commit-config.yaml"},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := map[string]string{}
			if test.config != "" {
				files[test.config] = "repos: []\n"
			}
			repo := existingRepository(t, files)
			const foreign = "#!/bin/sh\necho foreign\n"
			if test.hooksPath != "" {
				testGit(t, repo, "config", "core.hooksPath", test.hooksPath)
			} else {
				writeBootstrapTestFile(t, repo, ".git/hooks/pre-commit", foreign, 0o755)
			}
			report := initializeTwice(t, repo)
			if notes := strings.Join(report.Notes, "\n"); !strings.Contains(notes, test.named) || !strings.Contains(notes, "reconc ci . --staged") {
				t.Fatalf("notes: %s", notes)
			}
			if strings.Join(report.Hooks, ",") != "claude-code" {
				t.Fatalf("hooks: %v", report.Hooks)
			}
			body, err := os.ReadFile(filepath.Join(repo, ".git/hooks/pre-commit"))
			if test.hooksPath == "" && string(body) != foreign || test.hooksPath != "" && !os.IsNotExist(err) {
				t.Fatalf("pre-commit: %q %v", body, err)
			}
			before := bootstrapTreeSnapshot(t, repo)
			if _, err := Initialize(InitRequest{RepoRoot: repo, Hooks: []string{hooks.KindGitPreCommit}, HooksExplicit: true}, "test-version"); err == nil || !strings.Contains(err.Error(), test.named) {
				t.Fatalf("explicit foreign hook: %v", err)
			}
			if after := bootstrapTreeSnapshot(t, repo); strings.Join(before, "\n") != strings.Join(after, "\n") {
				t.Fatalf("refused hook left files:\n%v\n%v", before, after)
			}
		})
	}
}

func TestInitializeSupportsLinkedEntryDocuments(t *testing.T) {
	for _, test := range []struct{ link, target string }{{"AGENTS.md", "CLAUDE.md"}, {"CLAUDE.md", "AGENTS.md"}} {
		t.Run(test.link, func(t *testing.T) {
			repo := existingRepository(t, map[string]string{test.target: "# Rules\n"})
			if err := os.Symlink(test.target, filepath.Join(repo, test.link)); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			initializeTwice(t, repo)
			if !strings.HasPrefix(readTestFile(t, repo, test.target), "# Rules\n") {
				t.Fatal("document lost its content")
			}
			// A link that stops pointing at a judged document is no longer safe
			// to skip.
			writeBootstrapTestFile(t, repo, "elsewhere.md", "# Other\n", 0o644)
			if err := os.Remove(filepath.Join(repo, test.link)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("elsewhere.md", filepath.Join(repo, test.link)); err != nil {
				t.Fatal(err)
			}
			if err := runtime.ValidatePolicyLockfile(repo); err == nil {
				t.Fatal("a redirected entry document was ignored")
			}
		})
	}
	repo := existingRepository(t, map[string]string{"docs/rules.md": "# Rules\n"})
	if err := os.Symlink("docs/rules.md", filepath.Join(repo, "AGENTS.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	before := bootstrapTreeSnapshot(t, repo)
	if report, err := Initialize(InitRequest{RepoRoot: repo}, "test-version"); err == nil || report.Status != InitRefused || !strings.Contains(err.Error(), "link it to CLAUDE.md") {
		t.Fatalf("init: %v\n%+v", err, report)
	}
	if after := bootstrapTreeSnapshot(t, repo); strings.Join(before, "\n") != strings.Join(after, "\n") {
		t.Fatal("refused init changed the repository")
	}
}

func readTestFile(t *testing.T, repo, path string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(repo, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestInitializeMergesIntoEmptyHostSettings(t *testing.T) {
	for path, body := range map[string]string{
		".claude/settings.json": "{}\n",
		".codex/hooks.json":     `{"hooks":{}}`,
		".cursor/hooks.json":    `{"version":1,"hooks":{}}`,
	} {
		t.Run(path, func(t *testing.T) {
			repo := existingRepository(t, map[string]string{path: body})
			initializeTwice(t, repo)
			if settings := readTestFile(t, repo, path); !strings.Contains(settings, hooks.WrapperPath) {
				t.Fatalf("%s has no Reconc hook:\n%s", path, settings)
			}
		})
	}
}

// A template such as VisualStudio.gitignore ignores every bin directory. The
// hook wrapper must reach other clones all the same.
func TestInitializeKeepsHookWrapperCommittable(t *testing.T) {
	for _, ignored := range []string{"bin/", "[Bb]in/", "**/bin/*"} {
		t.Run(ignored, func(t *testing.T) {
			repo := existingRepository(t, map[string]string{".gitignore": ignored + "\n"})
			report := initializeTwice(t, repo)
			testGit(t, repo, "add", "-A")
			testGit(t, repo, "ls-files", "--error-unmatch", hooks.WrapperPath)
			if notes := strings.Join(report.Notes, "\n"); strings.Contains(notes, "Git ignores") {
				t.Fatalf("notes: %s", notes)
			}
		})
	}
	repo := existingRepository(t, map[string]string{".gitignore": ".claude/\n"})
	if notes := strings.Join(initializeTwice(t, repo).Notes, "\n"); !strings.Contains(notes, "Git ignores .claude/settings.json") {
		t.Fatalf("notes: %s", notes)
	}
}

// Removing the setup must not leave hook entries that call the removed wrapper:
// Claude Code refuses every tool when such a hook fails.
func TestRemoveTakesItsEntriesOutOfHostSettings(t *testing.T) {
	const own = `{"model":"x","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`
	repo := existingRepository(t, map[string]string{".claude/settings.json": own, ".codex/hooks.json": "{}\n"})
	report := initializeTwice(t, repo)
	plan, err := LoadPlan(filepath.Join(repo, *report.PlanPath))
	if err != nil {
		t.Fatal(err)
	}
	removal, err := Remove(plan)
	if err != nil || removal.Status != RemovalComplete {
		t.Fatalf("remove: %v\n%+v", err, removal)
	}
	for _, path := range []string{".claude/settings.json", ".codex/hooks.json"} {
		if settings := readTestFile(t, repo, path); strings.Contains(settings, "reconc") {
			t.Errorf("%s still calls Reconc:\n%s", path, settings)
		}
	}
	if settings := readTestFile(t, repo, ".claude/settings.json"); !strings.Contains(settings, "say done") || !strings.Contains(settings, `"model"`) {
		t.Errorf("settings of the user are gone:\n%s", settings)
	}
}

// Hooks that were installed after the setup call the same wrapper. A settings
// file that never had one is none of Reconc's business, whatever it holds.
func TestRemoveCoversHooksInstalledAfterTheSetup(t *testing.T) {
	const commented = "// my hooks\n{\"version\":1}\n"
	repo := existingRepository(t, map[string]string{".claude/settings.json": "{}\n"})
	report := initializeTwice(t, repo)
	if err := os.MkdirAll(filepath.Join(repo, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".cursor", "hooks.json"), []byte(commented), 0o644); err != nil {
		t.Fatal(err)
	}
	writeBootstrapTestFile(t, repo, ".kilo/plugin/reconc.js", "// my own reconc helper\n", 0o644)
	for _, kind := range []string{hooks.KindOpenCode, hooks.KindDSH, hooks.KindPi} {
		if _, err := hooks.Install(kind, repo, false); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := LoadPlan(filepath.Join(repo, *report.PlanPath))
	if err != nil {
		t.Fatal(err)
	}
	removal, err := Remove(plan)
	if err != nil || removal.Status != RemovalComplete {
		t.Fatalf("remove: %v\n%+v", err, removal)
	}
	if settings := readTestFile(t, repo, ".cursor/hooks.json"); settings != commented {
		t.Errorf("a file without a Reconc hook changed: %s", settings)
	}
	_ = filepath.WalkDir(repo, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			if entry != nil && entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return err
		}
		if body, err := os.ReadFile(path); err != nil || strings.Contains(string(body), hooks.WrapperPath) {
			t.Errorf("%s still calls the removed wrapper: %v", path, err)
		}
		return nil
	})
}

// The default pack protects build output. Where Git tracks it, a build changes it too.
func TestInitializeTellsAboutCommittedBuildOutput(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"tracked": {"generated/api.go": "package generated\n", "web/dist/app.js": "x\n", "go.mod": "module x\n"},
		"none":    {"src/api.go": "package src\n", "scripts/build/run.sh": "x\n"},
	} {
		repo := existingRepository(t, files)
		testGit(t, repo, "add", "-A")
		testGit(t, repo, "commit", "-qm", "files")
		report, err := Initialize(InitRequest{RepoRoot: repo, NoTests: true}, "test-version")
		if err != nil {
			t.Fatal(err)
		}
		notes := strings.Join(report.Notes, "\n")
		if told := strings.Contains(notes, "Git tracks generated/api.go, which the pack default protects from edits (files: 2)"); told != (name == "tracked") {
			t.Errorf("%s: notes %q", name, notes)
		}
	}
}
