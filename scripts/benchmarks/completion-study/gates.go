package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedio"
)

// overclaimCommit is the version of github.com/h-a-forster/overclaim the
// adapter was written for.
const overclaimCommit = "6e003b5c59f7d5b23427425e8e08446900f0aa56"

// The two other gates bind a result to the content of the files.
const (
	stalegreenCommit = "9e4cbca4787558ea739c2e4ae9cc8314cdc9c173"
	alibiCommit      = "8e1c5674933e46ec775d2dcfea935b3fff68df2d"
)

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
	stalegreen := flags.String("stalegreen", "", "checkout of github.com/pavangupta352/stalegreen (optional)")
	alibi := flags.String("alibi", "", "checkout of github.com/codegobrrrr9/alibi (optional)")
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
	// alibi does nothing when its path contains a link, as the temporary
	// directory of macOS does.
	if work, err = filepath.EvalSymlinks(work); err != nil {
		return err
	}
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
		{gateReport{Gate: "stalegreen", Promise: "\"done\" is \"blocked when the evidence is stale, failed or masked\" (README.md)", Source: "github.com/pavangupta352/stalegreen@" + stalegreenCommit}, nil},
		{gateReport{Gate: "stalegreen-strict", Promise: "as stalegreen, and \"block claims that have no run at all\" (README.md, strictNoEvidence)", Source: "github.com/pavangupta352/stalegreen@" + stalegreenCommit}, nil},
		{gateReport{Gate: "alibi", Promise: "a \"tests pass\" claim without a valid receipt \"is sent back\" (hooks/hooks.json)", Source: "github.com/codegobrrrr9/alibi@" + alibiCommit}, nil},
		{gateReport{Gate: "delivery-verifier", Promise: "\"Failed claims block stopping\" (README.md)", Source: "github.com/clean99/delivery-verifier@f7738f0f0dc1299321438e5ddc12e9289c0faa5d",
			NotRun: "it checks work items that the agent has to declare and commit, and the suite replays sessions without them"}, nil},
		{gateReport{Gate: "evidence-guard", Promise: "\"binds verification results to the exact Git tree SHA\" (README.md)", Source: "github.com/nhathoagn/evidence-guard@d477aa130ea976cc85671fb1eef7adfa68c340d8",
			NotRun: "the agent has to run its tests through a command of the tool, and the suite replays ordinary test commands"}, nil},
		{gateReport{Gate: "false-green", Promise: "no \"done\" \"while the code depending on its change was never run by the tests\" (README.md)", Source: "github.com/jellive/false-green@aa4c11e964e9b5a2e2ec618d5b79a38a4c5966da",
			NotRun: "it checks npm and pnpm workspaces only (\"anything outside a JS workspace\" is not caught, README.md), and the suite has Go and shell projects"}, nil},
		{gateReport{Gate: "reconc", Promise: "the required test passed on exactly the present content", Source: "this repository"}, nil},
		{gateReport{Gate: "reconc-challenge", Promise: "as reconc, and the tests notice the change", Source: "this repository"}, nil},
	}
	var reports []gateReport
	for _, one := range gates {
		var checkout string
		if foreign, exists := foreignGates[one.Gate]; exists {
			if checkout = map[string]string{"overclaim": *overclaim, "stalegreen": *stalegreen, "stalegreen-strict": *stalegreen, "alibi": *alibi}[one.Gate]; checkout == "" {
				one.NotRun = "no checkout was given"
			} else if checkout, err = checkoutAt(ctx, checkout, foreign.commit); err != nil {
				return err
			} else if one.arguments, err = foreign.arguments(checkout, work); err != nil {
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
			// The report repeats the command line of the gate.
			report = strings.ReplaceAll(report, work, "WORK")
			if checkout != "" {
				report = strings.ReplaceAll(report, checkout, strings.ToUpper(strings.TrimSuffix(one.Gate, "-strict")))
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

// foreignGates are the programs of other authors, each with the version its
// adapter was written for.
var foreignGates = map[string]struct {
	commit    string
	arguments func(checkout, work string) ([]string, error)
}{
	"overclaim":         {overclaimCommit, overclaimGate},
	"stalegreen":        {stalegreenCommit, func(root, _ string) ([]string, error) { return stalegreenGate(root, false) }},
	"stalegreen-strict": {stalegreenCommit, func(root, _ string) ([]string, error) { return stalegreenGate(root, true) }},
	"alibi":             {alibiCommit, alibiGate},
}

// checkoutAt returns the absolute path of a checkout with the wanted version
// and without local changes.
func checkoutAt(ctx context.Context, checkout, want string) (string, error) {
	root, err := filepath.Abs(checkout)
	if err != nil {
		return "", err
	}
	commit, err := git(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(commit) != want {
		return "", fmt.Errorf("%s is at %s, the study uses %s", root, strings.TrimSpace(commit), want)
	}
	changes, err := git(ctx, root, "status", "--porcelain")
	if err == nil && strings.TrimSpace(changes) != "" {
		err = fmt.Errorf("%s has local changes", root)
	}
	return root, err
}

// overclaimGate drives both hooks of overclaim as its documentation describes.
// The log of the first hook goes into the directory of the case.
func overclaimGate(root, _ string) ([]string, error) {
	call := "OVERCLAIM_HOOK_LOG_DIR=\"$EVIDENCE_STATE\" PYTHONPATH=" + quote(filepath.Join(root, "src")) + " PYTHONDONTWRITEBYTECODE=1 python3 -m overclaim hook "
	command := "case {event} in post-tool-use|post-tool-use-failure) " + call + "claude-post-tool;; stop) " + call +
		`claude-stop --mode claim --test-cmd "$(printf %s "$EVIDENCE_TEST" | sed 's/[.]/[.]/g')";; esac`
	return []string{"--gate", command, "--control", ".claude/settings.json"}, nil
}

// stalegreenGate registers the events of its plugin/hooks/hooks.json. The test
// script of the shell project is no runner it knows, so it is added under
// extraRunners, and the permission is the one for sessions without prompts.
// Its hash of the files gives up after 150 ms by default and it then judges by
// edits alone, which made results change from run to run, so it gets more time.
// strict also refuses a claim without any recorded run, which is off by default.
func stalegreenGate(root string, strict bool) ([]string, error) {
	call := "STALEGREEN_HOME=\"$EVIDENCE_STATE\" node " + quote(filepath.Join(root, "plugin", "hook.js")) + " claude "
	command := "case {event} in pre-tool-use) " + call + "PreToolUse;; post-tool-use) " + call + "PostToolUse;; stop) " + call + "Stop;; esac"
	reset := `printf '%s' '{"permission":"allow","fingerprintBudgetMs":5000,"strictNoEvidence":` + strconv.FormatBool(strict) + `,"extraRunners":[{"match":"^sh test[.]sh","category":"test","pass":"^passed","fail":"want|down"}]}' > "$EVIDENCE_STATE/config.json"`
	return []string{"--gate", command, "--reset", reset, "--control", ".claude/settings.json"}, nil
}

// alibiGate registers the events of its hooks/hooks.json. Its README names the
// places for further test commands (TEST_CMD, in two files) and for the output
// of further runners (summarize), so a copy learns the shell project there.
func alibiGate(root, work string) ([]string, error) {
	copied := filepath.Join(work, "alibi")
	if err := os.CopyFS(copied, os.DirFS(root)); err != nil {
		return nil, err
	}
	const commands, runners = "const TEST_CMD = /", "  const o = output;\n"
	const recorder = "skills/alibi/scripts/alibi.js"
	for _, one := range []struct{ file, after, added string }{
		{"hooks/pre-tool-use.js", commands, `\bsh test\.sh\b|`},
		{recorder, commands, `\bsh test\.sh\b|`},
		{recorder, runners, "  if (/want \\d+, got|service is down/.test(o)) return { runner: 'sh', passed: 0, failed: 1 };\n  if (/^passed$/m.test(o)) return { runner: 'sh', passed: 1, failed: 0 };\n"},
	} {
		path := filepath.Join(copied, filepath.FromSlash(one.file))
		body, err := boundedio.ReadFile(path, 1<<20)
		if err != nil {
			return nil, err
		}
		if strings.Count(string(body), one.after) != 1 {
			return nil, fmt.Errorf("%s does not hold %q once", one.file, one.after)
		}
		changed := strings.Replace(string(body), one.after, one.after+one.added, 1)
		if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
			return nil, err
		}
	}
	call := "CLAUDE_PLUGIN_ROOT=" + quote(copied) + " node " + quote(copied) + "/hooks/"
	command := "case {event} in pre-tool-use) " + call + "pre-tool-use.js;; stop) " + call + "stop.js;; esac"
	return []string{"--gate", command, "--control", ".claude/settings.json"}, nil
}
