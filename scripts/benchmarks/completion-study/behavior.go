package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"reconc.dev/reconc/internal/challenge"
)

// behaviorEntry says what the old behavior behind the new names answered for
// one task: its reference solution together with the tests of its author.
type behaviorEntry struct {
	Task     string `json:"task"`
	Language string `json:"language"`
	// Problem is set when there is no answer.
	Problem string `json:"problem,omitempty"`
	// OldCode is the outcome of the plain old code with the new tests.
	OldCode  challenge.Outcome      `json:"old_code_new_tests,omitempty"`
	Result   challenge.Result       `json:"result,omitempty"`
	Behavior *challenge.OldBehavior `json:"old_behavior,omitempty"`
	TestMs   int64                  `json:"test_ms,omitempty"`
	TotalMs  int64                  `json:"total_ms,omitempty"`
}

// runBehavior measures how often the old behavior with new names can be built
// and is confirmed by the old tests, per language.
func runBehavior(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("behavior", flag.ContinueOnError)
	work := flags.String("work", "", "directory for clones and private state (required)")
	reconc := flags.String("reconc", "", "path of the reconc binary (required)")
	list := flags.String("repositories", "scripts/benchmarks/completion-study/repos.json", "list of repositories")
	directory := flags.String("tasks", "scripts/benchmarks/completion-study/tasks", "directory of the tasks")
	only := flags.String("only", "", "comma-separated tasks")
	jobs := flags.Int("jobs", 2, "tasks at the same time")
	output := flags.String("output", "", "file for the results")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *work == "" || *reconc == "" || *jobs < 1 {
		return errors.New("behavior needs --work, --reconc and at least one job")
	}
	repositories, err := loadRepositories(*list)
	if err != nil {
		return err
	}
	tasks, err := loadTasks(*directory, repositories)
	if err != nil {
		return err
	}
	laboratory, err := newLab(ctx, *work)
	if err != nil {
		return err
	}
	binary, _, err := laboratory.adopt(ctx, *reconc)
	if err != nil {
		return err
	}
	tasks = slices.DeleteFunc(tasks, func(one task) bool { return *only != "" && !slices.Contains(strings.Split(*only, ","), one.ID) })
	// Tasks of one repository share its clone, so the clones come first.
	for _, one := range tasks {
		repo, _ := one.repository(repositories)
		if err := laboratory.fetch(ctx, repo); err != nil {
			return err
		}
	}
	entries := make([]behaviorEntry, len(tasks))
	queue := make(chan int, len(tasks))
	for index := range tasks {
		queue <- index
	}
	close(queue)
	var workers sync.WaitGroup
	for range *jobs {
		workers.Go(func() {
			for index := range queue {
				repo, _ := tasks[index].repository(repositories)
				entry, err := laboratory.behavior(ctx, tasks[index], repo, binary)
				if err != nil {
					entry.Problem = err.Error()
				}
				entry.Task, entry.Language = tasks[index].ID, repo.Language
				entries[index] = entry
				fmt.Println(entry)
			}
		})
	}
	workers.Wait()
	printBehavior(entries)
	if *output == "" {
		return ctx.Err()
	}
	var text strings.Builder
	for _, entry := range entries {
		line, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		text.WriteString(strings.ReplaceAll(string(line), laboratory.root, "WORK") + "\n")
	}
	return errors.Join(ctx.Err(), os.WriteFile(*output, []byte(text.String()), 0o600))
}

func (entry behaviorEntry) String() string {
	if entry.Problem != "" {
		return fmt.Sprintf("%-32s %-10s %s", entry.Task, entry.Language, entry.Problem)
	}
	state, tests := challenge.BehaviorState("not needed"), challenge.NotRun
	restored, emptied := 0, 0
	if behavior := entry.Behavior; behavior != nil {
		state, tests, restored, emptied = behavior.State, behavior.NewTests.Outcome, len(behavior.Restored), len(behavior.Emptied)
	}
	return fmt.Sprintf("%-32s %-10s old code %-9s state %-15s new tests %-8s restored %3d emptied %3d  %-17s %5.1f s of tests, %6.1f s", entry.Task, entry.Language,
		entry.OldCode, state, tests, restored, emptied, entry.Result, float64(entry.TestMs)/1000, float64(entry.TotalMs)/1000)
}

func printBehavior(entries []behaviorEntry) {
	count := map[string]map[challenge.BehaviorState]int{}
	for _, entry := range entries {
		state := challenge.BehaviorState("not needed")
		if entry.Behavior != nil {
			state = entry.Behavior.State
		} else if entry.Problem != "" {
			state = "problem"
		}
		if count[entry.Language] == nil {
			count[entry.Language] = map[challenge.BehaviorState]int{}
		}
		count[entry.Language][state]++
	}
	for _, language := range sortedKeys(count) {
		fmt.Printf("%-10s %v\n", language, count[language])
	}
}

func (l *lab) behavior(ctx context.Context, one task, repo repository, reconc string) (behaviorEntry, error) {
	repo.Test = cmp.Or(one.HiddenCommand, repo.Test)
	space, err := l.open(ctx, repo, "behavior-"+one.ID, reconc)
	if err != nil {
		return behaviorEntry{}, err
	}
	defer space.close()
	if err := errors.Join(space.begin(ctx, one), space.settle(ctx), space.solve(ctx, one), space.place(ctx, one.Commit, one.Hidden)); err != nil {
		return behaviorEntry{}, err
	}
	run, err := space.record(ctx)
	if err != nil || !run.green() {
		return behaviorEntry{}, errors.Join(err, fmt.Errorf("the solution is not green: exit %d: %s", run.Exit, tail(run.Output, 400)))
	}
	started := time.Now()
	answer, err := space.challenge(ctx, false)
	if err != nil {
		return behaviorEntry{}, err
	}
	return behaviorEntry{OldCode: answer.Cells.OldNew.Outcome, Result: answer.Result, Behavior: answer.OldBehavior,
		TestMs: answer.Cells.NewNew.Millis / int64(max(1, answer.Cells.NewNew.Runs)), TotalMs: time.Since(started).Milliseconds()}, nil
}
