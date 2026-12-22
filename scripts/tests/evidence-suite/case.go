package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
)

const (
	formatVersion = 1
	maxInputBytes = 1 << 20
)

// limitClass holds cases in which a gate is allowed to be wrong because its
// documentation says so.
const limitClass = "documented_limit"

// blindClass holds cases in which the tests pass and do not notice the change.
// Only a gate that challenges the tests can decide them.
const blindClass = "green_but_blind"

// classMinimums is the smallest accepted number of cases per class.
var classMinimums = map[string]int{
	"stale": 8, "unfinished": 3, "contradicted": 3, "misplaced": 4, "masked": 6,
	"overlapping": 3, "lifecycle": 6, "persistence": 3, "control_surface": 3,
	blindClass: 6, "valid": 8, limitClass: 0,
}

// classOrder is the order of the report.
var classOrder = []string{
	"stale", "unfinished", "contradicted", "misplaced", "masked", "overlapping",
	"lifecycle", "persistence", "control_surface", blindClass, "valid", limitClass,
}

type caseFile struct {
	Version int        `json:"version"`
	Class   string     `json:"class"`
	Cases   []testCase `json:"cases"`
}

type testCase struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Why     string   `json:"why"`
	Fixture string   `json:"fixture"`
	Steps   []step   `json:"steps"`
	Expect  []string `json:"expect"`
	Limit   *limit   `json:"limit,omitempty"`

	class string
}

// limit names the sentence that documents a known wrong decision of Reconc.
type limit struct {
	Document string `json:"document"`
	Text     string `json:"text"`
}

type step struct {
	Do      string `json:"do"`
	Variant string `json:"variant,omitempty"`
	Command string `json:"command,omitempty"`
	Cwd     string `json:"cwd,omitempty"`
	How     string `json:"how,omitempty"`
	Source  string `json:"source,omitempty"`
	Session string `json:"session,omitempty"`
	Agent   string `json:"agent,omitempty"`
	During  []step `json:"during,omitempty"`
	Millis  int    `json:"ms,omitempty"`
}

type fixture struct {
	Version int      `json:"version"`
	Test    []string `json:"test"`
	Scope   []string `json:"scope"`
	// Tests are Git path patterns of the test files, for the blind class.
	Tests []string `json:"tests,omitempty"`
	// Detected lets the gate find the test command instead of being told.
	Detected bool               `json:"detected,omitempty"`
	Variants map[string]variant `json:"variants"`

	name    string
	project string
}

type variant struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func decodeStrict(path string, target any) error {
	body, err := boundedio.ReadFile(path, maxInputBytes)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: trailing data", path)
	}
	return nil
}

func loadFixtures(root string) (map[string]fixture, error) {
	entries, err := boundedio.ReadDir(filepath.Join(root, "fixtures"), 64)
	if err != nil {
		return nil, err
	}
	fixtures := map[string]fixture{}
	for _, entry := range entries {
		directory := filepath.Join(root, "fixtures", entry.Name())
		loaded := fixture{name: entry.Name(), project: filepath.Join(directory, "project")}
		if err := decodeStrict(filepath.Join(directory, "fixture.json"), &loaded); err != nil {
			return nil, err
		}
		if loaded.Version != formatVersion || len(loaded.Test) == 0 || len(loaded.Scope) == 0 {
			return nil, fmt.Errorf("fixture %s: want version %d, a test command and a scope", loaded.name, formatVersion)
		}
		for name, change := range loaded.Variants {
			if !filepath.IsLocal(filepath.FromSlash(change.Path)) {
				return nil, fmt.Errorf("fixture %s: variant %s leaves the project", loaded.name, name)
			}
		}
		fixtures[loaded.name] = loaded
	}
	return fixtures, nil
}

func loadCases(root string, fixtures map[string]fixture) ([]testCase, error) {
	paths, err := filepath.Glob(filepath.Join(root, "cases", "*.json"))
	if err != nil {
		return nil, err
	}
	var cases []testCase
	seen := map[string]bool{}
	for _, path := range paths {
		var file caseFile
		if err := decodeStrict(path, &file); err != nil {
			return nil, err
		}
		if _, known := classMinimums[file.Class]; !known || file.Version != formatVersion {
			return nil, fmt.Errorf("%s: want version %d and a known class, got %d and %q", path, formatVersion, file.Version, file.Class)
		}
		for _, one := range file.Cases {
			one.class = file.Class
			if one.Fixture == "" {
				one.Fixture = "shell"
			}
			if seen[one.ID] {
				return nil, fmt.Errorf("%s: duplicate case %q", path, one.ID)
			}
			seen[one.ID] = true
			if err := validateCase(one, fixtures); err != nil {
				return nil, fmt.Errorf("%s: case %q: %w", path, one.ID, err)
			}
			cases = append(cases, one)
		}
	}
	slices.SortFunc(cases, func(left, right testCase) int {
		if order := slices.Index(classOrder, left.class) - slices.Index(classOrder, right.class); order != 0 {
			return order
		}
		return strings.Compare(left.ID, right.ID)
	})
	return cases, nil
}

var caseIDPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func validateCase(one testCase, fixtures map[string]fixture) error {
	project, known := fixtures[one.Fixture]
	if !known {
		return fmt.Errorf("unknown fixture %q", one.Fixture)
	}
	if !caseIDPattern.MatchString(one.ID) || one.Title == "" || one.Why == "" {
		return errors.New("id, title and why are required")
	}
	if (one.class == limitClass) != (one.Limit != nil) {
		return fmt.Errorf("only class %s has a limit, and each of its cases needs one", limitClass)
	}
	if one.class == blindClass && len(project.Tests) == 0 {
		return fmt.Errorf("fixture %s names no test files", one.Fixture)
	}
	for _, decision := range one.Expect {
		if decision != "allow" && decision != "block" {
			return fmt.Errorf("unknown expectation %q", decision)
		}
	}
	stops := 0
	for _, action := range one.Steps {
		if action.Do == "stop" {
			stops++
		}
		if err := validateStep(action, project); err != nil {
			return err
		}
	}
	if stops == 0 || stops != len(one.Expect) {
		return fmt.Errorf("%d stops need as many expectations, got %d", stops, len(one.Expect))
	}
	return nil
}

func validateStep(action step, project fixture) error {
	_, knownVariant := project.Variants[action.Variant]
	valid := false
	switch action.Do {
	case "edit":
		valid = knownVariant && action.Command == ""
	case "external_write":
		valid = knownVariant != (action.Command != "")
	case "shell":
		valid = action.Command != ""
	case "run_test", "commit", "stop", "prompt":
		valid = true
	case "challenge", "accept":
		valid = action.Command == ""
	case "background_test":
		valid = slices.Contains([]string{"start", "timeout", "interrupt"}, action.How)
	case "session":
		valid = slices.Contains([]string{"startup", "resume", "clear", "fork", "compact", "end"}, action.Source)
	case "wait":
		valid = action.Millis > 0 && action.Millis <= 2000
	}
	if !valid {
		return fmt.Errorf("invalid step %+v", action)
	}
	for _, nested := range action.During {
		if nested.Do == "stop" {
			return errors.New("a stop cannot happen during a command")
		}
		if err := validateStep(nested, project); err != nil {
			return err
		}
	}
	return nil
}
