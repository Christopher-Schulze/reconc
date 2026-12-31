package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"reconc.dev/reconc/buildprovenance"
	"reconc.dev/reconc/internal/hooks"
)

func outputOf(t *testing.T, version string, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if err := Run(args, version, &stdout, &stderr); err != nil && args[0] != "doctor" {
		t.Fatalf("%v: %v\n%s%s", args, err, stdout.String(), stderr.String())
	}
	return stdout.String() + stderr.String()
}

// The hooks run a binary inside the repository before the installed one. No command that
// looks at them keeps quiet about an old one, and none calls the hooks current.
func TestAnOlderBinaryOfTheRepositoryIsNamed(t *testing.T) {
	lab, _ := newInitLab(t, map[string]string{"go.mod": "module x\n\ngo 1.24\n"})
	for _, test := range []struct {
		theirs, running string
		older           bool
	}{{"1.0.0", "2.0.0", true}, {"2.0.0", "2.0.0", false}, {"2.0.0", "1.0.0", false}, {"1.0.0", "dev", false}} {
		marker, err := buildprovenance.FormatMarker(buildprovenance.Provenance{
			Version: test.theirs, GOOS: goruntime.GOOS, GOARCH: goruntime.GOARCH, SourceDigest: strings.Repeat("a", 64),
		})
		if err != nil {
			t.Fatal(err)
		}
		binary := "tools/reconc/dist/reconc-" + goruntime.GOOS + "-" + goruntime.GOARCH
		lab.write(binary, "#!/bin/sh\n# "+marker+"\n")
		if err := os.Chmod(filepath.Join(lab.repo, binary), 0o755); err != nil {
			t.Fatal(err)
		}
		want := "the hooks run " + binary + ", which is Reconc " + test.theirs + " and older than this build; "
		for _, args := range [][]string{
			{"status", lab.repo}, {"status", lab.repo, "--json"}, {"refresh", lab.repo}, {"doctor", lab.repo}, {"doctor", lab.repo, "--deep"}, {"hook", "install", "--outdated", lab.repo},
		} {
			text := outputOf(t, test.running, args...)
			// The receipt does not own this file, so init would leave it.
			if named := strings.Contains(text, want); named != test.older || named && !strings.Contains(text, "replace it, or delete it") {
				t.Errorf("%s with a binary of %s, %v:\n%s", test.running, test.theirs, args[:len(args)-1], text)
			}
			if test.older && strings.Contains(text, "Every connected hook is current") {
				t.Errorf("%v calls the hooks current:\n%s", args, text)
			}
		}
	}
}

// Git can check the wrapper out with CRLF line endings. No shell runs it then.
func TestAWrapperWithCarriageReturnsIsBroken(t *testing.T) {
	lab, _ := newInitLab(t, map[string]string{"go.mod": "module x\n\ngo 1.24\n"})
	wrapper := filepath.Join(lab.repo, filepath.FromSlash(hooks.WrapperPath))
	body, err := os.ReadFile(wrapper)
	if err != nil {
		t.Fatal(err)
	}
	lab.write(hooks.WrapperPath, strings.ReplaceAll(string(body), "\n", "\r\n"))
	for _, args := range [][]string{{"status", lab.repo}, {"hook", "status", lab.repo}, {"hook", "install", "--outdated", lab.repo}} {
		if text := outputOf(t, "test", args...); !strings.Contains(text, "CRLF line endings") || !strings.Contains(text, "reconc init") || strings.Contains(text, "is current") {
			t.Errorf("%v:\n%s", args, text)
		}
	}
	lab.init()
	if text := outputOf(t, "test", "status", lab.repo); strings.Contains(text, "CRLF") || !strings.HasPrefix(text, "[OK]") {
		t.Errorf("after init:\n%s", text)
	}
	if now, err := os.ReadFile(wrapper); err != nil || !bytes.Equal(now, body) {
		t.Errorf("init did not write the wrapper again: %v", err)
	}
}

func TestInitNamesTheFilesOfAnAddedTestRule(t *testing.T) {
	lab, _ := newInitLab(t, map[string]string{"notes.md": "n\n"})
	output := lab.init("--tests", "make check")
	command := exec.Command("git", "diff", "--name-only")
	command.Dir = lab.repo
	changed, err := command.Output()
	if err != nil || len(changed) == 0 {
		t.Fatalf("init changed nothing: %v", err)
	}
	for path := range strings.Lines(string(changed)) {
		if !strings.Contains(output, strings.TrimSpace(path)) {
			t.Errorf("%s is not named:\n%s", strings.TrimSpace(path), output)
		}
	}
}
