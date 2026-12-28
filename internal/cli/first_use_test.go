//go:build !windows

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const twoSpellings = `rules:
  - id: shop
    kind: require_command_success
    mode: block
    when_paths: ["src/**"]
    commands: ["sh check.sh", "sh ./check.sh"]
    message: run the tests
  - id: generated
    kind: deny_write
    mode: block
    paths: ["gen/**"]
    message: generated files
`

func TestAnswersThatLeadOn(t *testing.T) {
	lab := newContentLabWithPolicy(t, twoSpellings)
	lab.write("check.sh", "test ! -f broken\n")
	lab.sh("git add . && git commit -qm setup")
	lab.session = "s"
	lab.start()

	out, _, code := runWithStdin(t, "", "next", lab.repo, "--write", "gen/x.go", "--write", "src/a")
	if code != 2 || !strings.Contains(out, "generated") {
		t.Errorf("a planned write is forbidden, not untested: %s", out)
	}

	lab.edit("src/a", "1\n")
	lab.run(0, "exec", lab.repo, "--shell", "--", "sh check.sh")
	lab.run(0, "done", lab.repo)
	lab.write("broken", "")
	lab.fail("sh ./check.sh")
	if err := os.Remove(filepath.Join(lab.repo, "broken")); err != nil {
		t.Fatal(err)
	}
	if out, _, code := runWithStdin(t, "", "done", lab.repo); code != 2 {
		t.Errorf("a later failure in another spelling is ignored: %s", out)
	}
	lab.run(0, "exec", lab.repo, "--shell", "--", "sh check.sh")
	lab.run(0, "done", lab.repo)

	lab.edit("src/a", "2\n")
	lab.bash("sh check.sh; echo done", nil)
	if text := lab.run(2, "next", lab.repo); !strings.Contains(text, "echo done") || !strings.Contains(text, "does not count") {
		t.Errorf("the run that did not count is not named: %s", text)
	}

	lab.stopText()
	lab.stopText()
	lab.run(0, "exec", lab.repo, "--shell", "--", "sh check.sh")
	lab.run(0, "done", lab.repo)
	if out, _, _ := runWithStdin(t, "", "status", lab.repo); strings.Contains(out, "without proof") {
		t.Errorf("status contradicts done: %s", out)
	}

	lab.edit("gen/x.go", "x\n")
	if text := lab.run(2, "next", lab.repo); !strings.Contains(text, "restore it") || !strings.Contains(text, "gen/x.go") {
		t.Errorf("no way out of a forbidden write: %s", text)
	}
}

func TestFailuresTakesTheRecordedSpelling(t *testing.T) {
	policy := strings.NewReplacer("src/**", "*.go", "sh check.sh", "absent-runner", "sh ./check.sh", "go test ./...").Replace(twoSpellings)
	lab := handoffLab(t, policy, oldTest, newShop)
	if out, diag, code := runWithStdin(t, "", "failures", lab.repo, "--base", "HEAD"); code != 0 || !strings.Contains(out, "TestOld") {
		t.Errorf("%d %s %s", code, out, diag)
	}
	if text, code := lab.handoff(); code != 2 || !strings.Contains(text, "handoff: true") {
		t.Errorf("%d %s", code, text)
	}
}
