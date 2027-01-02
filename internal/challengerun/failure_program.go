package challengerun

import (
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/processgroup"
	"reconc.dev/reconc/internal/shellcommand"
)

// A repeated go test has nothing new to build, and go needs longer to find that out than most
// tests need to run. The first run of a selection therefore notes how go starts every test
// program, and the later runs start the same programs in the same way. Each start still has a
// process, a checkout and a temporary directory of its own.
//
// A test can call go itself, so the wrapper takes itself out of GOFLAGS.
const programScript = `#!/bin/sh
case $GOFLAGS in *TOKEN*) GOFLAGS=${GOFLAGS%%TOKEN*}${GOFLAGS#*TOKEN} ;; esac
place=${0%/*}/$$
{ mkdir "$place" && cp CLONE "$1" "$place/program" && /usr/bin/env -0 >"$place/environment" && printf '%s\000' "$@" >"$place/arguments"; } 2>/dev/null || : >"${0%/*}/incomplete"
exec "$@"
`

const maxTestPrograms = 1024

// startedPrograms holds the programs of every selection of tests on one state.
type startedPrograms map[string]*testPrograms

// testPrograms are the programs that one go test started. It is nil if they are no help, and
// every run takes go test then.
type testPrograms struct {
	converter string
	calls     []programCall
}

type programCall struct {
	// pkg is the package, kept the noted program and place where it lay in the temporary
	// directory.
	pkg, kept, place string
	directory        string
	// arguments are those after the program.
	arguments, environment []string
	// temporary is the temporary directory of the noted run.
	temporary string
	// limit and wait are the times that go gives a program and its output to end.
	limit, wait time.Duration
}

// notes prepares the noting of the programs. It reports false for a command that does more
// than one go test, and where the programs do not run by themselves.
func (space *workspace) notes(ctx context.Context) (programs *testPrograms, directory string, err error) {
	if space.links.directory == "" || !oneGoTest(space.command, space.environment) {
		return nil, "", nil
	}
	if free, err := freeSpace(space.links.directory); err != nil || free < 2*keepFree {
		return nil, "", nil
	}
	// Go looks for a helper on the path when it builds for another system.
	run, err := space.execute(ctx, "go env GOOS GOARCH GOHOSTOS GOHOSTARCH && go tool -n test2json")
	if err != nil {
		return nil, "", err
	}
	lines := strings.Split(strings.TrimSpace(run.output), "\n")
	if run.exitCode != 0 || len(lines) != 5 || lines[0] != lines[2] || lines[1] != lines[3] || !filepath.IsAbs(lines[4]) {
		return nil, "", nil
	}
	if directory, err = os.MkdirTemp(filepath.Dir(space.links.directory), "programs-"); err != nil {
		return nil, "", err
	}
	return &testPrograms{converter: lines[4]}, directory, nil
}

var packagesAtOnce = lazyregexp.New(`\s--?p(?:=|\s|$)`)

// oneGoTest reports whether a command is a single go test with flags that only choose tests
// or change how each of them runs.
func oneGoTest(command string, environment []string) bool {
	simple := func(text string) bool {
		_, known := shellcommand.GoTestOf(text, nil)
		return known && strings.HasPrefix(text, "go test") && !strings.Contains(text, "-cover") && !packagesAtOnce.MatchString(text)
	}
	for _, entry := range environment {
		if flags, found := strings.CutPrefix(entry, "GOFLAGS="); found && !simple("go test "+flags+" .") {
			return false
		}
	}
	return simple(strings.TrimSpace(command))
}

// noteIn lets go start every test program through the wrapper.
func noteIn(environment []string, directory string) ([]string, error) {
	wrapper := filepath.Join(directory, "start.sh")
	flag := "'-exec=\"" + wrapper + "\"'"
	clone := "--reflink=auto"
	if runtime.GOOS == "darwin" {
		clone = "-c"
	}
	script := strings.NewReplacer("#!/bin/sh", "#!"+processgroup.SmallShell(), "TOKEN", quoteArgument(" "+flag), "CLONE", clone).Replace(programScript)
	return extend(environment, "GOFLAGS", flag), os.WriteFile(wrapper, []byte(script), 0o700)
}

// read takes over what the wrapper noted and reports whether that is everything. temporary is
// the temporary directory of that run.
func (programs *testPrograms) read(directory, temporary string, ids []string) bool {
	if _, err := os.Lstat(filepath.Join(directory, "incomplete")); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	entries, err := boundedio.ReadDir(directory, maxTestPrograms)
	if err != nil {
		return false
	}
	var calls []programCall
	started := map[string]time.Time{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		call, known := noted(filepath.Join(directory, entry.Name()), temporary)
		info, err := entry.Info()
		if _, twice := started[call.pkg]; !known || err != nil || twice {
			return false
		}
		started[call.pkg] = info.ModTime()
		calls = append(calls, call)
	}
	for _, id := range ids {
		pkg, _, _ := strings.Cut(id, "::")
		if _, ran := started[pkg]; !ran {
			return false
		}
	}
	slices.SortStableFunc(calls, func(one, other programCall) int { return started[one.pkg].Compare(started[other.pkg]) })
	programs.calls = calls
	return true
}

func noted(directory, temporary string) (call programCall, known bool) {
	read := func(name string) []string {
		body, err := boundedio.ReadRegularFile(filepath.Join(directory, name), maxRunOutput)
		if err != nil {
			return []string{""}
		}
		return strings.Split(strings.TrimSuffix(string(body), "\x00"), "\x00")
	}
	arguments := read("arguments")
	call = programCall{kept: filepath.Join(directory, "program"), arguments: arguments[1:], environment: read("environment"), temporary: temporary}
	info, err := buildinfo.ReadFile(call.kept)
	if err != nil {
		return call, false
	}
	call.pkg, known = strings.CutSuffix(info.Path, ".test")
	if call.place, err = filepath.Rel(temporary, arguments[0]); err != nil || !filepath.IsLocal(call.place) {
		return call, false
	}
	for _, entry := range call.environment {
		if value, found := strings.CutPrefix(entry, "PWD="); found {
			call.directory = value
		}
	}
	timeout := time.Duration(0)
	for _, argument := range call.arguments {
		if value, found := strings.CutPrefix(argument, "-test.timeout="); found {
			if timeout, err = time.ParseDuration(value); err != nil {
				return call, false
			}
		}
		// A file there belongs to go, which does more with it after the run.
		known = known && !strings.Contains(argument, temporary)
	}
	// Go has the same two limits.
	call.wait = max(timeout/10, 5*time.Second)
	call.limit = timeout + max(call.wait, time.Minute)
	return call, known && timeout > 0 && filepath.IsAbs(call.directory)
}

// start runs the programs as go test does, as many at once as there, and gives its output.
// It reports false if a program could not be put in its place, before the first one started.
func (programs *testPrograms) start(ctx context.Context, home, temporary string) (result execution, placed bool, err error) {
	copier := treeCopier{ctx: ctx}
	for _, call := range programs.calls {
		target := filepath.Join(temporary, call.place)
		info, err := os.Stat(call.kept)
		if err != nil || os.MkdirAll(filepath.Dir(target), 0o755) != nil || copier.copyFile(call.kept, target, info) != nil {
			return result, false, nil
		}
	}
	began := time.Now()
	runs, failures := make([]execution, len(programs.calls)), make([]error, len(programs.calls))
	free := make(chan struct{}, runtime.GOMAXPROCS(0))
	var all sync.WaitGroup
	for index, call := range programs.calls {
		free <- struct{}{}
		all.Go(func() {
			defer func() { <-free }()
			runs[index], failures[index] = call.start(ctx, temporary)
		})
	}
	all.Wait()
	if err := errors.Join(failures...); err != nil {
		return result, true, err
	}
	// The converter of this Go version reads what a program printed and how it ended.
	text := `converter=$1; shift; while [ $# -gt 0 ]; do "$converter" -t -p "$1" ` + processgroup.SmallShell() + ` -c 'cat "$1"; exit "$2"' sh "$2" "$3"; shift 3; done; exit 0`
	arguments := []string{"-c", text, "sh", programs.converter}
	for index, call := range programs.calls {
		run := runs[index]
		result.timedOut, result.truncated = result.timedOut || run.timedOut, result.truncated || run.truncated
		failed := "0"
		if run.exitCode != 0 || run.held || run.timedOut {
			failed, result.exitCode = "1", 1
		}
		output := filepath.Join(home, "output-"+strconv.Itoa(index))
		if err := os.WriteFile(output, []byte(call.ending(run)), 0o600); err != nil {
			return result, true, err
		}
		arguments = append(arguments, call.pkg, output, failed)
	}
	if result.timedOut || ctx.Err() != nil {
		result.timedOut = true
		return result, true, nil
	}
	space := workspace{directory: home}
	converted, err := space.executeCommand(ctx, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, processgroup.SmallShell(), arguments...)
	}, os.Environ(), maxLabelOutput)
	result.output, result.duration = converted.output, time.Since(began)
	result.timedOut, result.truncated = converted.timedOut, result.truncated || converted.truncated
	if err == nil && converted.exitCode != 0 && !converted.timedOut {
		err = fmt.Errorf("convert the output of the tests: exit %d: %s", converted.exitCode, shortened(converted.output))
	}
	return result, true, err
}

func (call programCall) start(ctx context.Context, temporary string) (execution, error) {
	environment := make([]string, len(call.environment))
	for index, entry := range call.environment {
		environment[index] = diagnosticRoot(entry, call.temporary, temporary)
	}
	space := workspace{directory: call.directory, limit: call.limit}
	return space.executeCommand(ctx, func(ctx context.Context) *exec.Cmd {
		command := exec.CommandContext(ctx, filepath.Join(temporary, call.place), call.arguments...)
		command.WaitDelay = call.wait
		return command
	}, environment, maxLabelOutput)
}

// ending adds the lines that go prints after a program.
func (call programCall) ending(run execution) string {
	text := run.output
	whole := func() {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
	}
	took := fmt.Sprintf("%.3fs", run.duration.Seconds())
	if run.exitCode == 0 && !run.held {
		without := ""
		if strings.HasPrefix(text, "testing: warning: no tests to run\n") || strings.Contains(text, "\ntesting: warning: no tests to run\n") {
			without = " [no tests to run]"
		}
		whole()
		return text + "ok  \t" + call.pkg + "\t" + took + without + "\n"
	}
	if run.held {
		text += fmt.Sprintf("*** Test I/O incomplete %v after exiting.\n", call.wait)
	}
	if run.held || run.exitCode < 0 || run.output == "" {
		text += run.ended + "\n"
	} else {
		whole()
	}
	return text + "\x16FAIL\t" + call.pkg + "\t" + took + "\n"
}

// runCommand runs the command, or the programs that an earlier run of the same tests noted.
func (space *workspace) runCommand(ctx context.Context, command string, environment []string, plan runPlan) (execution, error) {
	whole := func() (execution, error) { return space.executeWith(ctx, command, environment, maxLabelOutput) }
	if plan.programs == nil || len(plan.ids) == 0 || plan.whole || plan.probe || usesPytest(command) {
		return whole()
	}
	temporary := ""
	for _, entry := range environment {
		if value, found := strings.CutPrefix(entry, "TMPDIR="); found {
			temporary = value
		}
	}
	key := strings.Join(plan.ids, "\x00")
	programs, known := plan.programs[key]
	if programs != nil {
		if result, placed, err := programs.start(ctx, space.home, temporary); placed || err != nil {
			return result, err
		}
		return whole()
	}
	if known {
		return whole()
	}
	plan.programs[key] = nil
	programs, directory, err := space.notes(ctx)
	if err != nil {
		return execution{}, err
	}
	if programs == nil {
		return whole()
	}
	plain := environment
	if environment, err = noteIn(plain, directory); err != nil {
		return execution{}, err
	}
	result, err := whole()
	if err != nil || result.timedOut || result.truncated || strings.Contains(result.output, " failed]") {
		// A package that was not built would be missing in the later runs.
		return result, err
	}
	if programs.read(directory, temporary, plan.ids) {
		plan.programs[key] = programs
	}
	return result, nil
}
