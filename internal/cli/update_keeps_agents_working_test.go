package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/ingest"
)

// An update of the binary can change the identity of the lockfile. Agents that
// work at that moment go on under the unchanged policy, and no hook or check
// writes the lockfile.
func TestUpdateKeepsRunningAgentsUnderTheUnchangedPolicy(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	path := filepath.Join(lab.repo, ingest.LockfilePath)
	stored := rewriteLock(t, path, func(payload map[string]interface{}) {
		payload["$schema"] = "urn:reconc:schema:policy-lock:v" + compiler.LockfileFormatVersion + ":sha256:" + strings.Repeat("0", 64)
	})

	lab.bash("git status", nil)
	lab.edit("src/a.txt", "edited again\n")
	lab.expect(false)
	lab.bash(contentCheck, nil)
	lab.expect(true)
	if text, _, _ := runWithStdin(t, "", "status", lab.repo); !strings.HasPrefix(text, "[OK]") || !strings.Contains(text, "`reconc refresh .` updates the file") {
		t.Fatalf("status = %s", text)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != stored {
		t.Fatalf("a hook or a check rewrote the lockfile: %v", err)
	}

	policy := filepath.Join(lab.repo, "policies", "rules.yml")
	if body, err := os.ReadFile(policy); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(policy, []byte(strings.Replace(string(body), "mode: block", "mode: warn", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := lab.hook("claude-pre-tool-use", "PreToolUse", map[string]any{"tool_name": "Bash", "tool_use_id": "edited", "tool_input": map[string]any{"command": "git status"}}); code != 2 || !strings.Contains(stderr, "reconc refresh .") {
		t.Fatalf("an edited policy governs without a refresh: %d %s", code, stderr)
	}
}

func rewriteLock(t *testing.T, path string, change func(map[string]interface{})) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	change(payload)
	if payload["lock_digest"], err = compiler.ComputeLockDigest(payload); err != nil {
		t.Fatal(err)
	}
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// An older Reconc works on under the unchanged policy of a newer one. It never
// writes that lockfile back to its own format, and it asks for the update.
func TestOlderReconcLeavesTheLockfileOfANewerOneAlone(t *testing.T) {
	lab := newContentLab(t)
	path := filepath.Join(lab.repo, ingest.LockfilePath)
	stored := rewriteLock(t, path, func(payload map[string]interface{}) {
		payload["format_version"], payload["$schema"] = "99", "urn:reconc:schema:policy-lock:v99:sha256:"+strings.Repeat("0", 64)
	})
	lab.edit("src/a.txt", "edited\n")
	lab.expect(false)
	lab.bash(contentCheck, nil)
	lab.expect(true)
	if text, _, _ := runWithStdin(t, "", "status", lab.repo); !strings.HasPrefix(text, "[OK]") || !strings.Contains(text, "reconc update") || strings.Contains(text, "refresh") {
		t.Fatalf("status = %s", text)
	}

	policy := filepath.Join(lab.repo, "policies", "rules.yml")
	body, err := os.ReadFile(policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policy, append(body, "# changed\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, code := runText("refresh", lab.repo); code == 0 || !strings.Contains(text, "reconc update") {
		t.Fatalf("refresh = %d %s", code, text)
	}
	if _, stderr, code := lab.hook("claude-pre-tool-use", "PreToolUse", map[string]any{"tool_name": "Bash", "tool_use_id": "changed", "tool_input": map[string]any{"command": "git status"}}); code != 2 || !strings.Contains(stderr, "reconc update") || strings.Contains(stderr, "refresh") {
		t.Fatalf("the block does not name the update: %d %s", code, stderr)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != stored {
		t.Fatalf("the lockfile of the newer Reconc was rewritten: %v", err)
	}
}
