package retention

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/pathidentity"
)

func TestReceiptBecomingCurrentDuringRemovalIsPreserved(t *testing.T) {
	for _, test := range []struct {
		name      string
		submodule bool
		replace   bool
	}{
		{name: "staged file"},
		{name: "ignored submodule", submodule: true},
		{name: "replaced tree", replace: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := t.TempDir()
			git := func(args ...string) string {
				command := exec.CommandContext(t.Context(), "git", args...)
				command.Dir = repo
				body, err := command.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, body)
				}
				return strings.TrimSpace(string(body))
			}
			git("init", "-q")
			git("config", "user.name", "reconc-test")
			git("config", "user.email", "reconc-test@example.com")
			path := filepath.Join(repo, "candidate.txt")
			if err := os.WriteFile(path, []byte("base\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			git("add", "candidate.txt")
			git("commit", "-qm", "base")
			head, tree := git("rev-parse", "HEAD"), git("rev-parse", "HEAD^{tree}")
			if test.submodule {
				git("update-index", "--add", "--cacheinfo", "160000,"+head+",module")
				git("config", "diff.ignoreSubmodules", "all")
			} else {
				if err := os.WriteFile(path, []byte("different index\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				git("add", "candidate.txt")
			}
			if test.replace {
				git("replace", tree, git("write-tree"))
			}
			root, err := pathidentity.ResolveExisting(repo)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			proof := commandreceipt.Proof{
				Schema: commandreceipt.Schema, Scope: commandreceipt.Scope, RepoRoot: root,
				Head: head, IndexTree: tree, Command: "go version", ExecutionMode: "direct",
				Outcome: "success", StartedAt: now.Add(-time.Second), CompletedAt: now,
			}
			proof.Digest, err = proof.ComputeDigest()
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(proof)
			if err != nil {
				t.Fatal(err)
			}
			receipt := filepath.Join(t.TempDir(), proof.Identity()+".json")
			if err := os.WriteFile(receipt, body, 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(receipt)
			if err != nil {
				t.Fatal(err)
			}
			inspect := inspectCommandProof(t.Context(), Options{RepoRoot: root, Policy: DefaultPolicy(), Now: now})
			if err := inspect(receipt, filepath.Base(receipt), info); err != nil {
				t.Fatalf("old index should be reclaimable: %v", err)
			}
			item := candidate{path: receipt, name: filepath.Base(receipt), info: info, validate: inspect}
			var report Report
			removed := removeCandidateWithHooks(item, false, &report, candidateRemovalHooks{
				afterValidation: func(candidate) error { git("--no-replace-objects", "read-tree", tree); return nil },
			})
			if removed || len(report.Errors) != 0 {
				t.Fatalf("current proof lost during removal: removed=%t errors=%v", removed, report.Errors)
			}
			if got, err := os.ReadFile(receipt); err != nil || string(got) != string(body) {
				t.Fatalf("receipt changed: %v", err)
			}
		})
	}
}
