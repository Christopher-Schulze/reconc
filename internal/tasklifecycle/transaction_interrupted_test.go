package tasklifecycle

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const temporaryToken = "0123456789abcdef0123456789abcdef"

// A process can end between any two steps of a publication. `task recover` has
// to restore the board from each of these states, because every TASK command
// refuses to run until it did.
func TestRecoverRestoresEveryInterruptedPublication(t *testing.T) {
	move := moveMutation{Source: "docs/tasks/001-source.md", Destination: "archive/deep/001-source.md"}
	tests := map[string]func(t *testing.T, repo string, journal transaction){
		"directory without marker": func(t *testing.T, repo string, _ transaction) {
			if err := os.Mkdir(filepath.Join(repo, "archive"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"nested directory without marker": func(t *testing.T, repo string, journal transaction) {
			if err := prepareTransactionDirectories(repo, journal.CreatedDirectories[:1]); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(repo, "archive/deep"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"unfinished marker": func(t *testing.T, repo string, _ transaction) {
			writeFile(t, repo, "archive/."+transactionDirectoryMarker+"."+temporaryToken+".tmp", nil)
		},
		"marker with its temporary": func(t *testing.T, repo string, journal transaction) {
			if err := prepareTransactionDirectories(repo, journal.CreatedDirectories[:1]); err != nil {
				t.Fatal(err)
			}
			writeFile(t, repo, "archive/."+transactionDirectoryMarker+"."+temporaryToken+".tmp", []byte("half"))
		},
		"unfinished overview": func(t *testing.T, repo string, _ transaction) {
			writeFile(t, repo, "docs/.tasks.md."+temporaryToken+".tmp", []byte("half"))
		},
		"unfinished new detail": func(t *testing.T, repo string, _ transaction) {
			writeFile(t, repo, "docs/tasks/.002-new.md."+temporaryToken+".tmp", nil)
		},
	}
	for name, interrupt := range tests {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			writeFile(t, repo, move.Source, []byte("detail\n"))
			writeFile(t, repo, "docs/tasks.md", []byte("before\n"))
			files := []fileMutation{{Path: "docs/tasks.md", After: []byte("after\n")}, {Path: "docs/tasks/002-new.md", After: []byte("new\n"), Create: true}}
			journal, err := buildTransaction(repo, "test", files, []moveMutation{move})
			if err != nil {
				t.Fatal(err)
			}
			body, err := encodeTransaction(journal)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, repo, transactionRel, body)
			interrupt(t, repo, journal)
			if err := Recover(repo); err != nil {
				t.Fatal(err)
			}
			err = filepath.WalkDir(repo, func(path string, entry os.DirEntry, err error) error {
				if err == nil && !entry.IsDir() && (strings.HasSuffix(path, ".tmp") || entry.Name() == transactionDirectoryMarker) {
					t.Errorf("left behind: %s", path)
				}
				return err
			})
			if _, statErr := os.Lstat(filepath.Join(repo, filepath.FromSlash(transactionRel))); err != nil || !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("journal remains: %v %v", err, statErr)
			}
			// The same mutation works afterwards.
			if err := applyTransaction(repo, "test", files, []moveMutation{move}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
