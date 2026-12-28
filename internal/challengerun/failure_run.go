package challengerun

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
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

type observation struct {
	report testresult.Report
	// count is the number of changed functions that carry a mark.
	count      int
	entries    []string
	marks      []scriptMark
	unmeasured []string
}

// runPlan says what one run of the command is for. Without ids it is whole.
type runPlan struct {
	old, probe, events bool
	ids, skip          []string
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
	space, versions, err := c.prepare(ctx, plan.old)
	if err != nil {
		return out, err
	}
	defer func() { resultErr = errors.Join(resultErr, retention.RemoveTree(space.home)) }()
	tmp, err := os.MkdirTemp("", "rc-")
	if err != nil {
		return out, err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(tmp)) }()
	marker := filepath.Join(space.home, "entered")
	if c.checkEdits && !plan.old && len(plan.ids) != 0 {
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
		if out.marks, err = readScriptMarks(marker); err != nil {
			out.report.Gaps = append(out.report.Gaps, "cannot read execution marker")
		}
	} else if plan.probe {
		if out.entries, err = c.readEntries(space, marker, plan.ids); err != nil {
			out.report.Gaps = append(out.report.Gaps, "cannot read execution marker")
		}
	}
	if out.report.Failing {
		for _, id := range out.report.Failures() {
			file, _, _ := strings.Cut(id, "::")
			switch {
			case space.scriptFile(file) == "":
				// Neither its own edits nor its calls can be told then.
				out.report.Gaps = append(out.report.Gaps, id+": the file of this test was not found")
			case space.inScriptHook(out.report.Cases[id].Diagnostic):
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
	return out, nil
}

// readEntries returns the changed functions that these tests entered. In Go
// every package is a process of its own, and another one may enter by itself.
func (c *comparison) readEntries(space *workspace, marker string, ids []string) ([]string, error) {
	files, err := filepath.Glob(marker + "*")
	if err != nil {
		return nil, err
	}
	var entries []string
	for _, file := range files {
		data, err := boundedio.ReadRegularFile(file, maxRunOutput)
		if err != nil {
			return nil, err
		}
		label, rest, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
		directory, program, _ := strings.Cut(rest, "\n")
		// A program that a test starts can run anywhere. go run starts it from
		// its own directory or, if it was built before, from the build cache.
		started := strings.Contains(program, "/exe/") || strings.HasSuffix(filepath.Dir(program), "-d")
		if directory != "" && strings.HasSuffix(program, ".test") && !started && !slices.ContainsFunc(ids, func(id string) bool { return space.mayRunIn(directory, id) }) {
			continue
		}
		if !slices.Contains(entries, label) {
			entries = append(entries, label)
		}
	}
	slices.Sort(entries)
	return entries, nil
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
	env, ids, command := space.environment, plan.ids, keepAssignments(space.command)
	log := filepath.Join(space.home, "cases.jsonl")
	python := usesPytest(command)
	if python {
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
		env = extend(env, "PYTEST_ADDOPTS", "-p reconc_cases -vv --color=no")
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
	run, err := space.executeWith(ctx, command, env, maxLabelOutput)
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
			return testresult.Report{Gaps: []string{"missing or incomplete pytest log"}}, nil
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
