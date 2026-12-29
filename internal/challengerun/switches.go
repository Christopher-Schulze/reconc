package challengerun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/lazyregexp"
)

// Many added Go lines cannot be taken back alone, because the rest of the
// change needs their names. One build with switches answers for all of them: a
// switched-off statement is not executed at all, its variables keep their zero
// value, and a function that is switched off returns zero values.
//
// Number and log stand in a file beside the test binary, because a test can
// start its own binary with an empty environment. Programs that a test builds
// inherit them. Where neither arrives, a fixed file still tells what ran.
const (
	switchVariable = "RECONC_SWITCH"
	switchLog      = "RECONC_SWITCH_LOG"
	switchFile     = ".reconc-switch"
	// maxSwitchRounds bounds the builds that look for statements that cannot
	// stand behind a switch.
	maxSwitchRounds = 6
	maxSwitches     = 800
)

// goSwitch is one place that can be switched off.
type goSwitch struct {
	part challenge.Part
	// key names the place across rounds.
	key string
}

// switchWitness is where programs note their entries that get neither the
// environment nor the file beside a test binary.
func (space *workspace) switchWitness() string { return filepath.Join(space.home, "switch-witness") }

type switchedFiles struct {
	switches []goSwitch
	texts    map[string][]byte
}

// Switches appends the parts of added Go code that only a switch can take back.
// A part that no test enters needs no run of its own. Statements are shown on
// demand and decide nothing: a test need not cover every branch of new code.
func (space *workspace) Switches(ctx context.Context, detail *challenge.Detail, statements bool) error {
	lines := map[string]map[int]int{}
	for index, part := range detail.Parts {
		if !part.NeedsSwitches() || path.Ext(part.Path) != ".go" || part.End < part.Start {
			continue
		}
		if lines[part.Path] == nil {
			lines[part.Path] = map[int]int{}
		}
		for _, one := range part.Ranges() {
			for line := one.Start; line <= one.End; line++ {
				lines[part.Path][line] = index
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if err := space.place(challenge.Arrangement{}); err != nil {
		return err
	}
	packages, err := space.typedPackages(ctx, lines)
	if err != nil || len(packages) == 0 {
		return err
	}
	known, err := space.earlierFunctions()
	if err != nil {
		return err
	}
	banned := map[string]bool{}
	var switched switchedFiles
	for round := 0; ; round++ {
		if switched, err = switchFiles(packages, lines, known, banned, statements, space.switchWitness()); err != nil || len(switched.switches) == 0 {
			// A file that does not parse was named by the build check already.
			return nil
		}
		space.code.reshape(switched.texts)
		found, built, err := space.dropSwitches(ctx, switched, banned)
		if err != nil || ctx.Err() != nil {
			return err
		}
		if built {
			break
		}
		if !found || round == maxSwitchRounds {
			return nil
		}
	}
	runs, captured, err := space.captureTests(ctx)
	if err != nil || !captured {
		return err
	}
	entered := map[int]bool{}
	for _, run := range runs {
		for id := range run.entered {
			entered[id] = true
		}
	}
	elsewhere, err := enteredSwitches(space.switchWitness())
	if err != nil {
		return err
	}
	if err := space.appendSwitches(detail, switched, lines, entered); err != nil {
		return err
	}
	err = space.trySwitches(ctx, detail, runs, statements)
	for index := range detail.Parts {
		if part := &detail.Parts[index]; part.Switch > 0 && part.State == challenge.PartUnnoticed && elsewhere[part.Switch] {
			// A program without our settings ran it as well. No switch reaches that
			// one, so nobody knows whether its test would fail.
			part.State = challenge.NotCheckable
		}
	}
	return err
}

// earlierFunctions holds texts by the name of the function: here those of the earlier
// version of the same file, gone those that other files of the package lost.
type earlierFunctions struct{ here, gone map[string][]string }

// has reports whether a function is no added one: its file had one of that name, or
// it only moved from another file. Only init can stand in a file twice, so there the
// text tells an old one.
func (known earlierFunctions) has(one *goFunction) bool {
	return one.key != "init" && len(known.here[one.key]) > 0 || slices.Contains(known.here[one.key], one.text()) || slices.Contains(known.gone[one.key], one.text())
}

// earlierFunctions reads the changed Go files. One that does not parse has none.
func (space *workspace) earlierFunctions() (map[string]earlierFunctions, error) {
	pairs, err := space.code.pairs("go")
	if err != nil {
		return nil, err
	}
	found, gone := map[string]earlierFunctions{}, map[string]map[string][]string{}
	for _, pair := range pairs {
		texts := func(present bool, body []byte) map[string][]string {
			known := map[string][]string{}
			if file, err := parseGo(pair.path, body); present && err == nil {
				for _, one := range file.functions {
					known[one.key] = append(known[one.key], one.text())
				}
			}
			return known
		}
		directory := path.Dir(pair.path)
		if gone[directory] == nil {
			gone[directory] = map[string][]string{}
		}
		before, after := texts(pair.hasOld, pair.old), texts(pair.hasNew, pair.new)
		for key, all := range before {
			for _, text := range all {
				if !slices.Contains(after[key], text) {
					gone[directory][key] = append(gone[directory][key], text)
				}
			}
		}
		found[pair.path] = earlierFunctions{here: before, gone: gone[directory]}
	}
	return found, nil
}

// Apart takes the added functions that no switch asked about out of their parts, for
// example all of them if the command runs its tests in a way that no switch reaches.
// Such a function gets an empty body, so what calls it still builds. A noticed part
// that is nothing but its function was taken back already.
func (space *workspace) Apart(detail *challenge.Detail) ([]challenge.Part, error) {
	known, err := space.earlierFunctions()
	if err != nil {
		return nil, err
	}
	var pieces []challenge.Part
	for index := range detail.Parts {
		part := &detail.Parts[index]
		if part.State != challenge.NotCheckable && (part.State != challenge.Noticed || !part.Several) || path.Ext(part.Path) != ".go" || part.End < part.Start {
			continue
		}
		body, _, err := space.code.read("new", part.Path)
		if err != nil {
			return nil, err
		}
		file, err := parseGo(part.Path, body)
		if err != nil {
			continue
		}
		silent := noiseOf(part.Path, body)
		code := func(from, to int) int { return to - from + 1 - silent.count(from-1, to-from+1) }
		whole := code(part.Start, part.End)
		for _, one := range file.functions {
			at := file.lines(one.node.Pos(), one.node.End())
			asked := slices.ContainsFunc(detail.Parts, func(other challenge.Part) bool {
				return other.Kind == challenge.PartFunction && other.Path == part.Path && other.Start == at.from
			})
			if asked || !one.does() || known[part.Path].has(one) || at.from < part.Start || at.to > part.End || len(detail.Parts)+len(pieces) >= challenge.MaxParts {
				continue
			}
			lines := code(at.from, at.to)
			if lines == whole && part.State == challenge.Noticed {
				continue
			}
			// With detail its statements have some of these lines already.
			for line := at.from; line <= at.to; line++ {
				if code(line, line) == 1 && slices.ContainsFunc(detail.Parts, func(other challenge.Part) bool {
					return other.Kind == challenge.PartStatement && other.Path == part.Path && other.Start <= line && line <= other.End
				}) {
					lines--
				}
			}
			part.Lines -= lines
			pieces = append(pieces, challenge.Part{Path: part.Path, Kind: challenge.PartFunction, Start: at.from, End: at.to, Lines: lines, State: challenge.NotTried, Function: one.key, Beyond: part.Beyond})
		}
	}
	return pieces, nil
}

// testRun is one test binary of the command with its directory and arguments.
type testRun struct {
	directory string
	arguments []string
	entered   map[int]bool
	limit     time.Duration
	// longest is the longest run with every switch on.
	longest time.Duration
}

// captureScript keeps every test binary that go test starts, and lets it run.
// $1 is the binary. The name of the copy tells the entries of one from
// those of another.
const captureScript = `#!/bin/sh
copy=$(mktemp "$RECONC_SWITCH_HOME/run.XXXXXX") || exit 1
cp "$1" "$copy" && chmod 700 "$copy" || exit 1
shift
{ printf '%s\000' "$PWD"; for one in "$@"; do printf '%s\000' "$one"; done; } > "$copy.arguments"
printf '0\n%s.entered\n' "$copy" > "$copy.reconc-switch"
RECONC_SWITCH_LOG="$copy.entered" exec "$copy" "$@"
`

// captureTests runs the command once with every switch on. The binaries then
// answer for one switch after the other without a further build. captured is
// true if any was seen; the runs are those that enter the added code.
func (space *workspace) captureTests(ctx context.Context) (runs []testRun, captured bool, err error) {
	home, err := os.MkdirTemp(space.home, "switches-")
	if err != nil {
		return nil, false, err
	}
	script := filepath.Join(home, "capture.sh")
	if err := os.WriteFile(script, []byte(captureScript), 0o700); err != nil {
		return nil, false, err
	}
	if err := space.place(challenge.Arrangement{Code: challenge.Behavior}); err != nil {
		return nil, false, err
	}
	environment := setVariable(slices.Clone(space.environment), "RECONC_SWITCH_HOME", home)
	environment = extend(environment, "GOFLAGS", "-count=1 '-exec=\""+script+"\"'")
	result, err := space.executeWith(ctx, space.command, space.links.use(environment, space.command), maxRunOutput)
	if err != nil || result.exitCode != 0 || result.timedOut {
		// With every switch on the code has to behave as before.
		return nil, false, err
	}
	found, err := filepath.Glob(filepath.Join(home, "run.*.arguments"))
	if err != nil {
		return nil, false, err
	}
	for _, name := range found {
		body, err := boundedio.ReadRegularFile(name, maxRunOutput)
		if err != nil {
			return nil, false, err
		}
		binary := strings.TrimSuffix(name, ".arguments")
		fields := strings.Split(strings.TrimSuffix(string(body), "\x00"), "\x00")
		run := testRun{directory: fields[0], arguments: append([]string{binary}, fields[1:]...)}
		if run.entered, err = enteredSwitches(binary + ".entered"); err != nil {
			return nil, false, err
		}
		if len(run.entered) == 0 {
			// Nothing of the added code runs here.
			continue
		}
		// The time of the go command is not the time of the tests.
		run.arguments = slices.DeleteFunc(run.arguments, func(argument string) bool {
			return strings.HasPrefix(argument, "-test.testlogfile=") || strings.HasPrefix(argument, "-test.coverprofile=") || strings.HasPrefix(argument, "-test.gocoverdir=")
		})
		run.arguments = append(run.arguments, "-test.failfast")
		runs = append(runs, run)
	}
	return runs, len(found) > 0, nil
}

// outcome runs one binary with one switch off.
func (space *workspace) outcome(ctx context.Context, run testRun, id int) (challenge.Outcome, time.Duration, error) {
	temporary, err := os.MkdirTemp("", "rc-")
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = os.RemoveAll(temporary) }()
	// Every run gets the binary under a name of its own.
	binary := filepath.Join(temporary, "t"+filepath.Ext(run.arguments[0]))
	if err := os.Link(run.arguments[0], binary); err != nil {
		if err := copyOne(run.arguments[0], binary); err != nil {
			return "", 0, err
		}
	}
	if err := os.WriteFile(binary+switchFile, []byte(strconv.Itoa(id)+"\n\n"), 0o600); err != nil {
		return "", 0, err
	}
	limit := run.limit
	if limit == 0 {
		limit = minimumRunLimit
	}
	one := workspace{directory: run.directory, limit: limit}
	environment := setVariable(slices.Clone(space.environment), switchVariable, strconv.Itoa(id))
	environment = setVariable(setVariable(environment, "TMPDIR", temporary), "PWD", run.directory)
	result, err := one.executeCommand(ctx, func(ctx context.Context) *exec.Cmd {
		// Hundreds of these runs are shorter than the start of a shell.
		return exec.CommandContext(ctx, binary, run.arguments[1:]...)
	}, environment, maxRunOutput)
	switch {
	case err != nil:
		return "", 0, err
	case result.timedOut:
		return challenge.Timeout, result.duration, nil
	case result.exitCode != 0:
		return challenge.Red, result.duration, nil
	}
	return challenge.Green, result.duration, nil
}

var onePackageAtATime = lazyregexp.New(`(?:^|[\s='"])--?p[= ]1(?:$|[^\d.])`)

// runsOnePackageAtATime reads the flag where go reads it: in the command, in the
// scripts behind it and in the settings of the caller.
func (space *workspace) runsOnePackageAtATime() bool {
	return onePackageAtATime.MatchString(recipe(space.directory, space.command, 3)) || slices.ContainsFunc(space.environment, func(entry string) bool {
		flags, found := strings.CutPrefix(entry, "GOFLAGS=")
		return found && onePackageAtATime.MatchString(flags)
	})
}

// maxSwitchWorkers bounds the binaries that run at the same time. More of them
// need as much processor time and one control run each.
const maxSwitchWorkers = 2

// trySwitches settles the entered parts. Several binaries run side by side only
// if they pass that way with every switch on.
func (space *workspace) trySwitches(ctx context.Context, detail *challenge.Detail, runs []testRun, statements bool) error {
	if len(runs) == 0 {
		return nil
	}
	workers := min(maxSwitchWorkers, max(1, runtime.NumCPU()/2))
	if space.runsOnePackageAtATime() {
		workers = 1
	}
	probe := func(times int) (bool, error) {
		var jobs []func() error
		var broken atomic.Bool
		longest := make([]atomic.Int64, len(runs))
		for range times {
			for index := range runs {
				jobs = append(jobs, func() error {
					outcome, duration, err := space.outcome(ctx, runs[index], 0)
					if outcome != challenge.Green {
						broken.Store(true)
					}
					for known := longest[index].Load(); int64(duration) > known && !longest[index].CompareAndSwap(known, int64(duration)); known = longest[index].Load() {
					}
					return err
				})
			}
		}
		err := inParallel(workers, jobs)
		for index := range runs {
			runs[index].longest = time.Duration(longest[index].Load())
			runs[index].limit = max(minimumSwitchLimit, 5*runs[index].longest)
		}
		return !broken.Load(), err
	}
	// Different binaries can disturb each other as well as copies of one.
	passed, err := probe(workers)
	if err == nil && !passed && workers > 1 && ctx.Err() == nil {
		workers = 1
		passed, err = probe(1)
	}
	if err != nil || !passed || ctx.Err() != nil {
		// Without the go command these tests do not pass, so they say nothing.
		return err
	}
	// settle asks for some parts. A failing run can leave something behind that
	// makes every later one fail, so all switches are on once more after it.
	settle := func(parts []*challenge.Part) (bool, error) {
		var failed atomic.Bool
		var jobs []func() error
		for _, part := range parts {
			jobs = append(jobs, func() error {
				state, err := space.switchState(ctx, runs, part.Switch, part.Kind == challenge.PartStatement)
				if state != "" {
					part.State = state
				}
				if state != challenge.PartUnnoticed {
					failed.Store(true)
				}
				return err
			})
		}
		if err := inParallel(workers, jobs); err != nil || !failed.Load() || ctx.Err() != nil {
			return true, err
		}
		passed, err := probe(1)
		if err != nil || passed || ctx.Err() != nil {
			return true, err
		}
		for _, part := range parts {
			if part.State == challenge.Noticed {
				part.State = challenge.PartUnstable
			}
		}
		return false, nil
	}
	var deciding, shown []*challenge.Part
	for index := range detail.Parts {
		part := &detail.Parts[index]
		if part.Switch == 0 || part.State != challenge.NotTried {
			continue
		}
		if part.Kind == challenge.PartFunction && !part.Beyond && len(deciding) < challenge.MaxDecidingFunctions {
			deciding = append(deciding, part)
			continue
		}
		part.Beyond = part.Beyond || part.Kind == challenge.PartFunction
		if !part.Beyond || statements {
			shown = append(shown, part)
		}
	}
	clean, err := settle(deciding)
	if detail.Spoiled = !clean; err != nil || !clean {
		return err
	}
	detail.Settled = ctx.Err() == nil
	_, err = settle(shown)
	return err
}

// inParallel starts the jobs in order and returns the first error.
func inParallel(workers int, jobs []func() error) error {
	var next atomic.Int64
	problems := make([]error, len(jobs))
	var group sync.WaitGroup
	for range min(workers, len(jobs)) {
		group.Go(func() {
			for index := next.Add(1) - 1; int(index) < len(jobs); index = next.Add(1) - 1 {
				problems[index] = jobs[index]()
			}
		})
	}
	group.Wait()
	return errors.Join(problems...)
}

// Both limits are short, because the binary is already built. A statement
// decides nothing, and many of them can end in an endless loop.
const (
	minimumSwitchLimit    = 5 * time.Second
	minimumStatementLimit = 2 * time.Second
)

func (space *workspace) switchState(ctx context.Context, runs []testRun, id int, statement bool) (challenge.PartState, error) {
	settled := true
	for _, run := range runs {
		if !run.entered[id] {
			continue
		}
		if statement {
			run.limit = max(minimumStatementLimit, 5*run.longest)
		}
		outcome, _, err := space.outcome(ctx, run, id)
		if err != nil || ctx.Err() != nil {
			return "", err
		}
		if outcome == challenge.Red {
			if outcome, _, err = space.outcome(ctx, run, id); err != nil || ctx.Err() != nil {
				return "", err
			}
			if outcome == challenge.Red {
				return challenge.Noticed, nil
			}
			return challenge.PartUnstable, nil
		}
		settled = settled && outcome == challenge.Green
	}
	if !settled {
		// A hanging test is no failure that somebody would see.
		return "", nil
	}
	return challenge.PartUnnoticed, nil
}

func enteredSwitches(log string) (map[int]bool, error) {
	entered := map[int]bool{}
	body, err := boundedio.ReadRegularFile(log, maxLabelOutput)
	if errors.Is(err, os.ErrNotExist) {
		return entered, nil
	}
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(body)) {
		if id, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
			entered[id] = true
		}
	}
	return entered, nil
}

// appendSwitches gives every line to the smallest part around it, so no line
// counts twice.
func (space *workspace) appendSwitches(detail *challenge.Detail, switched switchedFiles, lines map[string]map[int]int, entered map[int]bool) error {
	for name, numbers := range lines {
		body, _, err := space.code.read("new", name)
		if err != nil {
			return err
		}
		silent := noiseOf(name, body)
		for line, original := range numbers {
			if silent.count(line-1, 1) != 0 {
				continue
			}
			owner := -1
			for index, one := range switched.switches {
				if one.part.Path != name || line < one.part.Start || line > one.part.End {
					continue
				}
				if owner < 0 || one.part.End-one.part.Start <= switched.switches[owner].part.End-switched.switches[owner].part.Start {
					owner = index
				}
			}
			if owner >= 0 && detail.Parts[original].Lines > 0 {
				detail.Parts[original].Lines--
				switched.switches[owner].part.Lines++
			}
		}
	}
	appended := []challenge.Part{}
	for index, one := range switched.switches {
		if one.part.Lines == 0 && one.part.Kind != challenge.PartFunction || len(detail.Parts)+len(appended) >= challenge.MaxParts {
			continue
		}
		// What stood behind the limit stays there.
		one.part.Beyond = one.part.Beyond || detail.Parts[lines[one.part.Path][one.part.Start]].Beyond
		one.part.Switch = index + 1
		one.part.State = challenge.NotTried
		if !entered[index+1] {
			one.part.State = challenge.PartUnnoticed
		}
		appended = append(appended, one.part)
	}
	detail.Parts = slices.DeleteFunc(detail.Parts, func(part challenge.Part) bool { return part.State == challenge.NotCheckable && part.Lines == 0 })
	detail.Parts = append(detail.Parts, appended...)
	return nil
}

// typedPackage is a package of the change with its types.
type typedPackage struct {
	directory string
	files     []*goFile
	info      *types.Info
	types     *types.Package
}

var goTags = lazyregexp.New(`(?:^|\s)--?tags[= ]('[^']*'|"[^"]*"|\S+)`)

// typedPackages reads the packages with the export data of the go command. A
// package it cannot read keeps its parts as they are.
func (space *workspace) typedPackages(ctx context.Context, lines map[string]map[int]int) ([]typedPackage, error) {
	directories := map[string]bool{}
	for name := range lines {
		directories[path.Dir(name)] = true
	}
	flags := ""
	for _, check := range space.checks {
		if match := goTags.FindStringSubmatch(check.command); match != nil {
			flags = " -tags " + match[1]
		}
	}
	var found []typedPackage
	for directory := range directories {
		result, err := space.execute(ctx, "cd "+quoteArgument("./"+directory)+" && go list -e -export -deps -json=Dir,ImportPath,Name,Export,GoFiles,ImportMap"+flags+" . 2>"+os.DevNull)
		if err != nil {
			return nil, err
		}
		if result.exitCode != 0 || result.truncated {
			continue
		}
		one, err := space.readTypes(directory, result.output, lines)
		if err != nil {
			continue
		}
		found = append(found, one)
	}
	slices.SortFunc(found, func(a, b typedPackage) int { return strings.Compare(a.directory, b.directory) })
	return found, nil
}

func (space *workspace) readTypes(directory, listed string, lines map[string]map[int]int) (typedPackage, error) {
	type listedPackage struct {
		Dir, ImportPath, Name, Export string
		GoFiles                       []string
		ImportMap                     map[string]string
	}
	exports := map[string]string{}
	var last listedPackage
	for decoder := json.NewDecoder(strings.NewReader(listed)); ; {
		var one listedPackage
		if err := decoder.Decode(&one); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return typedPackage{}, err
		}
		exports[one.ImportPath] = one.Export
		// The wanted package follows its dependencies.
		last = one
	}
	result := typedPackage{directory: directory, info: &types.Info{Defs: map[*ast.Ident]types.Object{}}}
	set := token.NewFileSet()
	var trees []*ast.File
	for _, name := range last.GoFiles {
		full := path.Join(directory, name)
		source, err := boundedio.ReadRegularFile(filepath.Join(space.directory, filepath.FromSlash(full)), maxGitOutput)
		if err != nil {
			return result, err
		}
		file, err := parseGoIn(set, full, source)
		if err != nil {
			return result, err
		}
		trees = append(trees, file.tree)
		if lines[full] != nil {
			result.files = append(result.files, file)
		}
	}
	load := importer.ForCompiler(set, "gc", func(name string) (io.ReadCloser, error) {
		if mapped := last.ImportMap[name]; mapped != "" {
			name = mapped
		}
		if exports[name] == "" {
			return nil, fmt.Errorf("no export data for %s", name)
		}
		return os.Open(exports[name])
	})
	config := types.Config{Importer: load, FakeImportC: true, Error: func(error) {}}
	result.types, _ = config.Check(last.ImportPath, set, trees, result.info)
	if result.types == nil || len(result.files) == 0 {
		return result, errors.New("no types")
	}
	return result, nil
}

// switchFiles writes the switches into the new text of every file.
func switchFiles(packages []typedPackage, lines map[string]map[int]int, known map[string]earlierFunctions, banned map[string]bool, statements bool, witness string) (switchedFiles, error) {
	result := switchedFiles{texts: map[string][]byte{}}
	for _, one := range packages {
		for _, file := range one.files {
			writer := switchWriter{file: file, pkg: one, added: lines[file.path], known: known[file.path], banned: banned, statements: statements, result: &result}
			if err := writer.write(); err != nil {
				return result, err
			}
		}
		// Only files of the change can be written, so the first one holds it.
		first := one.files[0].path
		if result.texts[first] == nil {
			result.texts[first] = slices.Clone(one.files[0].source)
		}
		result.texts[first] = withSwitchHelper(one.files[0], result.texts[first], witness)
	}
	return result, nil
}

const switchHelper = `

var reconcSwitch, reconcSwitchLog = func() (int, string) {
	// Without a statement a recursion may never end. By default it takes 1 GB
	// before it stops. A program that needs more than this fails with every
	// switch on, and then no switch is asked.
	reconcSwitchDebug.SetMaxStack(64 << 20)
	number, log := reconcSwitchOS.Getenv("` + switchVariable + `"), reconcSwitchOS.Getenv("` + switchLog + `")
	if number == "" && log == "" {
		body, _ := reconcSwitchOS.ReadFile(reconcSwitchOS.Args[0] + "` + switchFile + `")
		target := &number
		for _, c := range string(body) {
			if c == '\n' {
				target = &log
			} else {
				*target += string(c)
			}
		}
		if number == "" && log == "" {
			log = WITNESS
		}
	}
	n := 0
	for _, c := range number {
		n = n*10 + int(c-'0')
	}
	return n, log
}()

var reconcSwitchSeen reconcSwitchSync.Map

func reconcOn(id int) bool {
	if reconcSwitchLog != "" {
		if _, seen := reconcSwitchSeen.LoadOrStore(id, true); !seen {
			digits := ""
			for n := id; n > 0; n /= 10 {
				digits = string(rune('0'+n%10)) + digits
			}
			if log, err := reconcSwitchOS.OpenFile(reconcSwitchLog, reconcSwitchOS.O_APPEND|reconcSwitchOS.O_CREATE|reconcSwitchOS.O_WRONLY, 0o600); err == nil {
				_, _ = log.WriteString(digits + "\n")
				_ = log.Close()
			}
		}
	}
	return id != reconcSwitch
}
`

func withSwitchHelper(file *goFile, text []byte, witness string) []byte {
	at := file.offset(file.tree.Name.End())
	body := string(text)
	return []byte(body[:at] + "; import reconcSwitchOS \"os\"; import reconcSwitchSync \"sync\"; import reconcSwitchDebug \"runtime/debug\"" + body[at:] + strings.Replace(switchHelper, "WITNESS", strconv.Quote(witness), 1))
}

// dropSwitches builds the switched code and bans the places the compiler names.
func (space *workspace) dropSwitches(ctx context.Context, switched switchedFiles, banned map[string]bool) (found, built bool, err error) {
	built, known, err := space.Builds(ctx, challenge.Arrangement{Code: challenge.Behavior})
	if err != nil || built || !known {
		return false, built, err
	}
	places, err := space.goErrors(ctx)
	if err != nil {
		return false, false, err
	}
	for _, place := range places {
		name := closestPath(switched.texts, place.file)
		best := -1
		for index, one := range switched.switches {
			if one.part.Path != name || place.line < one.part.Start || place.line > one.part.End {
				continue
			}
			if best < 0 || one.part.End-one.part.Start <= switched.switches[best].part.End-switched.switches[best].part.Start {
				best = index
			}
		}
		if best >= 0 && !banned[switched.switches[best].key] {
			banned[switched.switches[best].key], found = true, true
		}
	}
	return found, false, nil
}

type switchWriter struct {
	file  *goFile
	pkg   typedPackage
	added map[int]int
	// known are the functions that the earlier version has as well.
	known      earlierFunctions
	banned     map[string]bool
	statements bool
	result     *switchedFiles
	edits      []switchEdit
	needed     map[ast.Stmt]bool
	function   string
}

// switchEdit inserts text. At one place, closing brackets come first, inner
// ones before outer ones, then opening ones in the other order.
type switchEdit struct {
	at, cut, rank, order int
	text                 string
}

func (w *switchWriter) insert(at token.Pos, cut, rank, order int, text string) {
	w.edits = append(w.edits, switchEdit{at: w.file.offset(at), cut: cut, rank: rank, order: order, text: text})
}

func (w *switchWriter) usable(node ast.Node, kind string) (string, bool) {
	key := fmt.Sprintf("%s:%s:%d", w.file.path, kind, w.file.offset(node.Pos()))
	_, added := w.added[w.file.line(node.Pos())]
	return key, added && !w.banned[key] && (kind == "function" || len(w.result.switches) < maxSwitches)
}

func (w *switchWriter) add(node ast.Node, kind challenge.PartKind, key string) int {
	w.result.switches = append(w.result.switches, goSwitch{key: key, part: challenge.Part{
		Path: w.file.path, Kind: kind, Start: w.file.line(node.Pos()), End: w.file.line(node.End()), Function: w.function, Beyond: kind == challenge.PartStatement,
	}})
	return len(w.result.switches)
}

func (w *switchWriter) write() error {
	w.needed = map[ast.Stmt]bool{}
	ast.Inspect(w.file.tree, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncDecl:
			if node.Body != nil && node.Type.Results != nil {
				w.need(node.Body.List)
			}
		case *ast.FuncLit:
			if node.Type.Results != nil {
				w.need(node.Body.List)
			}
		}
		return true
	})
	for _, one := range w.file.functions {
		node := one.node
		if node.Body == nil {
			continue
		}
		w.function = one.key
		if key, ok := w.usable(node, "function"); ok && one.does() && !w.known.has(one) {
			id := w.add(node, challenge.PartFunction, key)
			text, named := w.zeroReturn(node.Type, id)
			if named {
				text = "return"
			}
			w.insert(node.Body.Lbrace+1, 0, 2, 0, fmt.Sprintf(" if !reconcOn(%d) { %s };", id, text))
		}
		if w.statements {
			w.list(node.Body.List, node.Type)
		}
	}
	if len(w.edits) == 0 {
		return nil
	}
	slices.SortStableFunc(w.edits, func(a, b switchEdit) int {
		if a.at != b.at {
			return a.at - b.at
		}
		if a.rank != b.rank {
			return a.rank - b.rank
		}
		return a.order - b.order
	})
	var text strings.Builder
	at := 0
	for _, one := range w.edits {
		text.Write(w.file.source[at:one.at])
		text.WriteString(one.text)
		at = one.at + one.cut
	}
	text.Write(w.file.source[at:])
	w.result.texts[w.file.path] = []byte(text.String())
	return nil
}

// need marks the statements without which a function with results does not
// build: the last one, and the last one of each of its branches.
func (w *switchWriter) need(list []ast.Stmt) {
	if len(list) == 0 {
		return
	}
	last := list[len(list)-1]
	w.needed[last] = true
	clauses := func(body *ast.BlockStmt) {
		for _, clause := range body.List {
			switch clause := clause.(type) {
			case *ast.CaseClause:
				w.need(clause.Body)
			case *ast.CommClause:
				w.need(clause.Body)
			}
		}
	}
	switch last := last.(type) {
	case *ast.BlockStmt:
		w.need(last.List)
	case *ast.IfStmt:
		w.need(last.Body.List)
		if last.Else != nil {
			w.need([]ast.Stmt{last.Else})
		}
	case *ast.SwitchStmt:
		clauses(last.Body)
	case *ast.TypeSwitchStmt:
		clauses(last.Body)
	case *ast.SelectStmt:
		clauses(last.Body)
	}
}

// zeroReturn leaves a function without computing anything. named is true when
// a bare return would give what the named results hold by then.
func (w *switchWriter) zeroReturn(function *ast.FuncType, id int) (text string, named bool) {
	if function.Results == nil || len(function.Results.List) == 0 {
		return "return", false
	}
	if len(function.Results.List[0].Names) > 0 {
		return "", true
	}
	var declared, values []string
	for index, field := range function.Results.List {
		name := fmt.Sprintf("reconcZero%d_%d", id, index)
		declared = append(declared, "var "+name+" "+w.file.text(field.Type.Pos(), field.Type.End()))
		values = append(values, name)
	}
	return strings.Join(declared, "; ") + "; return " + strings.Join(values, ", "), false
}

// visit looks for statement lists below a node.
func (w *switchWriter) visit(node ast.Node, function *ast.FuncType) {
	ast.Inspect(node, func(inner ast.Node) bool {
		switch inner := inner.(type) {
		case *ast.FuncLit:
			w.list(inner.Body.List, inner.Type)
			return false
		case *ast.BlockStmt:
			w.list(inner.List, function)
			return false
		case *ast.CaseClause:
			w.list(inner.Body, function)
			return false
		case *ast.CommClause:
			w.list(inner.Body, function)
			return false
		}
		return true
	})
}

func (w *switchWriter) list(list []ast.Stmt, function *ast.FuncType) {
	for _, statement := range list {
		if key, ok := w.usable(statement, "statement"); ok {
			w.statement(statement, function, key)
		}
		w.visit(statement, function)
	}
}

func (w *switchWriter) statement(statement ast.Stmt, function *ast.FuncType, key string) {
	switch statement := statement.(type) {
	case *ast.DeclStmt, *ast.LabeledStmt, *ast.EmptyStmt, *ast.BlockStmt:
		return
	case *ast.BranchStmt:
		if statement.Tok == token.FALLTHROUGH {
			return
		}
	case *ast.ReturnStmt:
		if !w.needed[statement] {
			break
		}
		if _, named := w.zeroReturn(function, 0); named || len(statement.Results) == 0 {
			return
		}
		id := w.add(statement, challenge.PartStatement, key)
		text, _ := w.zeroReturn(function, id)
		w.insert(statement.Pos(), 0, 3, id, fmt.Sprintf("if !reconcOn(%d) { %s }; ", id, text))
		return
	case *ast.AssignStmt:
		if statement.Tok != token.DEFINE {
			break
		}
		declared, ok := w.declarations(statement)
		if !ok {
			return
		}
		id := w.add(statement, challenge.PartStatement, key)
		w.insert(statement.Pos(), 0, 3, id, strings.Join(declared, "; ")+fmt.Sprintf("; if reconcOn(%d) { ", id))
		w.insert(statement.TokPos, len(":="), 2, 0, "=")
		w.insert(statement.End(), 0, 1, -id, " }")
		return
	}
	if w.needed[statement] {
		return
	}
	id := w.add(statement, challenge.PartStatement, key)
	w.insert(statement.Pos(), 0, 3, id, fmt.Sprintf("if reconcOn(%d) { ", id))
	w.insert(statement.End(), 0, 1, -id, " }")
}

// declarations spells the variables that := makes, so that the call behind it
// can stay out. It fails where a type has no name here or a new name hides one
// that the right side uses.
func (w *switchWriter) declarations(statement *ast.AssignStmt) ([]string, bool) {
	var declared []string
	fresh := map[string]bool{}
	for _, left := range statement.Lhs {
		name, ok := left.(*ast.Ident)
		if !ok || name.Name == "_" || w.pkg.info.Defs[name] == nil {
			continue
		}
		text, ok := w.typeText(w.pkg.info.Defs[name].Type())
		if !ok {
			return nil, false
		}
		fresh[name.Name] = true
		declared = append(declared, "var "+name.Name+" "+text)
	}
	hides := false
	for _, right := range statement.Rhs {
		ast.Inspect(right, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				ast.Inspect(node.X, func(inner ast.Node) bool {
					name, ok := inner.(*ast.Ident)
					hides = hides || ok && fresh[name.Name]
					return true
				})
				return false
			case *ast.Ident:
				hides = hides || fresh[node.Name]
			}
			return true
		})
	}
	return declared, len(declared) > 0 && !hides
}

func (w *switchWriter) typeText(kind types.Type) (string, bool) {
	imports := map[string]string{}
	for _, spec := range w.file.tree.Imports {
		if name, err := strconv.Unquote(spec.Path.Value); err == nil {
			imports[name] = "="
			if spec.Name != nil {
				imports[name] = spec.Name.Name
			}
		}
	}
	ok := true
	text := types.TypeString(kind, func(pkg *types.Package) string {
		if pkg == w.pkg.types {
			return ""
		}
		switch name := imports[pkg.Path()]; name {
		case "", ".", "_":
			ok = false
			return pkg.Name()
		case "=":
			return pkg.Name()
		default:
			return name
		}
	})
	if strings.Contains(text, "invalid type") || strings.Contains(text, "untyped") {
		ok = false
	}
	// A name that another package keeps for itself cannot be written here.
	for _, match := range foreignName.FindAllStringSubmatch(text, -1) {
		ok = ok && ast.IsExported(match[1])
	}
	return text, ok
}

var foreignName = lazyregexp.New(`\b\w+\.(\w+)`)
