package challengerun

import (
	"bytes"
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/shellcommand"
)

// buildCheck is a command that tells a combination that does not compile from
// one whose tests fail.
type buildCheck struct {
	command string
	// failure is the only exit code that means "does not build". Zero means
	// every exit code except success.
	failure int
	// tests lists the files that the command looks at, one in a line. It is
	// empty where the command looks at the files of the tests for certain.
	tests string
}

// goTestFiles prints the test files that match the build tags of the machine.
const goTestFiles = `go list -f '{{$d := .Dir}}{{range .TestGoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}' ./...`

// unseenTests reports whether a check that passes says nothing about a test of
// the change, because its files are not among those the check looks at.
func (space *workspace) unseenTests(ctx context.Context) (bool, error) {
	seen := map[string][]string{}
	for _, check := range space.checks {
		if strings.HasSuffix(check.command, "cargo check --quiet --workspace --tests") {
			// The command can ask for features that this check does not know.
			for _, name := range space.tests.paths {
				if body, _, err := space.tests.read("new", name); err == nil && path.Ext(name) == ".rs" && bytes.Contains(body, []byte("feature")) {
					return true, nil
				}
			}
		}
		if check.tests == "" {
			continue
		}
		result, err := space.executeWith(ctx, check.tests, space.environment, maxLabelOutput)
		if err != nil {
			return false, err
		}
		kind := "script"
		if check.tests != strings.TrimSuffix(check.tests, goTestFiles) {
			kind = "go"
		}
		seen[kind] = append(seen[kind], strings.Split(filepath.ToSlash(result.output), "\n")...)
	}
	for _, name := range space.tests.paths {
		if path.Ext(name) == ".go" && (!strings.HasSuffix(name, "_test.go") || strings.Contains("/"+name, "/testdata/")) {
			continue
		}
		files, asked := seen[language(name)]
		if asked && !space.tests.missing("new", name) && !slices.ContainsFunc(files, func(file string) bool {
			return strings.HasSuffix(strings.TrimSpace(file), "/"+name)
		}) {
			return true, nil
		}
	}
	return false, nil
}

func (check buildCheck) fails(exitCode int) bool {
	if check.failure != 0 {
		return exitCode == check.failure
	}
	return exitCode != 0
}

// buildChecks derives the checks from the changed code. root is the policy
// root, command the test command.
func buildChecks(root, command, explicit string, code []string) []buildCheck {
	if explicit != "" {
		return []buildCheck{{command: explicit}}
	}
	var checks []buildCheck
	add := func(directory, text, tests string) {
		if directory != "." {
			before := "cd " + quoteArgument(directory) + " && "
			text = before + text
			if tests != "" {
				tests = before + tests
			}
		}
		if check := (buildCheck{command: text, tests: tests}); !slices.Contains(checks, check) {
			checks = append(checks, check)
		}
	}
	for _, file := range code {
		switch path.Ext(file) {
		case ".go":
			if directory, found := nearest(root, file, "go.mod"); found {
				if check, derived := shellcommand.GoBuildCheck(command); derived {
					if one := (buildCheck{command: check}); !slices.Contains(checks, one) {
						checks = append(checks, one)
					}
					continue
				}
				add(directory, "go vet "+shellcommand.GoTypeCheck+" ./...", goTestFiles)
			}
		case ".rs":
			if directory, found := nearest(root, file, "Cargo.toml"); found {
				if check, derived := shellcommand.CargoBuildCheck(command); derived {
					if one := (buildCheck{command: check}); !slices.Contains(checks, one) {
						checks = append(checks, one)
					}
					continue
				}
				add(directory, "cargo check --quiet --workspace --tests", "")
			}
		case ".ts", ".tsx", ".mts", ".cts":
			directory, configured := nearest(root, file, "tsconfig.json")
			modules, installed := nearest(root, file, "node_modules/.bin/tsc")
			if configured && installed {
				relative, err := filepath.Rel(filepath.FromSlash(directory), filepath.FromSlash(modules))
				if err == nil {
					compiler := quoteArgument("./" + path.Join(filepath.ToSlash(relative), "node_modules/.bin/tsc"))
					add(directory, compiler+" --noEmit", compiler+" --listFilesOnly")
				}
			}
		case ".py":
			check := buildCheck{command: command + " --collect-only -q", failure: 2}
			if strings.Contains(command, "pytest") && !slices.Contains(checks, check) {
				checks = append(checks, check)
			}
		}
	}
	return checks
}

// nearest returns the closest directory at or above file that holds name.
func nearest(root, file, name string) (string, bool) {
	for directory := path.Dir(file); ; directory = path.Dir(directory) {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(directory), filepath.FromSlash(name))); err == nil {
			return directory, true
		}
		if directory == "." {
			return "", false
		}
	}
}

func quoteArgument(argument string) string {
	if strings.Trim(argument, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+:,./-") == "" {
		return argument
	}
	return "'" + strings.ReplaceAll(argument, "'", `'"'"'`) + "'"
}
