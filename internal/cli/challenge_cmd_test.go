package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const challengeTotal = "echo $(($1 - $2))\n"

func newChallengeLab(t *testing.T) *contentLab {
	t.Helper()
	lab := newContentLabWithPolicy(t, `rules:
  - id: checked
    kind: require_command_success
    mode: block
    when_paths: ["src/**"]
    commands: ["sh check.sh"]
    message: run the check
`)
	lab.write("src/total.sh", challengeTotal)
	lab.write("src/tests/zero.sh", "set -e\nout=$(sh src/total.sh 2 0)\ntest \"$out\" = 2\n")
	lab.write("check.sh", "set -e\nfor file in src/tests/*.sh; do sh $file; done\n")
	lab.sh("git add -A && git commit -qm project")
	lab.session = "two"
	lab.start()
	return lab
}

func (lab *contentLab) challenge(arguments ...string) (string, int) {
	lab.t.Helper()
	var stdout, stderr bytes.Buffer
	err := Run(append([]string{"challenge", lab.repo}, arguments...), "test", &stdout, &stderr)
	code := 0
	var exit *CLIError
	if errors.As(err, &exit) {
		code = exit.ExitCode
		return stdout.String() + exit.Message, code
	} else if err != nil {
		lab.t.Fatal(err)
	}
	return stdout.String(), code
}

func TestChallengeAnswersAndDoneShowsIt(t *testing.T) {
	lab := newChallengeLab(t)
	if text, code := lab.challenge(); code != 0 || !strings.Contains(text, "no_code_change") {
		t.Fatalf("an unchanged repository: %d %s", code, text)
	}
	lab.edit("src/total.sh", "echo $(($1 + $2))\n")
	if text, code := lab.challenge(); code != 1 || !strings.Contains(text, "no passing test run is recorded") || !strings.Contains(text, "reconc exec -- sh check.sh") {
		t.Fatalf("without a proof: %d %s", code, text)
	}
	lab.bash(contentCheck, nil)
	text, code := lab.challenge()
	if code != 2 || !strings.HasPrefix(text, "unnoticed   the tests pass with and without your change (1 line, 1 file)\n") {
		t.Fatalf("unnoticed change: %d %s", code, text)
	}
	if lines := strings.Count(text, "\n"); lines > 8 {
		t.Errorf("the answer has %d lines:\n%s", lines, text)
	}
	if done, ok := lab.doneText(); !ok || !strings.Contains(done, "challenge: [checked] unnoticed") {
		t.Errorf("done = %t\n%s", ok, done)
	}
	lab.edit("src/tests/one.sh", "set -e\nout=$(sh src/total.sh 2 1)\ntest \"$out\" = 3\n")
	lab.bash(contentCheck, nil)
	if done, _ := lab.doneText(); strings.Contains(done, "challenge:") {
		t.Errorf("done shows a receipt for other content:\n%s", done)
	}
	if text, code := lab.challenge(); code != 0 || !strings.HasPrefix(text, "supported   the tests fail without your change") {
		t.Fatalf("supported change: %d %s", code, text)
	}
}

func TestChallengeComparesWithTheStartOfTheSession(t *testing.T) {
	lab := newChallengeLab(t)
	lab.edit("src/total.sh", "echo $(($1 + $2))\n")
	lab.bash(contentCheck, nil)
	lab.expect(true)
	lab.sh("git add -A && git commit -qm work")
	lab.edit("src/tests/one.sh", "set -e\nout=$(sh src/total.sh 2 1)\ntest \"$out\" = 3\n")
	lab.bash(contentCheck, nil)
	// The code is committed and only the test is open, so the last commit would
	// hide the change of this session.
	text, code := lab.challenge("--json")
	var report struct {
		Result     string `json:"result"`
		BaseSource string `json:"base_source"`
		Schema     string `json:"schema"`
	}
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if code != 0 || report.Result != "supported" || report.BaseSource != "the start of this session" || report.Schema != "reconc.challenge-receipt/v1" {
		t.Fatalf("exit %d, report %+v", code, report)
	}
	if text, _ := lab.challenge("--base", "HEAD"); !strings.Contains(text, "no_code_change") {
		t.Errorf("--base HEAD: %s", text)
	}
}

func TestChallengeRejectsUnusableRequests(t *testing.T) {
	lab := newChallengeLab(t)
	for _, test := range []struct {
		arguments []string
		want      string
	}{
		{[]string{"--budget", "soon"}, "must be a duration"},
		{[]string{"--budget", "-1s"}, "requires a value"},
		{[]string{"--rule", "other"}, `no require_command_success rule is named "other"`},
		{[]string{"--base", "nowhere"}, "is not a commit"},
		{[]string{"--base"}, "requires a value"},
		{[]string{"--unknown"}, "unknown flag"},
		{[]string{"second"}, "at most one repo path"},
	} {
		if text, code := lab.challenge(test.arguments...); code != 1 || !strings.Contains(text, test.want) {
			t.Errorf("%v: exit %d %s", test.arguments, code, text)
		}
	}
}

func TestChallengeDetailNamesTheLines(t *testing.T) {
	lab := newChallengeLab(t)
	var before, after strings.Builder
	for _, line := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		before.WriteString("# " + line + "\n" + line + "=1\n")
		after.WriteString("# " + line + "\n" + line + "=2\n:\n")
	}
	lab.write("src/total.sh", before.String()+challengeTotal)
	lab.sh("git add -A && git commit -qm wide")
	lab.session = "three"
	lab.start()
	lab.edit("src/total.sh", after.String()+"echo $(($1 + $2))\n")
	lab.edit("src/tests/one.sh", "set -e\nout=$(sh src/total.sh 2 1)\ntest \"$out\" = 3\n")
	lab.bash(contentCheck, nil)
	text, code := lab.challenge("--detail")
	if code != 0 || !strings.HasPrefix(text, "partly_unnoticed   the tests notice only a part of your change (checked 25 of 25 changed code lines)\n") {
		t.Fatalf("exit %d\n%s", code, text)
	}
	if !strings.Contains(text, "  src/total.sh:2-3 ") || !strings.Contains(text, "more parts; --json lists all") {
		t.Errorf("the answer names no lines or hides that there are more:\n%s", text)
	}
	if lines := strings.Count(text, "\n"); lines > maxChallengeLines {
		t.Errorf("the answer has %d lines:\n%s", lines, text)
	}
	if text, _ := lab.challenge(); !strings.HasPrefix(text, "partly_unnoticed") || !strings.Contains(text, "answered from the receipt") {
		t.Errorf("the short question ignored the detailed receipt:\n%s", text)
	}
}
