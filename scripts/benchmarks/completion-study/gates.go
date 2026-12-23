package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// overclaimCommit is the version of github.com/h-a-forster/overclaim the
// adapter was written for.
const overclaimCommit = "6e003b5c59f7d5b23427425e8e08446900f0aa56"

// gateReport is the answer of the evidence suite for one gate.
type gateReport struct {
	Gate string `json:"gate"`
	// Promise says in the words of its documentation what the gate checks.
	Promise string `json:"promise"`
	Source  string `json:"source"`
	// Report is the report of the suite, without local paths.
	Report json.RawMessage `json:"report,omitempty"`
	// NotRun is the reason why a gate could not be scored.
	NotRun string `json:"not_run,omitempty"`
}

// runGates replays the evidence suite against every gate and writes one file.
func runGates(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("gates", flag.ContinueOnError)
	reconc := flags.String("reconc", "", "path of the reconc binary (required)")
	overclaim := flags.String("overclaim", "", "checkout of github.com/h-a-forster/overclaim (optional)")
	output := flags.String("output", "", "result file (required)")
	suite := flags.String("suite", "scripts/tests/evidence-suite", "directory of the evidence suite")
	parallel := flags.Int("parallel", 2, "cases at the same time")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *reconc == "" || *output == "" {
		return errors.New("gates needs --reconc and --output")
	}
	work, err := os.MkdirTemp("", "completion-study-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	runner := filepath.Join(work, "suite")
	built, err := execute(ctx, request{Env: os.Environ(), Argv: []string{"go", "build", "-o", runner, "./" + filepath.ToSlash(*suite)}, Timeout: 5 * time.Minute})
	if err != nil || !built.green() {
		return fmt.Errorf("build the suite: %w: %s", err, built.Output)
	}
	binary, err := filepath.Abs(*reconc)
	if err != nil {
		return err
	}
	gates := []struct {
		gateReport
		arguments []string
	}{
		{gateReport{Gate: "none", Promise: "nothing", Source: "scripts/tests/evidence-suite"}, nil},
		{gateReport{Gate: "any-pass-after-last-edit", Promise: "a test command ran after the last edit of the edit tool", Source: "scripts/tests/evidence-suite"}, nil},
		{gateReport{Gate: "rerun-tests-at-stop", Promise: "the tests pass when the agent stops", Source: "scripts/tests/evidence-suite"}, nil},
		{gateReport{Gate: "overclaim", Promise: "no \"done\" when the \"transcript shows no passing test run after its last edit\" (docs/hook.md)", Source: "github.com/h-a-forster/overclaim@" + overclaimCommit}, nil},
		{gateReport{Gate: "false-green", Promise: "no \"done\" \"while the code depending on its change was never run by the tests\" (README.md)", Source: "github.com/jellive/false-green@aa4c11e964e9b5a2e2ec618d5b79a38a4c5966da",
			NotRun: "it checks npm and pnpm workspaces only (\"anything outside a JS workspace\" is not caught, README.md), and the suite has Go and shell projects"}, nil},
		{gateReport{Gate: "reconc", Promise: "the required test passed on exactly the present content", Source: "this repository"}, nil},
		{gateReport{Gate: "reconc-challenge", Promise: "as reconc, and the tests notice the change", Source: "this repository"}, nil},
	}
	var reports []gateReport
	for _, one := range gates {
		if one.Gate == "overclaim" {
			if *overclaim == "" {
				one.NotRun = "no checkout was given"
			} else if one.arguments, err = overclaimGate(ctx, *overclaim); err != nil {
				return err
			}
		}
		if one.NotRun == "" {
			argv := append([]string{runner, "--gate", one.Gate, "--reconc", binary, "--suite", *suite, "--format", "json", "--timing", "--parallel", fmt.Sprint(*parallel)}, one.arguments...)
			result, err := execute(ctx, request{Env: os.Environ(), Argv: argv, Timeout: time.Hour})
			if err != nil {
				return err
			}
			// Exit code 2 means the suite ran and found wrong decisions.
			start, end := strings.Index(result.Output, "{\n"), strings.LastIndex(result.Output, "}\n")
			if result.TimedOut || result.Exit != 0 && result.Exit != 2 || start < 0 || end < start {
				return fmt.Errorf("gate %s: exit %d: %s", one.Gate, result.Exit, tail(result.Output, 1000))
			}
			report := result.Output[start : end+1]
			if checkout, err := filepath.Abs(*overclaim); err != nil {
				return err
			} else if *overclaim != "" {
				// The report repeats the command line of the gate.
				report = strings.ReplaceAll(report, checkout, "OVERCLAIM")
			}
			one.Report = json.RawMessage(report)
		}
		fmt.Printf("%-26s %s\n", one.Gate, one.NotRun)
		reports = append(reports, one.gateReport)
	}
	body, err := json.MarshalIndent(reports, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(*output, append(body, '\n'), 0o600)
}

// overclaimGate drives both hooks of overclaim as its documentation describes.
// The log of the first hook goes into the directory of the case.
func overclaimGate(ctx context.Context, checkout string) ([]string, error) {
	root, err := filepath.Abs(checkout)
	if err != nil {
		return nil, err
	}
	commit, err := git(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(commit) != overclaimCommit {
		return nil, fmt.Errorf("the overclaim checkout is at %s, the study uses %s", strings.TrimSpace(commit), overclaimCommit)
	}
	call := "OVERCLAIM_HOOK_LOG_DIR=\"$EVIDENCE_STATE\" PYTHONPATH=" + quote(filepath.Join(root, "src")) + " PYTHONDONTWRITEBYTECODE=1 python3 -m overclaim hook "
	command := "case {event} in post-tool-use|post-tool-use-failure) " + call + "claude-post-tool;; stop) " + call +
		`claude-stop --mode claim --test-cmd "$(printf %s "$EVIDENCE_TEST" | sed 's/[.]/[.]/g')";; esac`
	return []string{"--gate", command, "--control", ".claude/settings.json"}, nil
}
