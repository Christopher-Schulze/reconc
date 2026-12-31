//go:build !windows

package shellcommand

import (
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// randomLine builds a command line of scripts that succeed or fail, changes of the
// directory, shell options and everything that joins commands.
func randomLine(random *rand.Rand, depth int) string {
	pick := func(values ...string) string { return values[random.Intn(len(values))] }
	if depth > 0 && random.Intn(3) > 0 {
		left, right := randomLine(random, depth-1), randomLine(random, depth-1)
		switch random.Intn(16) {
		case 0:
			return "(" + left + ")"
		case 1:
			return "{ " + left + "; }"
		case 2:
			return "! " + left
		case 3:
			return left + " | " + right
		case 4:
			return left + " || " + right
		case 5, 6, 7:
			return left + " && " + right
		case 8:
			return "if " + left + "; then " + right + "; fi"
		case 9, 10:
			return "set -o pipefail; " + left + " | " + pick("tail -3", "cat", "head -1", "grep x", right)
		default:
			return left + pick("; ", "\n") + right
		}
	}
	script := pick("sh \"$W/ok.sh\"", "sh \"$W/ok.sh\"", "sh \"$W/no.sh\"")
	switch random.Intn(12) {
	case 0:
		return "cd sub"
	case 1:
		return "cd missing 2>/dev/null"
	case 2:
		return pick("set -e", "set -eu", "set +e", "set -o pipefail", "set +o pipefail", "set -euo pipefail", "set -o errexit", "set -n")
	case 3:
		return pick("export CI=1", "export OTHER=1", "OTHER=1", "x=1", "x=$(false)", "path=1", "true", "false", "exit 0", "trap 'exit 0' EXIT")
	case 4:
		return pick("time ", "nice ", "env CI=1 ", "command ", "CI=1 ", "exec ") + script
	case 5:
		return "# " + script + "\n" + script
	default:
		return script
	}
}

// If a line succeeds, every call it is said to prove ran, succeeded, and stood in the
// named directory. Real shells are the judge.
func TestASuccessfulLineProvesWhatItIsSaidToProve(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"ok.sh": "echo ok \"$PWD\" >> \"$W/log\"\n", "no.sh": "exit 1\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(work, "sub", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	lines := 150
	if given, err := strconv.Atoi(os.Getenv("RECONC_TEST_SHELL_LINES")); err == nil {
		lines = given
	}
	random := rand.New(rand.NewSource(int64(lines)))
	proven := 0
	for _, shell := range []string{"bash", "zsh"} {
		program, err := exec.LookPath(shell)
		if err != nil {
			continue
		}
		for range lines {
			line := randomLine(random, 3)
			// The words of the scripts must be plain for the analysis.
			calls := SuccessfulCalls(strings.ReplaceAll(line, "\"$W/", "\""))
			if len(calls) == 0 {
				continue
			}
			log := filepath.Join(root, "log")
			_ = os.Remove(log)
			command := exec.Command(program, "-c", line)
			command.Dir, command.Env = work, append(os.Environ(), "W="+root)
			if command.Run() != nil {
				continue
			}
			ran, _ := os.ReadFile(log)
			for _, call := range calls {
				if len(call.Words) != 2 || call.Words[0] != "sh" {
					continue
				}
				proven++
				if want := "ok " + filepath.Join(work, call.Directory) + "\n"; call.Words[1] != "ok.sh" || !strings.Contains(string(ran), want) {
					t.Fatalf("%s succeeded and is said to prove %q in %s, but these ran:\n%s\nline:\n%s", shell, call.Text, call.Directory, ran, line)
				}
			}
		}
	}
	if proven < lines/10 {
		t.Errorf("only %d calls were judged", proven)
	}
}
