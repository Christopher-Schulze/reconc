package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/bootstrap"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

func gitRepository(t *testing.T, files map[string]string) string {
	t.Helper()
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=a", "-c", "user.email=a@example.invalid", "commit", "-qm", "a", "--allow-empty"}} {
		if output, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	return repo
}

func runForText(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := Run(args, "dev", &stdout, &stderr)
	return stdout.String() + stderr.String(), err
}

// A hook without a policy blocks the agent, also from setting one up.
func TestHookInstallWarnsWithoutAPolicy(t *testing.T) {
	repo := gitRepository(t, map[string]string{"AGENTS.md": "# Agents\n"})
	text, err := runForText(t, "hook", "install", "claude-code", repo)
	if err != nil || !strings.Contains(text, "no policy exists here yet") || !strings.Contains(text, "reconc init .") {
		t.Fatalf("error %v, output:\n%s", err, text)
	}
	if _, err := runForText(t, "init", repo, "--profile", "minimal", "--no-tests"); err != nil {
		t.Fatal(err)
	}
	if text, err := runForText(t, "hook", "install", "claude-code", repo, "--force"); err != nil || strings.Contains(text, "Warning") {
		t.Fatalf("error %v, output:\n%s", err, text)
	}
}

// A sync after an uninstall neither brings the hook back nor stops.
func TestHookUninstallStaysAfterSync(t *testing.T) {
	for _, kind := range []string{"git-pre-commit", "claude-code", "codex"} {
		t.Run(kind, func(t *testing.T) {
			repo := gitRepository(t, map[string]string{"AGENTS.md": "# Agents\n"})
			if text, err := runForText(t, "init", repo, "--profile", "minimal", "--no-tests", "--hook", kind, "--hook", "opencode"); err != nil {
				t.Fatalf("%v\n%s", err, text)
			}
			before, err := bootstrap.LoadRepositoryReceipt(repo)
			if err != nil {
				t.Fatal(err)
			}
			if text, err := runForText(t, "hook", "uninstall", kind, repo); err != nil {
				t.Fatalf("%v\n%s", err, text)
			}
			receipt, err := bootstrap.LoadRepositoryReceipt(repo)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(strings.Join(receipt.Hooks, " "), kind) || receipt.Generation != before.Generation+1 || len(receipt.Hooks) != len(before.Hooks)-1 {
				t.Fatalf("hooks %v -> %v, generation %d -> %d", before.Hooks, receipt.Hooks, before.Generation, receipt.Generation)
			}
			for _, path := range receipt.UserOwnedPaths {
				if _, err := os.Stat(filepath.Join(repo, path)); err != nil && path != ".reconc.yml" {
					t.Errorf("the receipt lists %s, which is gone", path)
				}
			}
			if text, err := runForText(t, "repo", "sync", "verify", repo); err != nil {
				t.Errorf("verify: %v\n%s", err, text)
			}
			if text, err := runForText(t, "repo", "sync", "plan", repo); err != nil || strings.Contains(text, "ACTION") || strings.Contains(text, "BLOCKED") {
				t.Errorf("plan: %v\n%s", err, text)
			}
			if text, err := runForText(t, "hook", "uninstall", kind, repo); err != nil {
				t.Errorf("second uninstall: %v\n%s", err, text)
			}
		})
	}
}

func TestForbiddenActionShowsTheMessageOfTheRule(t *testing.T) {
	repo := gitRepository(t, map[string]string{"AGENTS.md": "# Agents\n", ".reconc.yml": `rules:
  - {id: generated, kind: deny_write, mode: block, paths: ["generated/**"], message: Generated files come from the generator}
  - {id: tests, kind: require_command_success, mode: block, when_paths: ["src/**"], commands: ["make test"], message: The tests are the contract}
`})
	if text, err := runForText(t, "refresh", repo); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	text, _ := runForText(t, "can", "write", "generated/a", repo)
	if !strings.Contains(text, "Generated files come from the generator. Avoid writing") {
		t.Errorf("can: %s", text)
	}
	text, _ = runForText(t, "can", "write", "generated/a", repo, "--json")
	var answer map[string]any
	if err := json.Unmarshal([]byte(text), &answer); err != nil || answer["message"] != "Generated files come from the generator" {
		t.Errorf("can --json: %v %s", err, text)
	}
}

func TestExecNamesAMissingProgram(t *testing.T) {
	repo := gitRepository(t, map[string]string{"AGENTS.md": "# Agents\n"})
	t.Chdir(repo)
	_, err := runForText(t, "exec", "--", "no-such-program-here")
	if err == nil || !strings.Contains(err.Error(), "cannot start no-such-program-here") || strings.Contains(err.Error(), "command failed") {
		t.Fatalf("error = %v", err)
	}
}

func TestStatusShowsAPause(t *testing.T) {
	repo := gitRepository(t, map[string]string{"AGENTS.md": "# Agents\n"})
	if text, err := runForText(t, "init", repo, "--profile", "minimal", "--no-tests"); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if text, _ := runForText(t, "status", repo); strings.Contains(text, "paused") {
		t.Fatalf("status without a pause: %s", text)
	}
	if _, err := agentsession.PauseHooks(repo, time.Hour, "a test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if text, _ := runForText(t, "status", repo); !strings.Contains(text, "paused: the hooks block nothing until") {
		t.Errorf("status: %s", text)
	}
	if text, _ := runForText(t, "status", repo, "--json"); !strings.Contains(text, `"hooks_paused_until"`) {
		t.Errorf("status --json: %s", text)
	}
}

func TestErrorsNameTheirOwnCause(t *testing.T) {
	repo := gitRepository(t, map[string]string{"AGENTS.md": "# Agents\n", ".reconc.yml": "extends: [defalt]\n"})
	if _, err := runForText(t, "refresh", repo); err == nil || !strings.Contains(err.Error(), "available: ") || !strings.Contains(err.Error(), "default") {
		t.Errorf("unknown preset: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".reconc.yml"), []byte("rules: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, err := runForText(t, "refresh", repo); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if _, err := runForText(t, "proof", repo, "--format", "in-toto"); err == nil || strings.Contains(err.Error(), "doctor") {
		t.Errorf("proof of uncommitted content: %v", err)
	}
	plain := t.TempDir()
	if _, err := runForText(t, "failures", plain, "--base", "HEAD", "--command", "go test ./..."); err == nil || !strings.Contains(err.Error(), "in no Git repository") {
		t.Errorf("failures without Git: %v", err)
	}
}
