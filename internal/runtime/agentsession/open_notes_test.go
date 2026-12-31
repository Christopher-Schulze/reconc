package agentsession

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestOpenNotesAreBoundedAndNeverInTheWay(t *testing.T) {
	root := t.TempDir()
	if output, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	root, err := ResolveRepoRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if hasOpenNotes(root) || openNotesLine(root, "claude") != "" || noteGreenRun(root, "go test ./...", nil) != nil || leaveNotes(root, "none", nil, nil) != nil {
		t.Error("a repository without a note does work")
	}
	if _, err := os.Lstat(openNotesPath(root) + ".lock"); err == nil {
		t.Error("a repository without a note has a lock for it")
	}
	add := func(first, count int) {
		if err := changeOpenNotes(root, func(notes *openNotes) error {
			for i := range count {
				notes.Notes = append(notes.Notes, OpenTest{Test: fmt.Sprint("m::Test", first+i), Rule: "r", At: time.Unix(int64(first+i), 0)})
			}
			return nil
		}); err != nil {
			t.Error(err)
		}
	}
	// Two sessions at once lose nothing.
	var group sync.WaitGroup
	for i := range 8 {
		group.Go(func() { add(i*10, 10) })
	}
	group.Wait()
	add(80, 40)
	notes, err := readOpenNotes(openNotesPath(root))
	if err != nil || len(notes.Notes) != maxOpenNotes || notes.Dropped != 20 {
		t.Fatalf("%d notes, %d dropped, %v", len(notes.Notes), notes.Dropped, err)
	}
	if slices.ContainsFunc(notes.Notes, func(note OpenTest) bool { return note.At.Unix() < 20 }) {
		t.Error("an old note stayed and a newer one went")
	}
	if err := os.WriteFile(openNotesPath(root), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readOpenNotes(openNotesPath(root)); err == nil {
		t.Error("a damaged file reads as empty")
	}
	add(0, 1)
	if notes, err = readOpenNotes(openNotesPath(root)); err != nil || len(notes.Notes) != 1 {
		t.Errorf("after a damaged file: %+v %v", notes, err)
	}
	if err := RemoveOpenNotes(root); err != nil || hasOpenNotes(root) {
		t.Errorf("removed: %v", err)
	}
}
