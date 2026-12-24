package bootstrap

import (
	"encoding/json"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/hooks"
)

const sharedClaudeSettings = "{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(ls:*)\"\n    ]\n  }\n}\n"

func removeRecordedSetup(t *testing.T, repo string) *RemovalReport {
	t.Helper()
	recorded, err := inspectRecordedInitPlan(repo)
	if err != nil || recorded.Plan == nil {
		t.Fatalf("recorded plan: %v %+v", err, recorded)
	}
	report, err := Remove(recorded.Plan)
	if err != nil {
		t.Fatalf("remove: %v\n%+v", err, report)
	}
	return report
}

// The entries point to the wrapper that the removal deletes, and a guarding
// hook that cannot start stops the tool call.
func TestRemoveTakesHookEntriesOutOfSharedSettings(t *testing.T) {
	repo := existingRepository(t, map[string]string{".claude/settings.json": sharedClaudeSettings})
	initializeTwice(t, repo)
	if merged := readTestFile(t, repo, ".claude/settings.json"); !strings.Contains(merged, hooks.WrapperPath) {
		t.Fatalf("hooks were not merged:\n%s", merged)
	}
	if report := removeRecordedSetup(t, repo); report.Status != RemovalComplete || !containsString(report.Updated, ".claude/settings.json") {
		t.Fatalf("removal: %+v", report)
	}
	if left := readTestFile(t, repo, ".claude/settings.json"); left != sharedClaudeSettings {
		t.Fatalf("settings after the removal:\n%s", left)
	}
}

// The setup created the file, and later the user added a setting to it.
func TestRemoveKeepsSettingsAddedToItsOwnFile(t *testing.T) {
	repo := existingRepository(t, map[string]string{".claude/CLAUDE.md": "# x\n"})
	initializeTwice(t, repo)
	settings := readTestFile(t, repo, ".claude/settings.json")
	writeBootstrapTestFile(t, repo, ".claude/settings.json", strings.Replace(settings, "{", "{\n  \"model\": \"mine\",", 1), 0o644)
	if report := removeRecordedSetup(t, repo); report.Status != RemovalComplete {
		t.Fatalf("removal: %+v", report)
	}
	if left := readTestFile(t, repo, ".claude/settings.json"); !strings.Contains(left, "mine") || strings.Contains(left, "reconc") {
		t.Fatalf("settings after the removal:\n%s", left)
	}
}

func outdateSettings(t *testing.T, repo string, mode os.FileMode) {
	t.Helper()
	var settings map[string]any
	if err := json.Unmarshal([]byte(readTestFile(t, repo, ".claude/settings.json")), &settings); err != nil {
		t.Fatal(err)
	}
	delete(settings["hooks"].(map[string]any), "PreSkillShellCommand")
	settings["model"] = "mine"
	body, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeBootstrapTestFile(t, repo, ".claude/settings.json", string(body)+"\n", mode)
}

// A later release changes the hook contract. The entries in a settings file
// that also holds user content are renewed, and the content stays.
func TestSyncRenewsHookEntriesInSharedSettings(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"shared from the start":           {".claude/settings.json": sharedClaudeSettings},
		"setting added to the owned file": {".claude/CLAUDE.md": "# x\n"},
		"empty object":                    {".claude/settings.json": "{}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := existingRepository(t, files)
			initializeTwice(t, repo)
			outdateSettings(t, repo, 0o644)
			plan, err := BuildSyncPlan(repo, "next-version")
			if err != nil || len(plan.BlockingIssues) != 0 {
				t.Fatalf("plan: %v %+v", err, plan)
			}
			if report, err := ApplySyncPlan(plan, plan.PlanDigest, "next-version"); err != nil || report.Status != SyncComplete {
				t.Fatalf("sync: %v\n%+v", err, report)
			}
			settings := readTestFile(t, repo, ".claude/settings.json")
			if !strings.Contains(settings, "PreSkillShellCommand") || !strings.Contains(settings, `"model": "mine"`) {
				t.Fatalf("settings after the sync:\n%s", settings)
			}
			receipt, err := LoadRepositoryReceipt(repo)
			if err != nil || !containsString(receipt.UserOwnedPaths, ".claude/settings.json") {
				t.Fatalf("receipt: %v %+v", err, receipt)
			}
			if again, err := BuildSyncPlan(repo, "next-version"); err != nil || len(again.BlockingIssues) != 0 ||
				repositoryReceiptNeedsAdvance(receipt, again) {
				t.Fatalf("a second sync has work left: %v %+v", err, again)
			}
		})
	}
}

// A sync renews what is there. A hook the user took out stays out, and the file
// keeps its mode.
func TestSyncRespectsAnUninstalledHookAndTheFileMode(t *testing.T) {
	repo := existingRepository(t, map[string]string{".claude/settings.json": sharedClaudeSettings})
	path := filepath.Join(repo, ".claude", "settings.json")
	if err := os.Chmod(path, 0o664); err != nil {
		t.Fatal(err)
	}
	initializeTwice(t, repo)
	outdateSettings(t, repo, 0o664)
	if err := os.Chmod(path, 0o664); err != nil {
		t.Fatal(err)
	}
	sync := func() error {
		plan, err := BuildSyncPlan(repo, "test-version")
		if err != nil {
			t.Fatal(err)
		}
		_, err = ApplySyncPlan(plan, plan.PlanDigest, "test-version")
		return err
	}
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o664 && goruntime.GOOS != "windows" {
		t.Fatalf("mode = %v, %v", info.Mode(), err)
	}
	if _, err := hooks.Uninstall(hooks.KindClaudeCode, repo); err != nil {
		t.Fatal(err)
	}
	_ = sync()
	if settings := readTestFile(t, repo, ".claude/settings.json"); strings.Contains(settings, hooks.WrapperPath) {
		t.Fatalf("a sync brought the hook back:\n%s", settings)
	}
}
