package challengerun

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/testresult"
)

// Random histories whose states are known: failures that came once, that were repaired and
// came back, other failures, and commits that do not build. The search never names a commit
// where the failure did not begin, and says if a younger beginning is possible.
func TestTheBeginningIsNeverWrong(t *testing.T) {
	random := rand.New(rand.NewSource(827))
	answers := map[BeginningKind]int{}
	complete := 0
	for history := range 500 {
		length := 2 + random.Intn(maxSinceCommits)
		truth := make([]pastState, length)
		state := pastSame
		for at := range truth {
			truth[at] = state
			if random.Intn(1+length/2) == 0 {
				state = []pastState{pastFine, pastFine, pastFine, pastSame, pastOther}[random.Intn(5)]
			}
			if at > 0 && random.Intn(12) == 0 {
				truth[at] = pastUnknown
			}
		}
		commits := make([]pastCommit, length)
		for at := range commits {
			commits[at].id = fmt.Sprintf("commit-%02d", at)
		}
		row := &FailureRow{ID: "m::TestOld", Match: testresult.Same}
		tried := map[int]bool{}
		err := searchBeginnings(context.Background(), commits, []*sinceSearch{newSinceSearch(row, length)}, func(at int, searches []*sinceSearch) error {
			tried[at] = true
			for _, search := range searches {
				search.states[at] = truth[at]
			}
			return nil
		})
		if err != nil || len(tried) > maxSinceStates {
			t.Fatalf("%d states, %v", len(tried), err)
		}
		answer := row.Since
		answers[answer.Kind]++
		at := 0
		for commits[at].id != answer.Commit && answer.Commit != "" {
			at++
		}
		switch answer.Kind {
		case BeganHere:
			if truth[at] != pastSame || truth[at+1] != pastFine {
				t.Fatalf("history %d: %v is no beginning in %v", history, answer, truth)
			}
			if answer.Untried == 0 {
				complete++
				for younger := range at {
					if truth[younger] != pastSame && truth[younger] != pastUnknown {
						t.Fatalf("history %d: %d did not fail, and the answer names no untried commit: %+v", history, younger, answer)
					}
				}
			}
		case BeganEarlier:
			if truth[length-1] != pastSame {
				t.Fatalf("history %d: %+v in %v", history, answer, truth)
			}
		case BeganWithin:
			if truth[at] != pastSame || answer.Reason == "" {
				t.Fatalf("history %d: %+v in %v", history, answer, truth)
			}
		default:
			t.Fatalf("history %d: %+v", history, answer)
		}
	}
	t.Logf("%v, %d of the found ones without an untried commit", answers, complete)
	if answers[BeganHere] < 150 {
		t.Errorf("only %d of 500 have an answer", answers[BeganHere])
	}
}

func TestSinceWhenATestFails(t *testing.T) {
	const command = "go test ./..."
	shop := func(price string) string { return "package shop\n\nfunc Price() int { return " + price + " }\n" }
	const passing = "package shop\n\nimport \"testing\"\n\nfunc TestPrice(t *testing.T) {\n\tif Price() != 2 {\n\t\tt.Fatal(\"wrong price\")\n\t}\n}\n"
	p := newProject(t, command, files{"go.mod": "module m.test\n\ngo 1.27\n", "shop.go": shop("2"), "shop_test.go": passing})
	step := func(message string, change files) {
		p.write(change)
		p.commit(message)
	}
	step("notes", files{"notes.md": "one\n"})
	step("Change the price\n\nCo-Authored-By: Claude <someone@example.com>\nCo-authored-by: A Person <person@example.com>", files{"shop.go": shop("3")})
	step("a comment above the test", files{"shop_test.go": strings.Replace(passing, "func Test", "// The price is two.\nfunc Test", 1)})
	step("does not build", files{"shop.go": "package shop\n\nfunc Price() int {\n"})
	step("builds again", files{"shop.go": shop("3")})
	p.write(files{"other.go": "package shop\n\nfunc Other() int { return 1 }\n"})
	report, err := Failures(t.Context(), FailureOptions{Repo: p.root, Base: "HEAD", Command: command, Since: true})
	if err != nil || len(report.Tests) != 1 || report.Tests[0].Since == nil {
		t.Fatalf("%+v %v", report, err)
	}
	since := report.Tests[0].Since
	text := since.Text()
	if since.Kind != BeganHere || since.Subject != "Change the price" || since.Agent != "Claude" || since.Untried != 0 || len(since.Skipped) != 1 {
		t.Fatalf("%+v: %s", since, text)
	}
	for _, word := range []string{"Change the price", "made with Claude", "could not start in "} {
		if !strings.Contains(text, word) {
			t.Errorf("%q is missing in %q", word, text)
		}
	}
	if strings.Contains(fmt.Sprintf("%+v", report), "person@example.com") || strings.Contains(text, "Person") {
		t.Errorf("a person is named: %s", text)
	}
}

func TestAgentOf(t *testing.T) {
	for message, want := range map[string]string{
		"x\n\nCo-Authored-By: Claude Opus <a@b.c>": "Claude", "x\n\nco-authored-by: Codex <a@b.c>": "Codex", "x\n\nEntire-Checkpoint: 12": "an agent",
		"x\n\nCo-authored-by: Claudia Codexa <a@b.c>": "", "Claude wrote this": "", "x": "",
	} {
		if got := agentOf(message); got != want {
			t.Errorf("agentOf(%q) = %q, want %q", message, got, want)
		}
	}
}
