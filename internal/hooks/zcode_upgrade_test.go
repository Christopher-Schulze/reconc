package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A ZCode entry that a published release wrote is Reconc's own output, so an
// upgrade replaces it without calling it a user edit.
func TestZCodeUpgradeReplacesPublishedEntriesSilently(t *testing.T) {
	repo := t.TempDir()
	artifact, err := Generate(KindZCode)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(artifact.Content), &document); err != nil {
		t.Fatal(err)
	}
	group := document["hooks"].(map[string]any)["events"].(map[string]any)["PreToolUse"].([]any)[0].(map[string]any)
	delete(group["hooks"].([]any)[0].(map[string]any), "onError")
	if !legacyGeneratedValue(KindZCode, "PreToolUse", any(group)) {
		t.Fatal("fixture is not a published ZCode entry")
	}
	body, _ := json.MarshalIndent(document, "", "  ")
	target := filepath.Join(repo, filepath.FromSlash(ZCodeConfigPath))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, body, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Install(KindZCode, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.DroppedUserEdits) != 0 {
		t.Fatalf("upgrade reported published entries as user edits: %v", result.DroppedUserEdits)
	}
}
