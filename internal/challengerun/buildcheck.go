package challengerun

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// buildCheck is a command that tells a combination that does not compile from
// one whose tests fail.
type buildCheck struct {
	command string
	// failure is the only exit code that means "does not build". Zero means
	// every exit code except success.
	failure int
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
	add := func(directory, text string) {
		if directory != "." {
			text = "cd " + quoteArgument(directory) + " && " + text
		}
		if check := (buildCheck{command: text}); !slices.Contains(checks, check) {
			checks = append(checks, check)
		}
	}
	for _, file := range code {
		switch path.Ext(file) {
		case ".go":
			if directory, found := nearest(root, file, "go.mod"); found {
				// One analyzer that needs no facts costs little more than the
				// type check, which covers the test files as well.
				add(directory, "go vet"+goTags(command)+" -nilfunc ./...")
			}
		case ".rs":
			if directory, found := nearest(root, file, "Cargo.toml"); found {
				add(directory, "cargo check --quiet --tests")
			}
		case ".ts", ".tsx", ".mts", ".cts":
			directory, configured := nearest(root, file, "tsconfig.json")
			modules, installed := nearest(root, file, "node_modules/.bin/tsc")
			if configured && installed {
				relative, err := filepath.Rel(filepath.FromSlash(directory), filepath.FromSlash(modules))
				if err == nil {
					add(directory, quoteArgument("./"+path.Join(filepath.ToSlash(relative), "node_modules/.bin/tsc"))+" --noEmit")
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

// goTags returns the build tags of a Go test command.
func goTags(command string) string {
	fields := strings.Fields(command)
	for index, field := range fields {
		name, value, joined := strings.Cut(strings.TrimPrefix(field, "-"), "=")
		if name != "-tags" && name != "tags" {
			continue
		}
		if joined {
			return " -tags=" + value
		}
		if index+1 < len(fields) {
			return " -tags=" + fields[index+1]
		}
	}
	return ""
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
