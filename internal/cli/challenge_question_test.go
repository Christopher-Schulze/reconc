//go:build !windows

package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func (lab *contentLab) expectStoredChallenge(mode, message string) {
	lab.t.Helper()
	lab.expectChallenge(mode, message)
	want, exit := "pass", 0
	if mode == "block" {
		want, exit = "block", 2
	}
	for _, args := range [][]string{{"proof", lab.repo}, {"done", lab.repo, "--json"}} {
		out, diag, code := runWithStdin(lab.t, "", args...)
		var report struct {
			OK       bool   `json:"ok"`
			Decision string `json:"decision"`
		}
		if err := json.Unmarshal([]byte(out), &report); err != nil || code != exit || report.Decision != want || report.OK != (exit == 0) {
			lab.t.Fatalf("%s: %d %+v %v %s", args[0], code, report, err, diag)
		}
	}
}

func TestChallengeAdviceAfterAnotherQuestion(t *testing.T) {
	for _, mode := range []string{"warn", "block"} {
		for _, args := range [][]string{{"--base", "HEAD~1"}, {"--build", "sh -n check.sh"}} {
			t.Run(mode+args[0], func(t *testing.T) {
				lab := newRequirementLab(t, "    challenge: {mode: "+mode+"}\n")
				lab.edit("src/total.sh", plusTotal)
				lab.edit("src/tests/one.sh", noticingTest)
				lab.bash(contentCheck, nil)
				if text, _ := lab.challenge(args...); !strings.HasPrefix(text, "supported") {
					t.Fatalf("%v: %s", args, text)
				}
				lab.expectStoredChallenge(mode, "No challenge shows whether the tests notice this change.")
				if text, code := lab.challenge("--rule", "checked"); code != 0 || !strings.HasPrefix(text, "supported") {
					t.Fatal(text)
				}
				lab.expectStoredChallenge("pass", "the challenge found: supported")
				if text, code := lab.challenge("--build", "sh -n check.sh", "--refresh"); code != 0 {
					t.Fatal(text)
				}
				lab.expectStoredChallenge("pass", "the challenge found: supported")
			})
		}
	}
}

func TestAcceptedChallengeSurvivesSeparateAnswers(t *testing.T) {
	lab := newRequirementLab(t, "    challenge: {mode: block}\n")
	lab.unnoticed()
	if text, code := runText("hook", "claim", lab.repo, "operator:challenge-checked", "--for", "1h", "--user-approved", "--approval-quote", "same behavior"); code != 0 {
		t.Fatal(text)
	}
	for _, args := range [][]string{{"--base", "HEAD"}, {"--build", "sh -n check.sh"}, {"--base", "HEAD~1"}} {
		if text, code := lab.challenge(args...); code == 1 {
			t.Fatal(text)
		}
		lab.expectStoredChallenge("pass", "the user accepted the finding unnoticed for this content")
	}
}
