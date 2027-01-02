package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An audited history stays audited, and nothing else does.
func TestAnAuditStartsAtTheLastCleanCommit(t *testing.T) {
	repo := newAuditRepo(t)
	commit := func(path, body string) string {
		t.Helper()
		writeAuditFixture(t, repo, path, body)
		gitAudit(t, repo, "add", path)
		gitAudit(t, repo, "commit", "-m", "change "+path, "--quiet")
		return strings.TrimSpace(gitAudit(t, repo, "rev-parse", "HEAD"))
	}
	boundary := commit("README.md", "public\n")
	options := auditOptions{Root: repo, HistoryBoundary: boundary, MaxFileBytes: 1 << 20, Record: filepath.Join(t.TempDir(), "kept", "record")}
	expect := func(since string, commits int, leak bool) {
		t.Helper()
		report, err := auditRepository(t.Context(), options)
		if err != nil || report.Since != since || report.AuditedCommits != commits || hasFinding(report.Findings, "content/private-name") != leak {
			t.Fatalf("since %q, %d commits, %+v, %v; want since %q, %d commits, leak %t", report.Since, report.AuditedCommits, report.Findings, err, since, commits, leak)
		}
	}
	first := commit("a.txt", "one\n")
	expect("", 1, false)
	expect(first, 0, false)
	// The leak is gone from the files and stays in the history.
	leaked := "private project: " + "gole" + "m\n"
	commit("a.txt", leaked)
	second := commit("a.txt", "two\n")
	expect(first, 2, true)
	expect(first, 2, true)
	// A file with a leak does not count as audited either, and is found beside a clean history.
	gitAudit(t, repo, "reset", "--hard", "--quiet", first)
	writeAuditFixture(t, repo, "a.txt", leaked)
	expect(first, 0, true)
	gitAudit(t, repo, "checkout", "--quiet", "--", "a.txt")
	// A merge brings commits that HEAD did not contain before.
	gitAudit(t, repo, "merge", "--quiet", "--no-ff", "-m", "merge", second)
	expect(first, 3, true)

	// Another history, other rules and a damaged record audit everything.
	gitAudit(t, repo, "reset", "--hard", "--quiet", boundary)
	third := commit("b.txt", "three\n")
	expect("", 1, false)
	expect(third, 0, false)
	body, err := os.ReadFile(options.Record)
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{"0" + string(body), strings.Replace(string(body), boundary, third, 1), third, "", strings.Repeat("x", 2*maxRecordBytes), strings.Replace(string(body), third, strings.Repeat("a", 40), 1)} {
		if err := os.WriteFile(options.Record, []byte(other), 0o600); err != nil {
			t.Fatal(err)
		}
		expect("", 1, false)
	}
	options.Record = ""
	expect("", 1, false)
}

// A line that is known to be clean hides nothing, and a line with a finding is found each time.
func TestRepeatedLinesKeepTheirFindings(t *testing.T) {
	clean := &cleanLines{seen: map[string]struct{}{}}
	bad := "private project: " + "gole" + "m"
	body := "fine\n" + bad + "\nfine\n" + bad + "\r\nfine"
	for range 2 {
		got, want := auditLines("a", []byte(body), clean), auditText("a", body)
		if len(want) != 2 || len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("%+v, want %+v", got, want)
		}
	}
	if len(clean.seen) != 1 {
		t.Fatalf("%d clean lines", len(clean.seen))
	}
	clean.size = maxCleanLineBytes
	auditLines("a", []byte("another line"), clean)
	if len(clean.seen) != 1 {
		t.Fatal("the memory has no bound")
	}
}
