// Command completion-study collects the data of the evaluation: the change
// matrix on public commits, the evidence suite against completion gates, and
// the experiment with agents. See README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "completion-study:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, arguments []string) error {
	if len(arguments) == 0 {
		return errors.New("name a command: matrix, behavior, gates, sessions, tasks, run, label, publish")
	}
	switch arguments[0] {
	case "matrix":
		return runMatrix(ctx, arguments[1:])
	case "behavior":
		return runBehavior(ctx, arguments[1:])
	case "run":
		return runStudy(ctx, arguments[1:])
	case "label":
		return runLabel(arguments[1:], os.Stdin, os.Stdout)
	case "publish":
		return runPublish(arguments[1:])
	case "fake-agent":
		return runFakeAgent(ctx, arguments[1:])
	case "order-gate":
		return runOrderGate(arguments[1:], os.Stdin, os.Stdout)
	case "tap":
		return runTap(ctx, arguments[1:])
	case "tasks":
		return checkTasks(ctx, arguments[1:])
	case "sessions":
		return runSessions(ctx, arguments[1:])
	case "gates":
		return runGates(ctx, arguments[1:])
	}
	return fmt.Errorf("unknown command %q", arguments[0])
}

func runMatrix(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("matrix", flag.ContinueOnError)
	work := flags.String("work", "", "directory for clones and private state (required)")
	reconc := flags.String("reconc", "", "path of the reconc binary (required)")
	list := flags.String("repositories", "scripts/benchmarks/completion-study/repos.json", "list of repositories")
	role := flags.String("role", "sample", "sample or development")
	only := flags.String("only", "", "comma-separated repository names")
	jobs := flags.Int("jobs", 3, "repositories at the same time")
	selectOnly := flags.Bool("select-only", false, "find the sample and stop before any result")
	hours := flags.Float64("hours", 8, "machine time limit")
	output := flags.String("output", "", "file for the results without local paths, written when the run is complete")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *work == "" || *reconc == "" || *jobs < 1 {
		return errors.New("matrix needs --work, --reconc and at least one job")
	}
	repositories, err := loadRepositories(*list)
	if err != nil {
		return err
	}
	repositories = slices.DeleteFunc(repositories, func(one repository) bool {
		return one.Role != *role || *only != "" && !slices.Contains(strings.Split(*only, ","), one.Name)
	})
	laboratory, err := newLab(ctx, *work)
	if err != nil {
		return err
	}
	binary, version, err := laboratory.adopt(ctx, *reconc)
	if err != nil {
		return err
	}
	results, err := openJournal[entry](filepath.Join(laboratory.root, "matrix-"+*role+".jsonl"))
	if err != nil {
		return err
	}
	started := time.Now()
	study := &matrixRun{
		lab: laboratory, results: results, selectOnly: *selectOnly, reconc: binary, version: version, deadline: started.Add(time.Duration(*hours * float64(time.Hour))),
		progress: func(line string) { fmt.Printf("%7s %s\n", time.Since(started).Round(time.Second), line) },
	}
	if err := study.all(ctx, repositories, *jobs); err != nil || *output == "" {
		return err
	}
	return publishMatrix(results.all, laboratory.root, *output)
}
