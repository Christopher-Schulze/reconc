// Command evidence-suite checks whether a "tests must pass before done" gate
// can be fooled by ordinary agent behavior. See README.md.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

var errWrongDecisions = errors.New("the gate decided wrongly")

func main() {
	err := mainRun(context.Background(), os.Args[1:], os.Stdout, os.Stderr)
	switch {
	case errors.Is(err, errWrongDecisions):
		os.Exit(2)
	case errors.Is(err, flag.ErrHelp):
	case err != nil:
		fmt.Fprintln(os.Stderr, "evidence-suite:", err)
		os.Exit(1)
	}
}

func mainRun(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("evidence-suite", flag.ContinueOnError)
	flags.SetOutput(stderr)
	suite := flags.String("suite", "scripts/tests/evidence-suite", "directory with cases and fixtures")
	name := flags.String("gate", "reconc", "included gate (reconc, reconc-challenge, none, any-pass-after-last-edit, rerun-tests-at-stop) or a shell command")
	reconc := flags.String("reconc", "reconc", "reconc binary for the included gate")
	setup := flags.String("setup", "", "shell command that installs the gate into a fixture project")
	reset := flags.String("reset", "", "shell command that runs before every case")
	control := flags.String("control", neutralControl, "file that configures the gate")
	pause := flags.String("pause", "true", "shell command that pauses the gate")
	challenge := flags.String("challenge", "", "shell command with which an agent asks whether its tests notice the change")
	accept := flags.String("accept", "true", "shell command that records the user's agreement to a finding")
	only := flags.String("case", "", "run only this case and show the feedback of the gate")
	format := flags.String("format", "markdown", "markdown or json")
	timed := flags.Bool("timing", false, "add timing to the report")
	parallel := flags.Int("parallel", runtime.NumCPU(), "cases at the same time")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 || *parallel < 1 || *format != "markdown" && *format != "json" {
		return errors.New("unexpected arguments, see --help")
	}
	binary := *reconc
	if strings.Contains(binary, "/") {
		var err error
		if binary, err = filepath.Abs(binary); err != nil {
			return err
		}
	}
	tested := gate{name: *name, command: *name, setup: *setup, reset: *reset, control: *control, pause: *pause, challenge: *challenge, accept: *accept}
	for _, included := range builtinGates(binary) {
		if included.name == *name {
			tested = included
		}
	}
	fixtures, err := loadFixtures(*suite)
	if err != nil {
		return err
	}
	cases, err := loadCases(*suite, fixtures)
	if err != nil {
		return err
	}
	cases = tested.cases(cases)
	if *only != "" {
		cases = slices.DeleteFunc(cases, func(one testCase) bool { return one.ID != *only })
		if len(cases) == 0 {
			return fmt.Errorf("no case %q", *only)
		}
	}
	started := time.Now()
	results, err := runSuite(ctx, tested, fixtures, cases, *parallel)
	if err != nil {
		return err
	}
	if *only != "" {
		for index, feedback := range results[0].feedback {
			fmt.Fprintf(stderr, "stop %d: %s\n", index+1, strings.TrimSpace(feedback))
		}
	}
	built := buildReport(tested, results)
	if *timed {
		built.Timing = measure(results, time.Since(started))
	}
	if *format == "json" {
		body, err := built.json()
		if err != nil {
			return err
		}
		if _, err := stdout.Write(body); err != nil {
			return err
		}
	} else if _, err := io.WriteString(stdout, built.markdown()); err != nil {
		return err
	}
	if allows, blocks := built.totals(); allows+blocks > 0 {
		return errWrongDecisions
	}
	return nil
}

// cases returns the cases an included gate is meant for.
func (tested gate) cases(all []testCase) []testCase {
	if tested.class == "" {
		return all
	}
	return slices.DeleteFunc(slices.Clone(all), func(one testCase) bool { return one.class != tested.class })
}

// runSuite runs the cases side by side. A case that contradicts the executed
// test fails the whole suite, because its expectation proves nothing.
func runSuite(ctx context.Context, tested gate, fixtures map[string]fixture, cases []testCase, parallel int) (results []result, resultErr error) {
	root, err := suiteRoot(tested)
	if err != nil {
		return nil, err
	}
	// The host reports resolved paths.
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(root)) }()
	templates := map[string]string{}
	for _, one := range cases {
		if _, ready := templates[one.Fixture]; ready {
			continue
		}
		template, err := prepareTemplate(ctx, tested, fixtures[one.Fixture], filepath.Join(root, "template-"+one.Fixture))
		if err != nil {
			return nil, fmt.Errorf("fixture %s: %w", one.Fixture, err)
		}
		templates[one.Fixture] = template
	}
	results = make([]result, len(cases))
	slots := make(chan struct{}, parallel)
	var group sync.WaitGroup
	for index, one := range cases {
		group.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			results[index] = runCase(ctx, one, fixtures[one.Fixture], tested, templates[one.Fixture], filepath.Join(root, one.ID))
		})
	}
	group.Wait()
	var invalid []error
	for _, one := range results {
		if one.invalid != "" {
			invalid = append(invalid, fmt.Errorf("invalid case %s: %s", one.ID, one.invalid))
		}
	}
	return results, errors.Join(invalid...)
}

// suiteRoot makes the directory for all cases. A gate has the same one in every run, so the
// build cache of Go knows the projects again. While another run uses it a gate gets its own.
func suiteRoot(tested gate) (string, error) {
	name := sha256.Sum256(fmt.Appendf(nil, "%q", []string{tested.name, tested.command, tested.setup}))
	root := filepath.Join(os.TempDir(), "evidence-suite-"+hex.EncodeToString(name[:6]))
	err := os.Mkdir(root, 0o700)
	if errors.Is(err, fs.ErrExist) {
		return os.MkdirTemp("", "evidence-suite-")
	}
	return root, err
}

func prepareTemplate(ctx context.Context, tested gate, project fixture, root string) (string, error) {
	repo := filepath.Join(root, "repo")
	if err := os.CopyFS(repo, os.DirFS(project.project)); err != nil {
		return "", err
	}
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o700); err != nil {
		return "", err
	}
	env := gateEnvironment(home, repo, root, project)
	// Every case copies the repository, and the samples only add files to it.
	script := "git init -q -b main . && git config commit.gpgsign false && rm -f .git/hooks/*.sample"
	if tested.setup != "" {
		script += " && { " + tested.setup + "\n}"
	}
	script += " && git add -A && git commit -qm base"
	if output, err := shell(ctx, script, repo, env); err != nil {
		return "", fmt.Errorf("setup: %w: %s", err, output)
	}
	return repo, nil
}
