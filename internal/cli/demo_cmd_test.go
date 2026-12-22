package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

// testRunner runs the commands in this process, isolated like the real ones.
func testRunner(t *testing.T, root string) demoRunner {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("drives POSIX shell commands")
	}
	for _, setting := range demoEnvironment(root) {
		name, value, _ := strings.Cut(setting, "=")
		t.Setenv(name, value)
	}
	return func(_ context.Context, _, stdin string, args ...string) (string, int, error) {
		stdout, _, code := runWithStdin(t, stdin, args...)
		return stdout, code, nil
	}
}

func newTestDemo(t *testing.T, out *bytes.Buffer) *demo {
	t.Helper()
	root := t.TempDir()
	return &demo{
		ctx: context.Background(), out: out, repo: filepath.Join(root, "shop"),
		project: newDemoProject(goruntime.GOOS), reconc: testRunner(t, root),
	}
}

func TestDemoPlaysTheWholeStory(t *testing.T) {
	var out bytes.Buffer
	play := newTestDemo(t, &out)
	if err := play.run(); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	text := out.String()
	for _, want := range []string{"3 tests passed", "Blocked.", "failed: 50 EUR must cost 0 EUR shipping", "Done. The tests passed", "reconc init"} {
		if !strings.Contains(text, want) {
			t.Errorf("the demo does not show %q:\n%s", want, text)
		}
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > 22 {
		t.Errorf("%d lines", len(lines))
	}
	for _, line := range lines {
		if len(line) > 72 {
			t.Errorf("line of %d columns: %s", len(line), line)
		}
	}
}

// TestDemoDecisionsAreComputed takes the scripted agent off its script. A
// demo with fixed answers would not notice.
func TestDemoDecisionsAreComputed(t *testing.T) {
	play := newTestDemo(t, &bytes.Buffer{})
	if err := play.prepare(); err != nil {
		t.Fatal(err)
	}
	verdict := func(want string) {
		t.Helper()
		reason, err := play.stop()
		if err != nil || (want == "") != (reason == "") || !strings.Contains(reason, want) {
			t.Errorf("reason = %q %v, want %q", reason, err, want)
		}
	}
	verdict("")
	if err := play.edit(play.project.flat, play.project.atLeast50); err != nil {
		t.Fatal(err)
	}
	verdict("sh test.sh")
	if passed, err := play.test(""); err != nil || !passed {
		t.Fatal(passed, err)
	}
	verdict("")
	if err := play.edit(play.project.atLeast50, play.project.above50); err != nil {
		t.Fatal(err)
	}
	verdict("passed earlier, but shipping.sh changed since.")
	if passed, err := play.test(""); err != nil || passed {
		t.Fatal(passed, err)
	}
	verdict("sh test.sh")

	play = newTestDemo(t, &bytes.Buffer{})
	play.project.above50 = play.project.atLeast50 + " # tidy"
	if err := play.run(); err == nil || !strings.Contains(err.Error(), "the test of the cleanup") {
		t.Errorf("a harmless cleanup: %v", err)
	}
}

func TestDemoLeavesNothingBehind(t *testing.T) {
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	for name, test := range map[string]struct {
		ctx    context.Context
		runner func(string) demoRunner
		fails  bool
	}{
		"complete": {context.Background(), func(root string) demoRunner { return testRunner(t, root) }, false},
		"failed": {context.Background(), func(string) demoRunner {
			return func(context.Context, string, string, ...string) (string, int, error) { return "", 1, nil }
		}, true},
		"stopped": {stopped, func(root string) demoRunner { return testRunner(t, root) }, true},
	} {
		if err := playDemo(test.ctx, &bytes.Buffer{}, false, test.runner); (err != nil) != test.fails {
			t.Errorf("%s: %v", name, err)
		}
		if entries, err := os.ReadDir(temporary); err != nil || len(entries) != 0 {
			t.Errorf("%s left behind: %v %v", name, entries, err)
		}
	}
	if text, code := runText("demo", "--fast"); code != 1 || !strings.Contains(text, "unknown argument") {
		t.Errorf("wrong flag: %d %s", code, text)
	}
}
