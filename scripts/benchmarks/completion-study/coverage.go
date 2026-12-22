package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
)

// coverage says how many of the changed lines that a tool can measure were
// executed by the tests.
type coverage struct {
	Measured int `json:"measured"`
	Executed int `json:"executed"`
}

// lines maps a repository path to line numbers and whether they ran.
type lines map[string]map[int]bool

func (all lines) mark(path string, line int, ran bool) {
	if all[path] == nil {
		all[path] = map[int]bool{}
	}
	all[path][line] = all[path][line] || ran
}

// coverage runs the tests with the coverage tool of the project. It returns
// nil where the project has none or the tool fails.
func (w *workspace) coverage(ctx context.Context, code []string) (*coverage, error) {
	if w.repo.Coverage == "" {
		return nil, nil
	}
	target := filepath.Join(filepath.Dir(w.tree), "coverage")
	if err := os.RemoveAll(target); err != nil {
		return nil, err
	}
	command := strings.ReplaceAll(w.lab.command(w.repo, w.repo.Coverage), "{out}", target)
	if _, err := w.sandboxed(ctx, 2*testTimeout, "/bin/sh", "-c", command); err != nil {
		return nil, err
	}
	report := target
	if w.repo.CoverageFormat == "istanbul" {
		report = filepath.Join(target, "coverage-final.json")
	}
	body, err := boundedio.ReadFile(report, 128<<20)
	if err != nil {
		return nil, nil
	}
	var ran lines
	switch w.repo.CoverageFormat {
	case "go":
		module, err := boundedio.ReadFile(filepath.Join(w.tree, "go.mod"), 1<<20)
		if err != nil {
			return nil, nil
		}
		ran = goCoverage(string(body), moduleName(string(module)))
	case "python":
		ran, err = pythonCoverage(body)
	case "istanbul":
		ran, err = istanbulCoverage(body, w.tree)
	}
	if err != nil {
		return nil, nil
	}
	changed, err := w.changedLines(ctx, code)
	if err != nil {
		return nil, err
	}
	answer := &coverage{}
	for path, numbers := range changed {
		for _, number := range numbers {
			if executed, measured := ran[path][number]; measured {
				answer.Measured++
				if executed {
					answer.Executed++
				}
			}
		}
	}
	return answer, nil
}

var hunk = regexp.MustCompile(`^@@ -\S+ \+(\d+)(?:,(\d+))? @@`)

// changedLines lists the new line numbers of the changed code.
func (w *workspace) changedLines(ctx context.Context, code []string) (map[string][]int, error) {
	if _, err := git(ctx, w.tree, "add", "-A", "-N"); err != nil {
		return nil, err
	}
	arguments := []string{"diff", "-U0", "--no-renames", "--no-color", "--no-ext-diff", "HEAD", "--"}
	for _, name := range code {
		arguments = append(arguments, ":(literal)"+name)
	}
	text, err := git(ctx, w.tree, arguments...)
	if err != nil {
		return nil, err
	}
	changed, path := map[string][]int{}, ""
	for _, line := range strings.Split(text, "\n") {
		if name, found := strings.CutPrefix(line, "+++ b/"); found {
			path = strings.TrimSpace(name)
			continue
		}
		match := hunk.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		start, count := atoi(match[1]), 1
		if match[2] != "" {
			count = atoi(match[2])
		}
		for offset := range count {
			changed[path] = append(changed[path], start+offset)
		}
	}
	return changed, nil
}

func atoi(text string) int {
	value, err := strconv.Atoi(text)
	if err != nil {
		return 0
	}
	return value
}

func moduleName(module string) string {
	for _, line := range strings.Split(module, "\n") {
		if name, found := strings.CutPrefix(line, "module "); found {
			return strings.TrimSpace(name)
		}
	}
	return ""
}

var goBlock = regexp.MustCompile(`^(.+):(\d+)\.\d+,(\d+)\.\d+ \d+ (\d+)$`)

func goCoverage(profile, module string) lines {
	all := lines{}
	for _, line := range strings.Split(profile, "\n") {
		match := goBlock.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		path := strings.TrimPrefix(match[1], module+"/")
		for number := atoi(match[2]); number <= atoi(match[3]); number++ {
			all.mark(path, number, match[4] != "0")
		}
	}
	return all
}

func pythonCoverage(body []byte) (lines, error) {
	var report struct {
		Files map[string]struct {
			Executed []int `json:"executed_lines"`
			Missing  []int `json:"missing_lines"`
		} `json:"files"`
	}
	if err := json.Unmarshal(body, &report); err != nil {
		return nil, err
	}
	all := lines{}
	for path, file := range report.Files {
		for _, number := range file.Executed {
			all.mark(path, number, true)
		}
		for _, number := range file.Missing {
			all.mark(path, number, false)
		}
	}
	return all, nil
}

func istanbulCoverage(body []byte, root string) (lines, error) {
	type position struct {
		Line int `json:"line"`
	}
	var report map[string]struct {
		Statements map[string]struct {
			Start position `json:"start"`
			End   position `json:"end"`
		} `json:"statementMap"`
		Counts map[string]int `json:"s"`
	}
	if err := json.Unmarshal(body, &report); err != nil {
		return nil, err
	}
	all := lines{}
	for path, file := range report {
		relative, err := filepath.Rel(root, path)
		if err != nil {
			continue
		}
		for id, span := range file.Statements {
			// A statement counts at the line where it starts.
			all.mark(filepath.ToSlash(relative), span.Start.Line, file.Counts[id] > 0)
		}
	}
	return all, nil
}
