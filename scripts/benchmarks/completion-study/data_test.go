package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// private matches what a local run could leave in a result: absolute paths,
// mail addresses, session identifiers.
var private = regexp.MustCompile(`(?i)/private/|/users/|/home/|/var/folders|/tmp/|scratchpad|[a-z0-9._-]+@[a-z0-9-]+\.[a-z]{2,}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-`)

func TestPublishMatrixReplacesTheWorkDirectory(t *testing.T) {
	root, output := t.TempDir(), filepath.Join(t.TempDir(), "matrix.jsonl")
	answer := receipt{BuildCheck: root + "/env/bin/python -m pytest"}
	results := []entry{{Repository: "b/b", Commit: "1", Variant: original, Answer: &answer}, {Repository: "a/a", Commit: "2", Variant: original}}
	if err := publishMatrix(results, root, output); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"a/a"`) || !strings.Contains(lines[1], `"WORK/env/bin/python -m pytest"`) {
		t.Fatalf("published %s", body)
	}
}

func TestPublishedResultsHoldNothingPrivate(t *testing.T) {
	for _, text := range []string{"/private/" + "tmp/x", "/Users/" + "name", "a@b" + ".de", "0bd7dfc7-086b" + "-4aef-96c0"} {
		if !private.MatchString(text) {
			t.Errorf("the check misses %q", text)
		}
	}
	files := 0
	for _, pattern := range []string{"data/*", "tables/*"} {
		names, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			files++
			body, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if found := private.Find(body); found != nil {
				t.Errorf("%s contains %q", name, found)
			}
		}
	}
	if files == 0 {
		t.Error("no results found")
	}
}
