package commandproof

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/workstate"
)

func storeRun(t *testing.T, root, command, content string, completed time.Time, extra int) {
	t.Helper()
	paths := map[string]string{"a.go": fmt.Sprintf("%064s", content)}
	for index := range extra {
		paths[fmt.Sprintf("generated/%05d.go", index)] = strings.Repeat("0", 64)
	}
	if err := StoreWorktreeProof(commandreceipt.WorktreeProof{
		RepoRoot: root, State: workstate.State{Head: strings.Repeat("a", 40), Paths: paths}, Command: command,
		Outcome: "success", StartedAt: completed.Add(-time.Second), CompletedAt: completed,
	}); err != nil {
		t.Fatal(err)
	}
}

func commandsOf(t *testing.T, root string, now time.Time) map[string]int {
	t.Helper()
	proofs, err := LoadWorktreeProofs(root, now)
	if err != nil {
		t.Fatal(err)
	}
	commands := map[string]int{}
	for _, proof := range proofs {
		commands[proof.Command]++
	}
	return commands
}

func TestRetentionKeepsTheLastReceiptOfEveryCommand(t *testing.T) {
	for _, total := range []bool{false, true} {
		t.Run(fmt.Sprintf("total=%t", total), func(t *testing.T) {
			t.Setenv("RECONC_HOME", t.TempDir())
			root, now := t.TempDir(), time.Now().UTC()
			storeRun(t, root, "npm test", "web", now.Add(-time.Hour), 0)
			for index := range 100 {
				storeRun(t, root, "go test ./...", fmt.Sprint(index), now.Add(time.Duration(index-200)*time.Second), 0)
			}
			options := retention.Options{RepoRoot: root, Now: now}
			if total {
				options.Policy = retention.DefaultPolicy()
				options.Policy.WorktreeProofs = retention.ClassPolicy{MaxFiles: 1000, MaxBytes: 1 << 30, MaxAge: 24 * time.Hour}
				options.Policy.StateTotalBytes = 4 << 10
			}
			if report := retention.Run(options); len(report.Errors) > 0 {
				t.Fatal(report.Errors)
			}
			if commands := commandsOf(t, root, now); commands["npm test"] != 1 || commands["go test ./..."] == 0 || commands["go test ./..."] > 64 {
				t.Fatalf("receipts after the pass: %v", commands)
			}
		})
	}
}

func TestReceiptsStayBoundedWithinOneSession(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	root, now := t.TempDir(), time.Now().UTC()
	storeRun(t, root, "npm test", "web", now.Add(-time.Hour), 0)
	for index := range 60 {
		storeRun(t, root, "go test ./...", fmt.Sprint(index), now.Add(time.Duration(index-100)*time.Second), 2000)
	}
	size, entries := int64(0), 0
	files, err := os.ReadDir(WorktreeProofDir(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		info, err := os.Stat(filepath.Join(WorktreeProofDir(root), file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		size, entries = size+info.Size(), entries+1
	}
	if limit := 2 * retention.DefaultPolicy().WorktreeProofs.MaxBytes; size > limit {
		t.Errorf("%d receipts hold %d bytes, want at most %d", entries, size, limit)
	}
	if commands := commandsOf(t, root, now); commands["npm test"] != 1 {
		t.Errorf("receipts: %v", commands)
	}
}
