package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/challengerun"
)

const challengeTotal = "echo $(($1 - $2))\n"

func newChallengeLab(t *testing.T) *contentLab {
	t.Helper()
	return newChallengeLabWithPolicy(t, challengePolicy(""))
}

func newChallengeLabWithPolicy(t *testing.T, rules string) *contentLab {
	t.Helper()
	lab := newContentLabWithPolicy(t, rules)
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

func TestChallengeNamesWhatTheOldBehaviorShowed(t *testing.T) {
	cell := func(outcome challenge.Outcome) challenge.Cell { return challenge.Cell{Outcome: outcome, Runs: 1} }
	part := func(state challenge.PartState) *challenge.Detail {
		return &challenge.Detail{CodeLines: 4, Parts: []challenge.Part{{Path: "a.go", Kind: challenge.PartHunk, Start: 1, End: 4, Lines: 4, State: state}}}
	}
	behavior := func(outcome challenge.Outcome, outside *challenge.Detail, tests ...challenge.TestLabel) *challenge.OldBehavior {
		return &challenge.OldBehavior{State: challenge.BehaviorConfirmed, NewTests: cell(outcome), Tests: tests, Outside: outside,
			Emptied: []challenge.Function{{Path: "a.go", Name: "Twice"}}, Restored: []challenge.Function{{Path: "a.go", Name: "Total"}}}
	}
	for _, test := range []struct {
		name     string
		result   challenge.Result
		behavior *challenge.OldBehavior
		want     []string
		wantNot  string
	}{
		{"supported", challenge.Supported, behavior(challenge.Red, part(challenge.NotTried), challenge.TestLabel{Name: "TestTwice", Shows: challenge.ShowsNew}, challenge.TestLabel{Name: "TestZero", Shows: challenge.ShowsOld}),
			[]string{"supported   the tests fail with the old behavior behind the new names", "show the new behavior  TestTwice\n", "guard the old one      TestZero\n", "not taken back         4 lines outside of functions"}, "no test notices"},
		{"unnoticed", challenge.Unnoticed, behavior(challenge.Green, nil, challenge.TestLabel{Name: "TestTwice", Shows: challenge.ShowsOld}),
			[]string{"the tests also pass with the old behavior behind the new names", "no test notices        Twice, Total\n", "Otherwise add a test"}, "guard"},
		{"partly", challenge.PartlyUnnoticed, behavior(challenge.Green, part(challenge.Noticed)), []string{"no test notices        Twice, Total\n", "tests notice           4 lines outside of functions"}, "not taken back"},
		{"no answer", challenge.Supported, &challenge.OldBehavior{State: challenge.BehaviorOldTestsFail}, []string{"the tests fail without your change", "gave no answer: old tests fail on it."}, "no test notices"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			renderChallenge(&output, challengerun.Report{Receipt: challenge.Receipt{Result: test.result, OldBehavior: test.behavior,
				Cells: challenge.Cells{OldNew: cell(challenge.Red)}, Files: challenge.FileGroups{Code: []string{"a.go"}}, ChangedLines: 9}})
			for _, want := range test.want {
				if !strings.Contains(output.String(), want) {
					t.Errorf("want %q in:\n%s", want, output.String())
				}
			}
			if strings.Contains(output.String(), test.wantNot) {
				t.Errorf("unexpected %q in:\n%s", test.wantNot, output.String())
			}
		})
	}
}

// The answer must not claim more than the runs showed.
func TestChallengeWordsOnlyWhatWasRun(t *testing.T) {
	cell := func(outcome challenge.Outcome) challenge.Cell { return challenge.Cell{Outcome: outcome, Runs: 1} }
	detail := func(state challenge.PartState) *challenge.Detail {
		return &challenge.Detail{CodeLines: 30, CheckedLines: 10, Parts: []challenge.Part{
			{Path: "a.go", Kind: challenge.PartHunk, Start: 1, End: 10, Lines: 10, State: state},
			{Path: "a.go", Kind: challenge.PartHunk, Start: 20, End: 39, Lines: 20, State: challenge.NotCheckable},
		}}
	}
	const undecided = "The previous tests fail on your code; the runs did not settle whether they passed before."
	for _, test := range []struct {
		name          string
		result        challenge.Result
		cells         challenge.Cells
		detail        *challenge.Detail
		want, wantNot string
	}{
		{"old code passes", challenge.Unnoticed, challenge.Cells{OldNew: cell(challenge.Green)}, nil, "the tests pass with and without your change", undecided},
		{"old code does not build", challenge.Unnoticed, challenge.Cells{OldNew: cell(challenge.NoBuild)}, detail(challenge.PartUnnoticed),
			"no test notices the lines that could be checked (checked 10 of 30 changed code lines)", "with and without"},
		{"old code does not build, not loaded", challenge.NotLoaded, challenge.Cells{OldNew: cell(challenge.NoBuild)}, detail(challenge.PartNotLoaded),
			"the test command never loads the files that could be checked", "loads the changed files"},
		{"old tests fail, comparison ended early", challenge.Unnoticed, challenge.Cells{OldNew: cell(challenge.Green), NewOld: cell(challenge.Red), OldOld: cell(challenge.Timeout)}, nil, undecided, "\x00"},
		{"old tests failed before", challenge.Unnoticed, challenge.Cells{OldNew: cell(challenge.Green), NewOld: cell(challenge.Red), OldOld: cell(challenge.Red)}, nil, "with and without", undecided},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			renderChallenge(&output, challengerun.Report{Receipt: challenge.Receipt{Result: test.result, Cells: test.cells, Detail: test.detail}})
			if text := output.String(); !strings.Contains(text, test.want) || strings.Contains(text, test.wantNot) {
				t.Fatalf("want %q and not %q in:\n%s", test.want, test.wantNot, text)
			}
		})
	}
}
