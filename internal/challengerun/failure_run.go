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
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/testresult"
)

//go:embed reconc_cases.py
var pytestObserver string

type observation struct {
	report     testresult.Report
	count      int
	entered    string
	unmeasured []string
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

func (c *comparison) run(ctx context.Context, old bool, ids []string, probe bool) (out observation, resultErr error) {
	space, versions, err := c.prepare(ctx, old)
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
	if c.checkEdits && !old && len(ids) != 0 {
		if err := c.checkTests(ctx, space, versions); err != nil {
			return out, err
		}
		c.checkEdits = false
	}
	if probe {
		if err := out.instrument(ctx, space, versions, marker); err != nil {
			return out, err
		}
		if out.count == 0 {
			return out, nil
		}
	}
	space.environment = setVariable(space.environment, "TMPDIR", tmp)
	result, err := space.observeCases(ctx, ids)
	if err != nil {
		return out, err
	}
	c.report.Runs++
	out.report = result
	if probe {
		data, err := boundedio.ReadRegularFile(marker, maxRunOutput)
		if err == nil {
			out.entered = strings.TrimSpace(string(data))
		} else if !errors.Is(err, os.ErrNotExist) {
			out.report.Gaps = append(out.report.Gaps, "cannot read execution marker")
		}
	}
	for id, item := range out.report.Cases {
		item.Diagnostic = diagnosticRoot(item.Diagnostic, versions.root, "<checkout>")
		item.Diagnostic = diagnosticRoot(item.Diagnostic, tmp, "<tmp>")
		out.report.Cases[id] = item
	}
	return out, nil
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
		left := before == "" || strings.ContainsRune(" \t\n\r=:([\"'", rune(before[len(before)-1]))
		right := after == "" || strings.ContainsRune("/\\ \t\n\r:)]\"'", rune(after[0]))
		if left && right {
			b.WriteString(label)
		} else {
			b.WriteString(root)
		}
		text = after
	}
}

func (space *workspace) observeCases(ctx context.Context, ids []string) (testresult.Report, error) {
	env := space.environment
	log := filepath.Join(space.home, "cases.jsonl")
	python := strings.Contains(space.command, "pytest") || strings.Contains(space.command, "py.test")
	if python {
		data, err := json.Marshal(ids)
		if err != nil {
			return testresult.Report{}, err
		}
		if err := os.WriteFile(filepath.Join(space.home, "reconc_cases.py"), []byte(pytestObserver), 0600); err != nil {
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
	} else if len(ids) == 0 && !strings.Contains(space.command, "-json") {
		env = extend(env, "GOFLAGS", "-v -count=1")
	} else {
		env = extend(env, "GOFLAGS", "-json -count=1")
		if selection := selectedGoTests(ids); selection != "" {
			env = extend(env, "GOFLAGS", "-run="+selection)
		}
	}
	run, err := space.executeWith(ctx, space.command, env, maxLabelOutput)
	if err != nil {
		return testresult.Report{}, err
	}
	var report testresult.Report
	if python {
		data, err := boundedio.ReadRegularFile(log, maxLabelOutput)
		if err != nil {
			return testresult.Report{Gaps: []string{"missing or incomplete pytest log"}}, nil
		}
		report = testresult.Pytest(string(data), run.exitCode)
	} else if len(ids) == 0 && !strings.Contains(run.output, `"Action":`) {
		report = testresult.GoText(run.output)
	} else {
		report = testresult.Go(run.output, run.truncated)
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
