package challengerun

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/testresult"
)

var (
	//go:embed reconc_cases.py
	pytestObserver string
	//go:embed sitecustomize.py
	pythonRedirect string
)

// pytestOptions add the observer. It takes them back out of the environment, so
// a pytest that a test starts runs as the project wants it.
const pytestOptions = "-p reconc_cases -vv --color=no --assert=rewrite"

type observation struct {
	report testresult.Report
	// count is the number of changed functions that carry a mark.
	count      int
	entries    []entryMark
	marks      []scriptMark
	unmeasured []string
}

// runPlan says what one run of the command is for. Without ids it is whole.
type runPlan struct {
	old, probe, events bool
	// whole runs every test although only ids are asked about.
	whole bool
	// bare leaves out every file that the present code can have made.
	bare      bool
	ids, skip []string
	// programs lets later runs of the same tests on the same state start what the first one
	// built.
	programs startedPrograms
}

func (c *comparison) python() bool { return usesPytest(c.report.Command) }

func usesPytest(command string) bool {
	return strings.Contains(command, "pytest") || strings.Contains(command, "py.test")
}

// Verbose output loses the marks of the error lines, and a run that stops at
// the first failure hides the others. Both flags only change the output.
var goRunFlag = lazyregexp.New(`(\bgo test\b[^|;&\n]*?)\s--?(?:test\.)?(?:v|failfast)(?:=\w+)?(\s|$)`)

func plainGoTest(command string) string {
	for {
		plain := goRunFlag.ReplaceAllString(command, "$1$2")
		if plain == command {
			return plain
		}
		command = plain
	}
}

var failfastSetting = lazyregexp.New(`(^|\s)--?(?:test\.)?failfast(?:=\w+)?(\s|$)`)

// withoutFailfast lifts the flag where the settings of the caller hold it. It
// hides the failures behind the first one.
func withoutFailfast(environment []string) []string {
	result := slices.Clone(environment)
	for index, entry := range result {
		if flags, found := strings.CutPrefix(entry, "GOFLAGS="); found {
			result[index] = "GOFLAGS=" + strings.TrimSpace(failfastSetting.ReplaceAllString(flags, "$1$2"))
		}
	}
	return result
}

// goSelection is the user's own choice of tests. Ours lies inside of it.
var goSelection = lazyregexp.New(`(\bgo test\b[^|;&\n]*?)\s--?(?:test\.)?(?:run|skip)(?:=|\s+)(?:'[^']*'|"[^"]*"|\S+)`)

// An assignment in the command would hide the one Reconc makes.
var inlineAssignment = lazyregexp.New(`(^|[\s;&(])(GOFLAGS|PYTEST_ADDOPTS|PYTHONPATH|NODE_OPTIONS)=`)

func keepAssignments(command string) string {
	return inlineAssignment.ReplaceAllStringFunc(command, func(match string) string {
		separator := " "
		if strings.HasSuffix(match, "PYTHONPATH=") {
			separator = string(os.PathListSeparator)
		}
		name := strings.TrimRight(strings.TrimLeft(match, " \t\n;&("), "=")
		return match + `"$` + name + separator + `"`
	})
}

func setVariable(env []string, key, value string) []string {
	env = slices.DeleteFunc(env, func(s string) bool { return strings.HasPrefix(s, key+"=") })
	return append(env, key+"="+value)
}

func selectedGoTests(ids []string) string {
	var names []string
	for _, id := range ids {
		_, test, ok := strings.Cut(id, "::")
		if !ok || strings.ContainsAny(test, " \t\r\n") {
			return ""
		}
		parts := strings.Split(test, "/")
		for i, p := range parts {
			parts[i] = "^" + regexp.QuoteMeta(p) + "$"
		}
		names = append(names, strings.Join(parts, "/"))
	}
	return strings.Join(names, "|")
}

func (c *comparison) run(ctx context.Context, plan runPlan) (out observation, resultErr error) {
	space, versions, err := c.prepare(ctx, plan.old, plan.bare)
	if err != nil {
		return out, err
	}
	defer func() { resultErr = errors.Join(resultErr, retention.RemoveTree(space.home)) }()
	tmp, err := temporaryDirectory()
	if err != nil {
		return out, err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(tmp)) }()
	marker := filepath.Join(space.home, "entered")
	if c.checkEdits && !plan.old && !plan.whole && len(plan.ids) != 0 {
		if err := c.checkTests(ctx, space, versions); err != nil {
			return out, err
		}
		c.checkEdits = false
	}
	if plan.probe {
		if err := out.instrument(ctx, space, versions, marker, c.script); err != nil {
			return out, err
		}
		if out.count == 0 {
			return out, nil
		}
	}
	space.environment = setVariable(space.environment, "TMPDIR", tmp)
	if c.offline {
		space.environment = takeOffline(space.environment)
	}
	if usesPytest(space.command) {
		space.environment = setVariable(space.environment, "RECONC_ORIGINAL", c.checkout)
		space.environment = setVariable(space.environment, "RECONC_PRIVATE", versions.root)
	}
	result, err := space.observeCases(ctx, plan)
	if err != nil {
		return out, err
	}
	c.report.Runs++
	out.report = result
	if plan.probe && c.script {
		if out.marks, err = space.readScriptMarks(marker); err != nil {
			out.report.Gaps = append(out.report.Gaps, "cannot read execution marker")
		}
	} else if plan.probe {
		if out.entries, err = c.readEntries(space, marker, plan.ids); err != nil {
			out.report.Gaps = append(out.report.Gaps, "cannot read execution marker")
		}
	}
	if out.report.Failing {
		hooks := space.scriptHooks(out.report)
		for _, id := range out.report.Failures() {
			file, _, _ := strings.Cut(id, "::")
			switch {
			case space.scriptFile(file) == "":
				// Neither its own edits nor its calls can be told then.
				out.report.Gaps = append(out.report.Gaps, id+": the file of this test was not found")
			case slices.Contains(hooks, id):
				out.report.Gaps = append(out.report.Gaps, id+": failed in a hook around the tests")
			}
		}
	}
	resolved, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		return out, err
	}
	checkout, err := filepath.EvalSymlinks(versions.root)
	if err != nil {
		return out, err
	}
	for id, item := range out.report.Cases {
		item.Diagnostic = diagnosticRoot(item.Diagnostic, versions.root, "<checkout>")
		if checkout != versions.root {
			item.Diagnostic = diagnosticRoot(item.Diagnostic, checkout, "<real checkout>")
		}
		if resolved != tmp {
			// The same directory under its real name stays distinguishable.
			item.Diagnostic = diagnosticRoot(item.Diagnostic, resolved, "<real tmp>")
		}
		item.Diagnostic = diagnosticRoot(item.Diagnostic, tmp, "<tmp>")
		out.report.Cases[id] = item
	}
	tree := strings.NewReplacer(checkout, "<checkout>", versions.root, "<checkout>", resolved, "<tmp>", tmp, "<tmp>")
	for id, item := range out.report.Cases {
		item.Log, item.Around = tree.Replace(item.Log), tree.Replace(item.Around)
		out.report.Cases[id] = item
	}
	for id, text := range out.report.Parents {
		out.report.Parents[id] = tree.Replace(text)
	}
	if plan.old {
		if c.moved == nil {
			if c.moved, err = c.findMovedLines(ctx, versions); err != nil {
				return out, err
			}
		}
		c.moved.followReport(&out.report)
	}
	return out, nil
}

// temporaryDirectory has a name of the same length in every run. Some messages
// point to a column or are cut at a width.
func temporaryDirectory() (string, error) {
	for {
		name := filepath.Join(os.TempDir(), "rc-"+strings.ToLower(rand.Text()[:10]))
		if err := os.Mkdir(name, 0o700); !errors.Is(err, fs.ErrExist) {
			return name, err
		}
	}
}

// entryMark is one entry into a changed function. test is empty where the
// function was not entered on the stack of a test.
type entryMark struct {
	label, test string
	// apart holds the tests that run in another process than this one.
	apart []string
}

// collecting is the phase in which pytest loads a file.
const collecting = " (collect)"

func (mark entryMark) collects() bool { return strings.HasSuffix(mark.test, collecting) }

// collected reports whether the entry came while pytest loaded the file of a test.
func (mark entryMark) collected(id string) bool {
	return strings.HasPrefix(id, strings.TrimSuffix(mark.test, collecting)+"::")
}

// readEntries reads the marks of a run. In Go every package is a process of its
// own, and another one may enter by itself.
func (c *comparison) readEntries(space *workspace, marker string, ids []string) ([]entryMark, error) {
	files, err := filepath.Glob(marker + "*")
	if err != nil {
		return nil, err
	}
	var entries []entryMark
	for _, file := range files {
		data, err := boundedio.ReadRegularFile(file, maxRunOutput)
		if err != nil {
			return nil, err
		}
		fields := strings.SplitN(string(data), "\n", 4)
		if len(fields) != 4 {
			return nil, errors.New("incomplete execution marker")
		}
		mark, directory, program := entryMark{label: fields[0], test: fields[3]}, fields[1], fields[2]
		// A program that a test starts can run anywhere. go run starts it from
		// its own directory or, if it was built before, from the build cache.
		started := strings.Contains(program, "/exe/") || strings.HasSuffix(filepath.Dir(program), "-d")
		if directory != "" {
			mark.test = space.goTest(mark.test)
		}
		if directory != "" && strings.HasSuffix(program, ".test") && !started {
			for _, id := range ids {
				if !space.mayRunIn(directory, id) {
					mark.apart = append(mark.apart, id)
				}
			}
		}
		entries = append(entries, mark)
	}
	return entries, nil
}

// entriesOf returns the changed functions that a test entered. unclear is one
// that was entered without a test to name, or by another part of the same test.
func (o observation) entriesOf(id string) (mine []string, unclear string) {
	_, test, _ := strings.Cut(id, "::")
	top, _, below := strings.Cut(test, "/")
	for _, mark := range o.entries {
		// The phase stands at the end. A parameter can hold parentheses as well.
		at := strings.LastIndex(mark.test, " (")
		python := at >= 0
		name, phase := mark.test[:max(at, 0)], mark.test[max(at, 0):]
		own := name == id
		if !python {
			own = mark.test == top && !below
		}
		switch {
		case slices.Contains(mark.apart, id):
		case own:
			if !slices.Contains(mine, mark.label) {
				mine = append(mine, mark.label)
			}
		case phase == collecting && !mark.collected(id):
		case mark.test == "", phase == collecting, phase == " (setup)", phase == " (shared)", !python && mark.test == top:
			// pytest prepares a shared fixture with the first test that uses
			// it, and a cache keeps the result of the first call.
			unclear = mark.label
		}
	}
	slices.Sort(mine)
	return mine, unclear
}

// mayRunIn is false only for the directory of another package with tests.
func (space *workspace) mayRunIn(directory, id string) bool {
	pkg, _, _ := strings.Cut(id, "::")
	root, err := filepath.EvalSymlinks(space.directory)
	if err != nil {
		return true
	}
	if directory, err = filepath.EvalSymlinks(directory); err != nil {
		return true
	}
	below, err := filepath.Rel(root, directory)
	if err != nil || !filepath.IsLocal(below) {
		return true
	}
	if space.inPackage(filepath.ToSlash(filepath.Join(below, "x.go")), pkg) {
		return true
	}
	tests, err := filepath.Glob(filepath.Join(directory, "*_test.go"))
	return err != nil || len(tests) == 0
}

// Unlike commands, a diagnostic has no path aliases. Preserve every byte
// outside the exact private prefix, including generated subdirectory names.
func diagnosticRoot(text, root, label string) string {
	if root == "" || !strings.Contains(text, root) {
		return text
	}
	var b strings.Builder
	for {
		before, after, found := strings.Cut(text, root)
		if !found {
			b.WriteString(text)
			return b.String()
		}
		b.WriteString(before)
		left := before == "" || strings.ContainsRune(" \t\n\r=:([{<,\"'`", rune(before[len(before)-1])) || strings.HasSuffix(before, "://")
		right := after == "" || strings.ContainsRune("/\\ \t\n\r:)]}>,;\"'`", rune(after[0]))
		if left && right {
			b.WriteString(label)
		} else {
			b.WriteString(root)
		}
		text = after
	}
}

func (space *workspace) observeCases(ctx context.Context, plan runPlan) (testresult.Report, error) {
	env, ids, command := withoutFailfast(space.environment), plan.ids, keepAssignments(space.command)
	if plan.whole {
		ids = nil
	}
	log := filepath.Join(space.home, "cases.jsonl")
	python := usesPytest(command)
	if python {
		if err := space.forgetLastFailed(); err != nil {
			return testresult.Report{}, err
		}
		data, err := json.Marshal(ids)
		if err != nil {
			return testresult.Report{}, err
		}
		if err := os.WriteFile(filepath.Join(space.home, "reconc_cases.py"), []byte(pytestObserver), 0600); err != nil {
			return testresult.Report{}, err
		}
		if err := os.WriteFile(filepath.Join(space.home, "sitecustomize.py"), []byte(pythonRedirect), 0600); err != nil {
			return testresult.Report{}, err
		}
		search := space.home
		for _, v := range env {
			if value, ok := strings.CutPrefix(v, "PYTHONPATH="); ok && value != "" {
				search += string(os.PathListSeparator) + value
			}
		}
		env = setVariable(env, "PYTHONPATH", search)
		env = setVariable(env, "RECONC_CASE_LOG", log)
		env = setVariable(env, "RECONC_CASE_IDS", string(data))
		env = setVariable(env, "RECONC_CASE_OPTIONS", pytestOptions)
		env = extend(env, "PYTEST_ADDOPTS", pytestOptions)
	} else if command = plainGoTest(command); len(ids) == 0 && !plan.events && !strings.Contains(command, "-json") {
		env = extend(env, "GOFLAGS", "-v -count=1")
		if skip := selectedGoTests(plan.skip); skip != "" {
			env = extend(env, "GOFLAGS", "-skip="+skip)
		}
	} else {
		env = extend(env, "GOFLAGS", "-json -count=1")
		if skip := selectedGoTests(plan.skip); skip != "" {
			env = extend(env, "GOFLAGS", "-skip="+skip)
		}
		if selection := selectedGoTests(ids); selection != "" {
			for previous := ""; previous != command; {
				previous, command = command, goSelection.ReplaceAllString(command, "$1")
			}
			env = extend(env, "GOFLAGS", "-run="+selection)
		}
	}
	if !python {
		space.links.trim()
		env = space.links.use(env, command)
	}
	run, err := space.runCommand(ctx, command, env, plan)
	if err != nil {
		return testresult.Report{}, err
	}
	if !python && strings.Contains(run.output, "TAP version 13\n") && !run.timedOut {
		// Node before version 23 prints TAP into a pipe.
		run, err = space.executeWith(ctx, command, extend(env, "NODE_OPTIONS", "--test-reporter=spec"), maxLabelOutput)
		if err != nil {
			return testresult.Report{}, err
		}
	}
	var report testresult.Report
	if python {
		data, err := boundedio.ReadRegularFile(log, maxLabelOutput)
		if err != nil {
			gap := "missing or incomplete pytest log"
			// The output says why, for example that pytest is not installed.
			lines := strings.Split(strings.TrimSpace(run.output), "\n")
			if last := strings.TrimSpace(lines[len(lines)-1]); last != "" && len(last) <= 200 {
				gap += ": " + last
			}
			return testresult.Report{Gaps: []string{gap}, Stopped: stoppedAt(run.output)}, nil
		}
		report = testresult.Pytest(string(data), run.exitCode)
	} else if testresult.IsScript(run.output) {
		report = testresult.Script(run.output, run.truncated)
	} else if len(ids) == 0 && !strings.Contains(run.output, `"Action":`) {
		report = testresult.GoText(run.output)
	} else {
		report = testresult.Go(run.output, run.truncated)
	}
	if (len(ids) > 0 || len(plan.skip) > 0) && (run.exitCode == 0 || python && run.exitCode == 5) {
		// None of the selected tests exists here. That is an answer.
		if report.Gaps = slices.DeleteFunc(report.Gaps, func(gap string) bool { return gap == testresult.NoTests }); len(report.Cases) == 0 {
			return report, nil
		}
	}
	if plan.probe && lostMark(run.output) {
		report.Gaps = append(report.Gaps, "an entry could not be recorded")
	}
	if len(report.Cases) == 0 && !run.timedOut && stoppedEarly(python, run.exitCode, report.Gaps) {
		report.Stopped = stoppedAt(run.output)
	}
	switch {
	case run.timedOut:
		report.Gaps = append(report.Gaps, "command timed out")
	case run.truncated:
		report.Gaps = append(report.Gaps, "truncated command output")
	case (run.exitCode == 0) != (len(report.Failures()) == 0):
		report.Gaps = append(report.Gaps, fmt.Sprintf("exit %d disagrees with identified failures", run.exitCode))
	}
	return report, nil
}
