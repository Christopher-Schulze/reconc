package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// One observation of the repository is one `git status`.
func TestCompletionObservesTheRepositoryOnlyAsOftenAsNeeded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the counting Git wrapper is a POSIX shell script")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]int{"check": 2, "done": 2, "next": 2} {
		t.Run(command, func(t *testing.T) {
			lab := newContentLab(t)
			lab.edit("src/a.txt", "one\n")
			lab.bash(contentCheck, nil)
			lab.expect(true)
			directory := t.TempDir()
			log := filepath.Join(directory, "log")
			script := "#!/bin/sh\nfor word in \"$@\"; do [ \"$word\" != status ] || echo x >> '" + log + "'; done\nexec '" + git + "' \"$@\"\n"
			if err := os.WriteFile(filepath.Join(directory, "git"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
			if output, errors, code := runWithStdin(t, "", command, lab.repo); code != 0 {
				t.Fatal(output, errors, code)
			}
			body, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(body), "x"); got != want {
				t.Fatalf("%s observed the repository %d times, want %d", command, got, want)
			}
		})
	}
}
