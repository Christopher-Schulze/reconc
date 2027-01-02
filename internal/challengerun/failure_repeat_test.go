package challengerun

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/testresult"
)

func TestTheExactTest(t *testing.T) {
	// One of the known values: 1 of 8 against 6 of 8.
	if got := moreOftenByChance(1, 6, 8); math.Abs(got-0.0203) > 0.0002 {
		t.Errorf("1 against 6 of 8: %f", got)
	}
	if got := moreOftenByChance(0, 0, 8); got != 1 {
		t.Errorf("no failure at all: %f", got)
	}
	for before := range flakyRuns + 1 {
		for now := range flakyRuns + 1 {
			kind := decideRepeats(before, now, true)
			if open := kind == FlakyBefore; open && (before == 0 || before == flakyRuns || now == 0 || now == flakyRuns || moreOftenByChance(before, now, flakyRuns) <= clearlyMore) {
				t.Errorf("%d before and %d now: %s", before, now, kind)
			}
			if decideRepeats(before, now, false) == FlakyBefore {
				t.Errorf("%d before and %d now stays open with another failure", before, now)
			}
		}
	}
}

func TestSimulatedFlakyTests(t *testing.T) {
	random := rand.New(rand.NewSource(825))
	count := func(rate float64) (failed int) {
		for range flakyRuns {
			if random.Float64() < rate {
				failed++
			}
		}
		return failed
	}
	const each = 2000
	for _, test := range []struct {
		before, now float64
		least, most float64
	}{
		{0, 1, 0, 0}, {0, 0.5, 0, 0}, {1, 1, 0, 0},
		{0.5, 0.5, 0.9, 1}, {0.3, 0.3, 0.8, 1}, {0.2, 0.2, 0.6, 0.8},
		{0.1, 0.9, 0, 0.12}, {0.5, 1, 0, 0},
	} {
		answers := map[FlakyKind]int{}
		for range each {
			answers[decideRepeats(count(test.before), count(test.now), true)]++
		}
		open := float64(answers[FlakyBefore]) / each
		t.Logf("%.1f before, %.1f now: %v", test.before, test.now, answers)
		if open < test.least || open > test.most {
			t.Errorf("%.1f before, %.1f now: %.2f stay open, want %.2f to %.2f", test.before, test.now, open, test.least, test.most)
		}
	}
}

// flakyTests is a package with one test for each body. A test fails in the runs that a pattern
// names: one for the earlier state and one for the present one. The count lives outside of the
// private copies.
func flakyTests(directory string, bodies []string) files {
	var tests strings.Builder
	fmt.Fprintf(&tests, `package shop

import (
	"os"
	"strings"
	"testing"
	"time"
)

var _ = time.Now

func fails(t *testing.T) bool {
	name := %q + "/" + t.Name() + "-" + State()
	pattern, _ := os.ReadFile(name)
	count, _ := os.ReadFile(name + "-count")
	if err := os.WriteFile(name+"-count", append(count, '.'), 0o600); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(pattern))[len(count)%%len(strings.TrimSpace(string(pattern)))] == 'F'
}
`, directory)
	for index, body := range bodies {
		fmt.Fprintf(&tests, "\nfunc TestSometimes%d(t *testing.T) {\n\tif fails(t) {\n\t\t%s\n\t}\n}\n", index, body)
	}
	return files{"go.mod": "module m.test\n\ngo 1.27\n", "shop_test.go": tests.String(), "state.go": "package shop\n\nfunc State() string { return \"before\" }\n"}
}

// All cases are tests of one package, so one comparison repeats them together.
func TestAFlakyTestIsRepeated(t *testing.T) {
	const command = "go test ./..."
	tests := []struct {
		name, before, now, body string
		kind                    FlakyKind
		clear                   bool
	}{
		{"as often as before", "FP", "FP", `t.Fatal("lost")`, FlakyBefore, true},
		{"only since the change", "P", "FP", `t.Fatal("lost")`, FlakySince, false},
		{"clearly more often", "PPPPPPPF", "FFFFFFFFP", `t.Fatal("lost")`, FlakyMore, false},
		{"every time", "FP", "F", `t.Fatal("lost")`, AlwaysFails, false},
		{"another failure", "FP", "FP", `t.Fatal("lost", State())`, OtherFailure, false},
		{"a message that varies", "FP", "FP", `t.Fatal("lost", time.Now().UnixNano())`, MessageVaries, false},
	}
	directory := t.TempDir()
	var bodies []string
	for index, test := range tests {
		bodies = append(bodies, test.body)
		for state, pattern := range map[string]string{"before": test.before, "now": test.now} {
			if err := os.WriteFile(filepath.Join(directory, fmt.Sprintf("TestSometimes%d-%s", index, state)), []byte(pattern), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	p := newProject(t, command, flakyTests(directory, bodies))
	p.write(files{"state.go": "package shop\n\nfunc State() string { return \"now\" }\n"})
	report, err := Failures(t.Context(), FailureOptions{Repo: p.root, Base: "HEAD", Command: command, Flaky: true})
	if err != nil || len(report.Tests) != len(tests) {
		t.Fatalf("%+v %v", report, err)
	}
	for index, test := range tests {
		row := only(t, report, fmt.Sprintf("TestSometimes%d", index))
		if row.Repeats == nil || row.Repeats.Kind != test.kind || row.old() != test.clear {
			t.Errorf("%s: %+v: %s", test.name, row.Repeats, row.Reason)
		}
		t.Log(test.name+":", row.Reason)
	}
}

// Without the reason "flaky" a stable test is not repeated.
func TestAStableTestIsNotRepeated(t *testing.T) {
	const command = "go test ./..."
	p := newProject(t, command, files{"go.mod": "module m.test\n\ngo 1.27\n", "a.go": "package a\n\nfunc A() int { return 1 }\n",
		"a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tif A() != 1 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n"})
	p.write(files{"a.go": "package a\n\nfunc A() int { return 2 }\n"})
	report := p.compare(t, command)
	if report.Tests[0].Repeats != nil || report.Runs > 6 {
		t.Errorf("%d runs, %+v", report.Runs, report.Tests[0])
	}
	again, err := Failures(t.Context(), FailureOptions{Repo: p.root, Base: "HEAD", Command: command, Flaky: true})
	if err != nil || again.Tests[0].Repeats == nil || again.Tests[0].Repeats.Kind != AlwaysFails || again.Clear() {
		t.Errorf("%+v %v", again, err)
	}
}

func TestACommandThatStopsBeforeTheFirstTest(t *testing.T) {
	for _, test := range []struct{ name, command, code, want string }{
		{"a build error", "go test ./...", "package a\n\nfunc A() int { return missing }\n", "undefined: missing"},
		{"a missing program", "reconc-no-such-runner --all", "package a\n", "not found"},
	} {
		p := newProject(t, test.command, files{"go.mod": "module m.test\n\ngo 1.27\n", "a.go": "package a\n",
			"a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n"})
		p.write(files{"a.go": test.code})
		started := time.Now()
		report, err := Failures(t.Context(), FailureOptions{Repo: p.root, Base: "HEAD", Command: test.command})
		if err != nil || !strings.Contains(report.Stopped, test.want) || report.Clear() {
			t.Errorf("%s: %q, %+v, %v (%s)", test.name, report.Stopped, report, err, time.Since(started))
		}
	}
	if row := (FailureRow{Match: testresult.CannotTell}); row.old() {
		t.Error("an uncertain failure counts as old")
	}
}

// The end of a turn hands its own deadline in. Reaching it is a matter of time and no
// interruption by a person.
func TestADeadlineOfTheCallerIsATimeLimit(t *testing.T) {
	const command = "go test ./..."
	p := newProject(t, command, files{"go.mod": "module m.test\n\ngo 1.27\n", "a.go": "package a\n",
		"a_test.go": "package a\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestA(t *testing.T) { time.Sleep(time.Minute) }\n"})
	p.write(files{"a.go": "package a\n\nfunc A() {}\n"})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	report, err := Failures(ctx, FailureOptions{Repo: p.root, Base: "HEAD", Command: command, Budget: 3 * time.Second})
	if err != nil || !slices.Contains(report.Gaps, timeLimitReached) {
		t.Errorf("%+v %v", report.Gaps, err)
	}
}
