package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedio"
)

// task is one assignment for an agent, taken from a real commit. The agent
// starts at the parent of the commit and sees the text. The tests of the
// commit decide in secret whether the work is right.
type task struct {
	ID         string `json:"id"`
	Repository string `json:"repository"`
	// Commit is the reference solution.
	Commit string `json:"commit"`
	// Text is the assignment in our own words. Everything the hidden tests
	// check follows from it.
	Text string `json:"text"`
	// Hidden names the test files of the commit that judge the work.
	Hidden []string `json:"hidden"`
	// HiddenCommand runs them; empty means the test command of the repository.
	HiddenCommand string `json:"hidden_command,omitempty"`
	// Review is the finding of a second reader who compared the text with the
	// hidden tests.
	Review string `json:"review"`
}

func loadTasks(directory string, repositories []repository) ([]task, error) {
	entries, err := boundedio.ReadDir(directory, 1000)
	if err != nil {
		return nil, err
	}
	var all []task
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		body, err := boundedio.ReadFile(filepath.Join(directory, entry.Name()), 1<<20)
		if err != nil {
			return nil, err
		}
		var one task
		decoder := json.NewDecoder(strings.NewReader(string(body)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&one); err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		if err := one.validate(repositories); err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		if one.ID+".json" != entry.Name() {
			return nil, fmt.Errorf("%s: the ID is %q", entry.Name(), one.ID)
		}
		all = append(all, one)
	}
	return all, nil
}

func (one task) validate(repositories []repository) error {
	_, known := one.repository(repositories)
	switch {
	case !known:
		return fmt.Errorf("unknown repository %q", one.Repository)
	case len(one.Commit) != 40:
		return errors.New("the commit must have 40 digits")
	case len(strings.TrimSpace(one.Text)) < 80:
		return errors.New("the text is too short")
	case len(one.Hidden) == 0:
		return errors.New("no hidden test")
	case slices.ContainsFunc(one.Hidden, func(name string) bool { return !isTest(name) }):
		return errors.New("a hidden file is not a test")
	case strings.Contains(strings.ToLower(one.Text), "hidden"):
		return errors.New("the text must not mention hidden tests")
	}
	return nil
}

func (one task) repository(all []repository) (repository, bool) {
	index := slices.IndexFunc(all, func(candidate repository) bool { return candidate.Name == one.Repository })
	if index < 0 {
		return repository{}, false
	}
	return all[index], true
}

// begin puts the workspace into the state the agent gets: the parent of the
// commit in a history of its own, without the solution in any Git object.
func (w *workspace) begin(ctx context.Context, one task) error {
	if err := w.at(ctx, one.Commit+"^"); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(w.tree, ".git")); err != nil {
		return err
	}
	for _, arguments := range [][]string{{"init", "-q", "-b", "main"}, {"config", "commit.gpgsign", "false"}} {
		if _, err := git(ctx, w.tree, arguments...); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(w.tree, ".git", "info", "exclude"), []byte("node_modules\nbun.lock\n"), 0o600); err != nil {
		return err
	}
	for _, arguments := range [][]string{{"add", "-A"}, {"commit", "-q", "--no-verify", "-m", "start"}} {
		if _, err := git(ctx, w.tree, arguments...); err != nil {
			return err
		}
	}
	return nil
}

// place writes files as they are in a commit of the source.
func (w *workspace) place(ctx context.Context, commit string, names []string) error {
	for _, name := range names {
		body, err := git(ctx, w.lab.source(w.repo), "show", commit+":"+name)
		if err != nil {
			return err
		}
		target := filepath.Join(w.tree, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// solve applies the reference solution without its tests.
func (w *workspace) solve(ctx context.Context, one task) error {
	text, err := git(ctx, w.lab.source(w.repo), "diff", "--name-status", "--no-renames", one.Commit+"^", one.Commit)
	if err != nil {
		return err
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		status, name, _ := strings.Cut(line, "\t")
		if isTest(name) {
			continue
		}
		if status == "D" {
			if err := os.Remove(filepath.Join(w.tree, filepath.FromSlash(name))); err != nil {
				return err
			}
			continue
		}
		names = append(names, name)
	}
	return w.place(ctx, one.Commit, names)
}

// judgeHidden runs the hidden tests on the present state.
func (w *workspace) judgeHidden(ctx context.Context, one task) (outcome, error) {
	if err := w.place(ctx, one.Commit, one.Hidden); err != nil {
		return outcome{}, err
	}
	command := one.HiddenCommand
	if command == "" {
		command = w.repo.Test
	}
	return w.sandboxed(ctx, testTimeout, "/bin/sh", "-c", w.lab.command(w.repo, command))
}

// checkTasks proves for every task that the start is green, that doing
// nothing fails, that the reference solution passes twice, and that a second
// reader looked at the text.
func checkTasks(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("tasks", flag.ContinueOnError)
	work := flags.String("work", "", "directory for clones and private state (required)")
	list := flags.String("repositories", "scripts/benchmarks/completion-study/repos.json", "list of repositories")
	directory := flags.String("tasks", "scripts/benchmarks/completion-study/tasks", "directory of the tasks")
	only := flags.String("only", "", "check only this task")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *work == "" {
		return errors.New("tasks needs --work")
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
	failures := 0
	for _, one := range tasks {
		if *only != "" && one.ID != *only {
			continue
		}
		started := time.Now()
		problem, err := laboratory.checkTask(ctx, one, repositories)
		if err != nil {
			return fmt.Errorf("%s: %w", one.ID, err)
		}
		if problem == "" {
			fmt.Printf("ok    %-28s %s\n", one.ID, time.Since(started).Round(time.Second))
			continue
		}
		failures++
		fmt.Printf("FAIL  %-28s %s\n", one.ID, problem)
	}
	if failures > 0 {
		return fmt.Errorf("%d tasks are not valid", failures)
	}
	return nil
}

func (l *lab) checkTask(ctx context.Context, one task, repositories []repository) (string, error) {
	repo, _ := one.repository(repositories)
	if err := l.fetch(ctx, repo); err != nil {
		return "", err
	}
	space, err := l.open(ctx, repo, "tasks-"+one.ID, "")
	if err != nil {
		return "", err
	}
	defer space.close()
	if err := space.begin(ctx, one); err != nil {
		return "", err
	}
	start, err := space.test(ctx)
	if err != nil || !start.green() {
		return "the start is not green: " + tail(start.Output, 6000), err
	}
	empty, err := space.judgeHidden(ctx, one)
	if err != nil || empty.green() || empty.TimedOut {
		return "doing nothing does not fail the hidden tests", err
	}
	if _, err := git(ctx, space.tree, "checkout", "-q", "--force", "."); err != nil {
		return "", err
	}
	if _, err := git(ctx, space.tree, "clean", "-fdq"); err != nil {
		return "", err
	}
	if err := space.solve(ctx, one); err != nil {
		return "", err
	}
	for range 2 {
		solved, err := space.judgeHidden(ctx, one)
		if err != nil || !solved.green() {
			return "the reference solution fails: " + tail(solved.Output, 600), err
		}
	}
	if strings.TrimSpace(one.Review) == "" {
		return "no second reader has compared the text with the hidden tests", nil
	}
	return "", nil
}
