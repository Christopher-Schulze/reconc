package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Another agent that commits, or works in its own session, while check, ci or
// done judge the repository costs another attempt, not the answer.
func TestADecisionSurvivesOtherWorkAtTheSameTime(t *testing.T) {
	for _, command := range [][]string{{"check"}, {"ci", "--staged"}, {"done"}} {
		for disturbances, code := range map[int]int{0: 0, 2: 0, 9: 1} {
			t.Run(command[0]+" "+strconv.Itoa(disturbances), func(t *testing.T) {
				lab := newContentLabWithPolicy(t, `rules:
  - id: script
    kind: require_script
    mode: block
    when_paths: ["src/**"]
    script: other.sh
    message: the script has to pass
`)
				counter := filepath.Join(t.TempDir(), "left")
				if err := os.WriteFile(counter, []byte(strconv.Itoa(disturbances)), 0o600); err != nil {
					t.Fatal(err)
				}
				lab.write("other.sh", "#!/bin/sh\nleft=$(cat '"+counter+"')\n[ \"$left\" -gt 0 ] || exit 0\necho $((left - 1)) > '"+counter+
					"'\ngit update-ref HEAD \"$(git commit-tree 'HEAD^{tree}' -p HEAD -m other)\"\n")
				lab.sh("chmod +x other.sh && git add other.sh && git commit -qm script")
				lab.write("src/a.txt", "changed\n")
				lab.sh("git add src/a.txt")
				stdout, stderr, got := runWithStdin(t, "", append(command, lab.repo)...)
				if got != code {
					t.Fatalf("exit %d, want %d\n%s\n%s", got, code, stdout, stderr)
				}
				left, err := os.ReadFile(counter)
				if err != nil {
					t.Fatal(err)
				}
				attempts := disturbances
				if remaining, err := strconv.Atoi(strings.TrimSpace(string(left))); err != nil {
					t.Fatal(err)
				} else {
					attempts -= remaining
				}
				if want := min(disturbances, 3); attempts != want {
					t.Fatalf("%d attempts were disturbed, want %d", attempts, want)
				}
			})
		}
	}
}

// Without an answer the message says what kept moving.
func TestAMovingRepositoryIsNamed(t *testing.T) {
	lab := newContentLabWithPolicy(t, `rules:
  - id: script
    kind: require_script
    mode: block
    when_paths: ["src/**"]
    script: other.sh
    message: the script has to pass
`)
	lab.write("other.sh", "#!/bin/sh\necho x >> src/a.txt\n")
	lab.sh("chmod +x other.sh && git add other.sh && git commit -qm script")
	lab.write("src/a.txt", "changed\n")
	var stdout, stderr strings.Builder
	err := Run([]string{"check", lab.repo}, "test", &stdout, &stderr)
	if ExitCode(err) != 1 || !strings.Contains(err.Error(), "changed during policy evaluation (files); retry") {
		t.Fatalf("check = %v\n%s%s", err, stdout.String(), stderr.String())
	}
}
