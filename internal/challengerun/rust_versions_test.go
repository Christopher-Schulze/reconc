package challengerun

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
)

func TestRustTestModulesAreFoundInBothVersionsWithOneProcess(t *testing.T) {
	top := t.TempDir()
	root := filepath.Join(top, "crate one")
	run := func(args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", top, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	write := func(name, body string) {
		t.Helper()
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const module = "#[cfg(test)]\nmod tests {}\n"
	want := map[string]challenge.Group{}
	for index := range 450 {
		name := fmt.Sprintf("src/file %d.rs", index)
		write(name, fmt.Sprintf("fn f%d() {}\n", index))
		want[name] = challenge.Code
	}
	write("src/was.rs", "fn a() {}\n"+module)
	write("src/gone.rs", module)
	write("src/empty.rs", "")
	write("tests/api.rs", "fn a() {}\n")
	run("init", "-q")
	run("add", "-A")
	run("commit", "-qm", "base")
	for name := range want {
		write(name, "// changed\n")
	}
	write("src/was.rs", "fn a() {}\n")
	write("src/empty.rs", "fn a() {}\n")
	write("src/new.rs", module)
	write("tests/api.rs", "fn b() {}\n")
	if err := os.Remove(filepath.Join(root, "src/gone.rs")); err != nil {
		t.Fatal(err)
	}
	want["src/was.rs"], want["src/gone.rs"], want["src/new.rs"], want["src/empty.rs"], want["tests/api.rs"] = challenge.Mixed, challenge.Mixed, challenge.Mixed, challenge.Code, challenge.Tests

	head := resolveCommit(context.Background(), root, "HEAD")
	files, err := changedFiles(context.Background(), root, head)
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "trace")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	findRustTests(context.Background(), root, head, files)
	if len(files) != len(want) {
		t.Fatalf("%d changed files, want %d", len(files), len(want))
	}
	for _, file := range files {
		if got := file.group(); got != want[file.path] {
			t.Errorf("%s has group %d, want %d", file.path, got, want[file.path])
		}
	}
	if body, err := os.ReadFile(trace); err == nil {
		if started := strings.Count(string(body), `"event":"start"`); started == 0 || started > 3 {
			t.Errorf("%d Git processes for %d files", started, len(files))
		}
	}
}
