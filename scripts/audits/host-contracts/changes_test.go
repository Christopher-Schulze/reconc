package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChangedDocumentationNamesTheNewText(t *testing.T) {
	const reviewed = "## Events PreToolUse runs before a tool. SessionStart runs once. Exit code 2 blocks the call."
	const current = "## Events PreToolUse runs before a tool. SessionStart runs once. A failed hook lets the call run. PreShell runs first."
	body := reviewed
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.WriteString(w, body); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	probe := sourceProbe{ID: "hooks", URL: server.URL, BaselineURL: server.URL, Normalization: "markdown",
		RequiredMarkers: []string{"PreToolUse"}, Sections: []sourceSection{{Start: "## Events"}}}
	probe.SHA256 = contractDigest([]byte(reviewed), "markdown")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, baselineDirectory), 0o700); err != nil {
		t.Fatal(err)
	}
	baseline := documentationBaseline([]byte(reviewed), probe)
	if bytes.Contains(baseline, []byte("SessionStart")) {
		t.Fatal("baseline republishes the page")
	}
	if err := os.WriteFile(baselinePath(root, "host", probe), baseline, 0o600); err != nil {
		t.Fatal(err)
	}
	if row := compareSource(context.Background(), sourceClient(), root, "host", probe); row.Status != "unchanged" || row.Changes != nil {
		t.Fatalf("reviewed page: %+v", row)
	}
	body = current
	row := compareSource(context.Background(), sourceClient(), root, "host", probe)
	want := "+ A failed hook lets the call run.\n+ PreShell runs first.\n- 1 reviewed passages are gone or reworded"
	if row.Status != "changed" || strings.Join(row.Changes, "\n") != want {
		t.Fatalf("changes = %q, status %s", row.Changes, row.Status)
	}
	probe.SHA256 = digest([]byte("another review"))
	if _, err := readDocumentationBaseline(root, "host", probe); err == nil {
		t.Fatal("baseline of another review accepted")
	}
}

func TestChangedSourceShowsBothRevisions(t *testing.T) {
	filler := strings.Repeat("// context\n", 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		text := filler + "interface Header {\n  id: string\n  cwd: string\n}\n"
		if r.URL.Path == "/current" {
			text = filler + "interface Header {\n  id: string\n  host: string\n}\n"
		}
		if _, err := io.WriteString(w, text); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	probe := sourceProbe{ID: "types", URL: server.URL + "/current", BaselineURL: server.URL + "/reviewed", Normalization: "source",
		SHA256: digest([]byte("reviewed")), RequiredMarkers: []string{"Header"}, Sections: []sourceSection{{Start: "interface Header {", End: "\n}"}}}
	row := compareSource(context.Background(), sourceClient(), t.TempDir(), "host", probe)
	if got := strings.Join(row.Changes, "\n"); got != "- cwd: string\n+ host: string" {
		t.Fatalf("changes = %q", got)
	}
}

func TestChangeListIsBounded(t *testing.T) {
	changes := boundedChanges(append(make([]string, maxChangeLines), "last", strings.Repeat("x", 2*maxChangeLength)))
	if len(changes) != maxChangeLines+1 || changes[maxChangeLines] != "  2 more lines" {
		t.Fatalf("%d lines, last %q", len(changes), changes[len(changes)-1])
	}
	if long := boundedChanges([]string{strings.Repeat("ä", maxChangeLength)})[0]; len(long) > maxChangeLength+4 {
		t.Fatalf("line of %d bytes", len(long))
	}
}

func TestTransientFailureIsRepeatedOnce(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests++; requests == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if _, err := io.WriteString(w, strings.Repeat("contract text ", 10)); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	if _, err := fetchSource(context.Background(), sourceClient(), sourceProbe{URL: server.URL, Normalization: "source"}); err != nil || requests != 2 {
		t.Fatalf("requests=%d err=%v", requests, err)
	}
}
