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

// An update of the binary brings other texts for its bundled presets, and people
// edit the prose of AGENTS.md all the time. Agents that work at that moment go on
// under the stored lockfile, and no hook or check writes it.
func TestUpdateKeepsRunningAgentsUnderTheUnchangedPolicy(t *testing.T) {
	lab := newContentLab(t)
	lab.edit("src/a.txt", "edited\n")
	path := filepath.Join(lab.repo, ingest.LockfilePath)
	stored := rewriteLock(t, path, func(payload map[string]interface{}) {
		sources := payload["sources"].([]interface{})
		for _, item := range sources {
			if source := item.(map[string]interface{}); source["kind"] == "preset" {
				source["content_sha256"] = strings.Repeat("0", 64)
			}
		}
		digest, err := compiler.ComputeLockDigest(map[string]interface{}{"source_precedence": payload["source_precedence"], "sources": sources})
		if err != nil {
			t.Fatal(err)
		}
		payload["compiler_version"], payload["source_digest"] = "0.12.0", digest
	})
	lab.write("AGENTS.md", "# Other prose\n")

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

// Somebody who changes the rules in the lockfile alone changes nothing: every
// gate refuses it and names the difference.
func TestARuleEditedInTheLockfileIsRefusedEverywhere(t *testing.T) {
	lab := newContentLab(t)
	rewriteLock(t, filepath.Join(lab.repo, ingest.LockfilePath), func(payload map[string]interface{}) {
		for _, rule := range payload["rules"].([]interface{}) {
			rule.(map[string]interface{})["mode"] = "warn"
		}
	})
	for _, command := range []string{"check", "ci --staged", "done", "next", "status"} {
		text, code := runText(append(strings.Fields(command), lab.repo)...)
		if command == "status" {
			code = 1
			if strings.HasPrefix(text, "[OK]") {
				code = 0
			}
		}
		if code == 0 || !strings.Contains(text, "rules do not match the current policy sources") {
			t.Errorf("%s accepted the lockfile: %d %s", command, code, text)
		}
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

// An older Reconc cannot read the lockfile of a newer one. It says so, asks for
// the update, and never writes that lockfile back to its own format.
func TestOlderReconcLeavesTheLockfileOfANewerOneAlone(t *testing.T) {
	lab := newContentLab(t)
	path := filepath.Join(lab.repo, ingest.LockfilePath)
	stored := rewriteLock(t, path, func(payload map[string]interface{}) {
		payload["format_version"], payload["$schema"] = "99", "urn:reconc:schema:policy-lock:v99:sha256:"+strings.Repeat("0", 64)
	})
	for _, command := range []string{"status", "refresh", "check", "next"} {
		if text, _ := runText(command, lab.repo); strings.HasPrefix(text, "[OK]") || !strings.Contains(text, "`reconc update`") || strings.Contains(text, "`reconc refresh") {
			t.Errorf("%s does not ask for the update alone:\n%s", command, text)
		}
	}
	if _, stderr, code := lab.hook("claude-pre-tool-use", "PreToolUse", map[string]any{"tool_name": "Bash", "tool_use_id": "changed", "tool_input": map[string]any{"command": "git status"}}); code != 2 || !strings.Contains(stderr, "reconc update") || strings.Contains(stderr, "refresh") {
		t.Fatalf("the block does not name the update: %d %s", code, stderr)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != stored {
		t.Fatalf("the lockfile of the newer Reconc was rewritten: %v", err)
	}
}
