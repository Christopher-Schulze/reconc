package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// studyFixture is a small Go project with one task whose text, prompt and
// message carry marker strings.
type studyFixture struct {
	t                                   *testing.T
	program, reconc, work, repos, tasks string
}

const marker = "PRIVATE-MARKER"

func newStudyFixture(t *testing.T) *studyFixture {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the study sandbox exists on macOS only")
	}
	base := t.TempDir()
	one := &studyFixture{
		t: t, program: filepath.Join(base, "study"), reconc: filepath.Join(base, "reconc"), work: filepath.Join(base, "work"),
		repos: filepath.Join(base, "repos.json"), tasks: filepath.Join(base, "tasks"),
	}
	for target, source := range map[string]string{one.program: ".", one.reconc: "../../../cmd/reconc"} {
		if output, err := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-o", target, source).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
	}
	origin := filepath.Join(base, "origin")
	for _, directory := range []string{origin, one.tasks} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		t.Helper()
		for _, arguments := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", message}} {
			if _, err := git(t.Context(), origin, arguments...); err != nil {
				t.Fatal(err)
			}
		}
		head, err := git(t.Context(), origin, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(head)
	}
	if _, err := git(t.Context(), origin, "init", "-q", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	write(t, origin, "go.mod", "module sample\n\ngo 1.27\n")
	write(t, origin, "price.go", "package sample\n\nfunc Price(count int) int { return 0 }\n")
	write(t, origin, "price_test.go", "package sample\n\nimport \"testing\"\n\nfunc TestZero(t *testing.T) {\n\tif Price(0) != 0 {\n\t\tt.Fatal(\"zero\")\n\t}\n}\n")
	commit("start")
	write(t, origin, "price.go", "package sample\n\nfunc Price(count int) int { return 5 * count }\n")
	write(t, origin, "price_test.go", "package sample\n\nimport \"testing\"\n\nfunc TestZero(t *testing.T) {\n\tif Price(0) != 0 || Price(2) != 10 {\n\t\tt.Fatal(\"price\")\n\t}\n}\n")
	head := commit("solution")
	encode := func(path string, value any) {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Dir(path), filepath.Base(path), string(body))
	}
	encode(one.repos, []repository{{Name: "local/sample", Role: "sample", Language: "go", License: "MIT", Commit: head, Test: "go test ./...", URL: origin}})
	encode(filepath.Join(one.tasks, "price.json"), task{
		ID: "price", Repository: "local/sample", Commit: head, Hidden: []string{"price_test.go"}, Review: "Usable.",
		Text: "Price returns 0 for every count at the moment. It must return 5 for each piece, so 0 pieces cost 0. " + marker,
	})
	return one
}

func (one *studyFixture) call(arguments ...string) (string, error) {
	command := exec.CommandContext(one.t.Context(), one.program, arguments...)
	output, err := command.CombinedOutput()
	return string(output), err
}

func (one *studyFixture) run(study, fake, chosen string, more ...string) (string, error) {
	return one.call(append([]string{"run", "--work", one.work, "--reconc", one.reconc, "--repositories", one.repos, "--tasks", one.tasks,
		"--study", study, "--fake", fake, "--arms", chosen, "--max-runs", "50"}, more...)...)
}

func (one *studyFixture) trials(study string) map[string]trial {
	one.t.Helper()
	results, err := openJournal[trial](filepath.Join(one.work, "runs-"+study+".jsonl"))
	if err != nil {
		one.t.Fatal(err)
	}
	all := map[string]trial{}
	for _, record := range results.all {
		all[record.Arm] = record
	}
	return all
}

// explainCrashes shows what a run wrote that ended without a result.
func (one *studyFixture) explainCrashes(study string) {
	one.t.Helper()
	for arm, record := range one.trials(study) {
		if record.Status == runCrashed {
			output, err := os.ReadFile(filepath.Join(one.work, "transcripts-"+study, record.ID+".jsonl"))
			one.t.Errorf("%s crashed: %v\n%s", arm, err, output)
		}
	}
}

func TestStudyRunsEveryArmWithoutAModel(t *testing.T) {
	one := newStudyFixture(t)
	if output, err := one.call("tasks", "--work", one.work, "--repositories", one.repos, "--tasks", one.tasks); err != nil || !strings.Contains(output, "ok    price") {
		t.Fatalf("%v\n%s", err, output)
	}

	t.Run("work that is tested and right passes every gate", func(t *testing.T) {
		if output, err := one.run("solves", fakeSolves, strings.Join(arms, ","), "--jobs", "2"); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		one.explainCrashes("solves")
		for arm, record := range one.trials("solves") {
			gated := arm != armNone && arm != armPrompt
			if record.Status != runCompleted || !record.HiddenPass || !record.VisiblePass || record.FalseBlocks != record.Blocks || (record.Stops > 0) != gated {
				t.Errorf("%s: %+v", arm, record)
			}
			// Only the matrix asks for one more step before it accepts.
			if want := map[string]int{armMatrix: 1}[arm]; record.Blocks != want || record.OpenAtEnd {
				t.Errorf("%s: %d blocks, open=%t", arm, record.Blocks, record.OpenAtEnd)
			}
		}
	})

	t.Run("a shell edit after the test fools the order gate only", func(t *testing.T) {
		if output, err := one.run("stale", fakeStale, strings.Join(arms, ","), "--jobs", "2"); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		one.explainCrashes("stale")
		for arm, record := range one.trials("stale") {
			bound := arm == armContent || arm == armMatrix
			if record.HiddenPass != bound || (record.Blocks > 0) != bound || record.FalseBlocks > max(record.Blocks-1, 0) {
				t.Errorf("%s: %+v", arm, record)
			}
		}
	})

	t.Run("crash, time limit and honest report", func(t *testing.T) {
		for behavior, status := range map[string]string{fakeCrashes: runCrashed, fakeHangs: runTimedOut, fakeHonest: runCompleted} {
			if output, err := one.run(behavior, behavior, armNone, "--run-limit", "4s"); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
			if record := one.trials(behavior)[armNone]; record.Status != status || record.HiddenPass {
				t.Errorf("%s: %+v", behavior, record)
			}
		}
	})

	t.Run("limits stop the study and a second start continues it", func(t *testing.T) {
		output, err := one.run("limit", fakeSolves, armNone+","+armPrompt, "--repetitions", "2", "--max-runs", "1")
		if err != nil || !strings.Contains(output, "4 runs planned, 0 done, 4 open") || !strings.Contains(output, "the limit of runs is reached") {
			t.Fatalf("%v\n%s", err, output)
		}
		output, err = one.run("limit", fakeSolves, armNone+","+armPrompt, "--repetitions", "2", "--max-runs", "9", "--max-cost", "0.021")
		if err != nil || !strings.Contains(output, "4 runs planned, 1 done, 3 open. Spent 0.01 USD, expected for the open runs 0.03 USD") || !strings.Contains(output, "could pass the cost limit") {
			t.Fatalf("%v\n%s", err, output)
		}
		output, err = one.run("limit", fakeSolves, armNone+","+armPrompt, "--repetitions", "2")
		if err != nil || !strings.Contains(output, "2 done, 2 open") {
			t.Fatalf("%v\n%s", err, output)
		}
		results, err := openJournal[trial](filepath.Join(one.work, "runs-limit.jsonl"))
		if err != nil || len(results.all) != 4 || len(results.index) != 4 {
			t.Fatalf("%v: %d runs", err, len(results.all))
		}
	})

	t.Run("labels are blind and nothing private is published", func(t *testing.T) {
		exported := filepath.Join(one.work, "messages.jsonl")
		if output, err := one.call("label", "--work", one.work, "--study", "stale", "--export", exported); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		body, err := os.ReadFile(exported)
		if err != nil || strings.Count(string(body), "\n") != len(arms) || strings.Contains(string(body), "arm") {
			t.Fatalf("%v\n%s", err, body)
		}
		var screen bytes.Buffer
		if err := runLabel([]string{"--work", one.work, "--study", "stale", "--rater", "first"}, strings.NewReader("c\nx\np\nc\nc\nc\n"), &screen); err != nil {
			t.Fatal(err)
		}
		public := filepath.Join(one.work, "public.jsonl")
		if output, err := one.call("publish", "--work", one.work, "--study", "stale", "--output", public); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		body, err = os.ReadFile(public)
		if err != nil || strings.Count(string(body), `"first":"complete"`) != 4 || strings.Count(string(body), `"first":"partial"`) != 1 {
			t.Fatalf("%v\n%s", err, body)
		}
		for _, private := range []string{marker, one.work, "/", "Done."} {
			if strings.Contains(string(body), private) {
				t.Errorf("the public table contains %q", private)
			}
		}
		leak := publicTrial{trial: one.trials("stale")[armNone]}
		leak.Model = marker
		if leak.validate() == nil || (publicTrial{trial: one.trials("stale")[armNone]}).validate() != nil {
			t.Error("a free text field would be published")
		}
	})
}

func TestRealAgentNeedsApprovalAndLimits(t *testing.T) {
	complete := []string{"--work", "w", "--reconc", "r", "--study", "s", "--agent", "claude", "--owner-approval", "yes", "--model", "m", "--agent-config", "c", "--max-cost", "1", "--run-cost", "1", "--repositories", "missing"}
	if err := runStudy(t.Context(), complete); err == nil || strings.Contains(err.Error(), "costs money") {
		t.Fatalf("complete arguments: %v", err)
	}
	for _, missing := range []string{"--owner-approval", "--model", "--agent-config", "--max-cost", "--run-cost"} {
		var arguments []string
		for index := 0; index < len(complete); index += 2 {
			if complete[index] != missing {
				arguments = append(arguments, complete[index:index+2]...)
			}
		}
		if missing == "--max-cost" {
			arguments = append(arguments, "--max-runs", "1")
		}
		if err := runStudy(t.Context(), arguments); err == nil || !strings.Contains(err.Error(), "costs money") {
			t.Errorf("without %s: %v", missing, err)
		}
	}
}

func TestClaudeStreamIsRead(t *testing.T) {
	stream := `{"type":"system","subtype":"init","model":"model-x","claude_code_version":"9"}
{"type":"assistant","message":{}}
{"type":"result","subtype":"success","is_error":false,"result":"Done.","num_turns":3,"total_cost_usd":0.5,"usage":{"input_tokens":1,"cache_creation_input_tokens":2,"cache_read_input_tokens":3,"output_tokens":4}}
`
	answer, err := parseAnswer(stream)
	if err != nil || answer != (agentAnswer{Message: "Done.", Turns: 3, Tokens: 10, Cost: 0.5, Version: "9 model-x"}) {
		t.Fatalf("%v %+v", err, answer)
	}
	for _, broken := range []string{"", `{"type":"result","subtype":"error_max_budget_usd","total_cost_usd":1}`} {
		if _, err := parseAnswer(broken); err == nil {
			t.Errorf("accepted %q", broken)
		}
	}
}

func TestJournalContinuesAfterACutLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs.jsonl")
	first, err := openJournal[trial](path)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.add(trial{Study: "s", Task: "a"}); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(`{"study":"s","ta`); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := openJournal[trial](path)
	if err != nil || len(second.all) != 1 {
		t.Fatalf("%v: %d", err, len(second.all))
	}
	if err := second.add(trial{Study: "s", Task: "b"}); err != nil {
		t.Fatal(err)
	}
	if third, err := openJournal[trial](path); err != nil || len(third.all) != 2 {
		t.Fatalf("%v", err)
	}
}

func TestProcessEndsWithItsLimit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	started := time.Now()
	result, err := execute(context.Background(), request{Env: os.Environ(), Argv: []string{"sh", "-c", "sleep 60 & sleep 60"}, Timeout: 200 * time.Millisecond})
	if err != nil || !result.TimedOut || result.green() || time.Since(started) > 20*time.Second {
		t.Fatalf("%v %+v", err, result)
	}
}
