package agentsession

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
)

// A typing mistake in a policy file must not end the session of its author: the
// file itself stays editable, and nothing else does.
func TestAnAgentCanRepairThePolicyItBroke(t *testing.T) {
	const valid = "rules:\n  - id: deny-generated\n    kind: deny_write\n    paths: ['generated/**']\n    mode: block\n    message: no writes to generated\n"
	for name, test := range map[string]struct {
		broken string
		hint   string
	}{
		"invalid YAML":      {valid + "rules: [\n", "Correct that file with your edit tool"},
		"unknown rule kind": {valid + "  - id: x\n    kind: deny_writ\n    paths: ['a']\n", "deny_writ"},
		"not compiled yet":  {valid + "  - id: x\n    kind: deny_write\n    paths: ['a']\n    message: m\n", "edits of the policy files themselves"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := setupPolicyRepo(t)
			policy := filepath.Join(repo, "policies", "rules.yml")
			if err := os.WriteFile(policy, []byte(test.broken), 0o644); err != nil {
				t.Fatal(err)
			}
			run := func(tool string, input map[string]interface{}) Result {
				return RunPreToolUse(repo, preToolUsePayload(t, tool, input))
			}
			for _, path := range []string{policy, filepath.Join(repo, "policies", "new.yml"), filepath.Join(repo, ".reconc.yml"), filepath.Join(repo, "AGENTS.md")} {
				if result := run("Edit", map[string]interface{}{"file_path": path}); result.ExitCode != 0 {
					t.Errorf("the edit of %s is refused: %s", path, result.Stderr)
				}
			}
			for _, command := range []string{"reconc refresh .", "reconc doctor --deep .", "reconc status"} {
				if result := run("Bash", map[string]interface{}{"command": command}); result.ExitCode != 0 {
					t.Errorf("%s is refused: %s", command, result.Stderr)
				}
			}
			for _, path := range []string{"main.go", "generated/a.go", ".reconc/policy.lock.json", "policies/../main.go", "docs/policies/rules.yml"} {
				result := run("Write", map[string]interface{}{"file_path": filepath.Join(repo, path), "content": "x"})
				if result.ExitCode != 2 || !strings.Contains(result.Stderr, test.hint) {
					t.Errorf("the write of %s: %d %s", path, result.ExitCode, result.Stderr)
				}
			}
			patch := "*** Begin Patch\n*** Update File: policies/rules.yml\n@@\n-a\n+b\n*** Update File: main.go\n@@\n-a\n+b\n*** End Patch"
			if result := run("apply_patch", map[string]interface{}{"command": patch}); result.ExitCode != 2 {
				t.Errorf("a patch carries other work along: %d", result.ExitCode)
			}
			if result := run("Bash", map[string]interface{}{"command": "git status"}); result.ExitCode != 2 {
				t.Errorf("other commands run without a policy: %d", result.ExitCode)
			}
		})
	}
}

// The policy that was compiled last still says who may write its sources.
func TestAProtectedPolicyStaysProtectedWhileItIsBroken(t *testing.T) {
	for name, rule := range map[string]string{
		"deny_write":     "  - id: guard\n    kind: deny_write\n    paths: ['policies/**']\n    mode: block\n    message: protected\n",
		"bound approval": "  - id: guard\n    kind: require_claim\n    when_paths: ['policies/**']\n    claims: ['authority-change-approved']\n    mode: block\n    message: protected\n",
	} {
		t.Run(name, func(t *testing.T) {
			repo := setupPolicyRepo(t)
			policy := filepath.Join(repo, "policies", "rules.yml")
			if err := os.WriteFile(policy, []byte("rules:\n"+rule), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := compiler.CompileRepoPolicy(repo, "test"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(policy, []byte("rules: [\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			result := RunPreToolUse(repo, preToolUsePayload(t, "Edit", map[string]interface{}{"file_path": policy}))
			if result.ExitCode != 2 || !strings.Contains(result.Stderr, "ask the operator") {
				t.Fatalf("a protected policy source is writable while it is broken: %d %s", result.ExitCode, result.Stderr)
			}
		})
	}
}

// A merge conflict stands in the policy and in its lockfile. The policy of HEAD, which
// was enforced before the merge, then says who may resolve it.
func TestAPolicyInAMergeConflictCanBeResolved(t *testing.T) {
	const conflict = "<<<<<<< HEAD\nrules: []\n=======\nrules:\n>>>>>>> other\n"
	for name, test := range map[string]struct {
		rule      string
		committed bool
		admitted  bool
	}{
		"committed policy": {"  - id: other\n    kind: deny_write\n    paths: ['generated/**']\n    mode: block\n    message: m\n", true, true},
		"protected policy": {"  - id: guard\n    kind: deny_write\n    paths: ['policies/**']\n    mode: block\n    message: protected\n", true, false},
		"no commit":        {"  - id: other\n    kind: deny_write\n    paths: ['generated/**']\n    mode: block\n    message: m\n", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			repo := setupPolicyRepo(t)
			policy := filepath.Join(repo, "policies", "rules.yml")
			if err := os.WriteFile(policy, []byte("rules:\n"+test.rule), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := compiler.CompileRepoPolicy(repo, "test"); err != nil {
				t.Fatal(err)
			}
			git := func(arguments ...string) {
				command := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, arguments...)...)
				if output, err := command.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", arguments, err, output)
				}
			}
			git("init", "-q")
			if test.committed {
				git("add", "-A", "-f")
				git("commit", "-qm", "policy")
			}
			for _, path := range []string{policy, filepath.Join(repo, ".reconc", "policy.lock.json")} {
				if err := os.WriteFile(path, []byte(conflict), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			result := RunPreToolUse(repo, preToolUsePayload(t, "Edit", map[string]interface{}{"file_path": policy}))
			if admitted := result.ExitCode == 0; admitted != test.admitted {
				t.Errorf("the edit of the policy is admitted = %t, want %t: %s", admitted, test.admitted, result.Stderr)
			}
			if result := RunPreToolUse(repo, preToolUsePayload(t, "Edit", map[string]interface{}{"file_path": filepath.Join(repo, "main.go")})); result.ExitCode != 2 {
				t.Error("another file is writable without a policy")
			}
		})
	}
}
