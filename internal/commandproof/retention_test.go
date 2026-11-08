package commandproof

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/retention"
)

func TestFreshProofSurvivesAutomaticRetentionAboveProtectedBudget(t *testing.T) {
	repo := newProofRepo(t)
	stageFile(t, repo, "candidate.txt", "candidate\n")
	snapshot, err := CaptureStagedClean(repo)
	if err != nil {
		t.Fatal(err)
	}
	project := retention.ProjectDir(retention.ResolveStateRoot(), snapshot.RepoRoot)
	for _, item := range []struct{ name, body string }{
		{"sessions/active.json", "{}"},
		{"active-session.txt", "active\n"},
		{"reports/active.json", strings.Repeat("x", 17<<20)},
	} {
		path := filepath.Join(project, filepath.FromSlash(item.name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(item.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	stored, err := StoreSuccess(snapshot, "go version", "direct", now.Add(-time.Second), now)
	if err != nil {
		t.Fatal(err)
	}
	proofs, err := LoadCurrentSuccesses(repo, now)
	if err != nil || len(proofs) != 1 || proofs[0].Digest != stored.Digest {
		t.Fatalf("successful publication lost its proof: proofs=%+v err=%v", proofs, err)
	}
	if next := retention.RunIfDue(retention.Options{RepoRoot: snapshot.RepoRoot}); next.Ran {
		t.Fatalf("protected pressure retriggered automatic retention: %+v", next)
	}
}

func TestRetentionProtectsOnlyCurrentUnexpiredReceipts(t *testing.T) {
	for _, test := range []struct {
		name   string
		total  bool
		dryRun bool
	}{
		{name: "class"}, {name: "class dry run", dryRun: true},
		{name: "total", total: true}, {name: "total dry run", total: true, dryRun: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := newProofRepo(t)
			stageFile(t, repo, "candidate.txt", "candidate\n")
			snapshot, err := CaptureStagedClean(repo)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			current, err := StoreSuccess(snapshot, "go version", "direct", now.Add(-time.Second), now)
			if err != nil {
				t.Fatal(err)
			}
			dir := proofDir(snapshot.RepoRoot)
			injectionPath := filepath.Join(t.TempDir(), "must-not-exist")
			oldTree, err := gitOutput(repo, "rev-parse", "HEAD^{tree}")
			if err != nil {
				t.Fatal(err)
			}
			for _, kind := range []string{"expired", "old index", "old head", "tampered", "option injection"} {
				proof := current
				proof.Command = kind
				switch kind {
				case "expired":
					proof.StartedAt, proof.CompletedAt = now.Add(-26*time.Hour), now.Add(-25*time.Hour)
				case "old index":
					proof.IndexTree = oldTree
				case "old head":
					proof.Head = strings.Repeat("b", 40)
				case "option injection":
					proof.IndexTree = "--output=" + injectionPath
				}
				proof.Digest, err = proof.ComputeDigest()
				if err != nil {
					t.Fatal(err)
				}
				name := proof.Identity() + ".json"
				if kind == "tampered" {
					proof.Command = "different command"
				}
				body, err := json.Marshal(proof)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, body, 0o600); err != nil {
					t.Fatal(err)
				}
				// Expiry comes from CompletedAt even if a receipt's mtime is fresh.
				if err := os.Chtimes(path, now, now); err != nil {
					t.Fatal(err)
				}
			}
			policy := retention.DefaultPolicy()
			if test.total {
				policy.StateTotalBytes = 0
			} else {
				policy.CommandProofs.MaxFiles, policy.CommandProofs.MaxBytes = 1, int64(len(mustReceiptJSON(t, current)))
			}
			report := retention.Run(retention.Options{RepoRoot: snapshot.RepoRoot, StateRoot: retention.ResolveStateRoot(), Policy: policy, Now: now, TempRoot: t.TempDir(), DryRun: test.dryRun})
			if _, err := os.Lstat(injectionPath); !os.IsNotExist(err) {
				t.Fatalf("receipt tree became a Git option: %v", err)
			}
			for _, message := range report.Errors {
				if !strings.Contains(message, "protected state uses") {
					t.Fatalf("unexpected cleanup error: %s", message)
				}
			}
			proofs, err := LoadCurrentSuccesses(repo, now)
			if err != nil || len(proofs) != 1 || proofs[0].Digest != current.Digest {
				t.Fatalf("current receipt lost: %+v %v", proofs, err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if test.dryRun {
				want = 6
			}
			// When protected bytes alone exceed a budget, recent obsolete
			// receipts may remain until their TTL, but expired data is reclaimed.
			if test.total && !test.dryRun {
				want = 5
			}
			if len(entries) != want {
				t.Fatalf("retained %d receipts, want %d; report=%+v", len(entries), want, report)
			}
		})
	}
}

func mustReceiptJSON(t *testing.T, proof commandreceipt.Proof) []byte {
	t.Helper()
	body, err := json.MarshalIndent(proof, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(body, '\n')
}

func TestRetentionPreservesUnbornProofAndCorruptHeadFailsClosed(t *testing.T) {
	t.Setenv(retentionStateRootEnvForTest, t.TempDir())
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	stageFile(t, repo, "candidate.txt", "candidate\n")
	snapshot, err := CaptureStagedClean(repo)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Head != "UNBORN" {
		t.Fatalf("unexpected HEAD: %s", snapshot.Head)
	}
	now := time.Now().UTC()
	proof, err := StoreSuccess(snapshot, "go version", "direct", now.Add(-time.Second), now)
	if err != nil {
		t.Fatal(err)
	}
	policy := retention.DefaultPolicy()
	policy.CommandProofs.MaxFiles, policy.CommandProofs.MaxBytes = 0, 0
	options := retention.Options{RepoRoot: snapshot.RepoRoot, StateRoot: retention.ResolveStateRoot(), Policy: policy, Now: now, TempRoot: t.TempDir()}
	if report := retention.Run(options); len(report.Errors) != 0 {
		t.Fatalf("unborn proof inspection: %+v", report)
	}
	ref, err := gitOutput(repo, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	refPath := filepath.Join(repo, ".git", filepath.FromSlash(ref))
	if err := os.MkdirAll(filepath.Dir(refPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(refPath, []byte("broken ref\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if report := retention.Run(options); len(report.Errors) == 0 {
		t.Fatal("unreadable HEAD was not reported")
	}
	path := filepath.Join(proofDir(snapshot.RepoRoot), proof.Identity()+".json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("uncertain candidate lost its proof: %v", err)
	}
}
