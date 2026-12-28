package challengerun

import (
	"context"
	"encoding/json"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/retention"
)

var (
	testRunner   = lazyregexp.New(`\bgo test\b|\b(?:pytest|py\.test|vitest|jest|mocha|ava)\b(?:[^./\w-]|$)|\bbun test\b|\bnode\b[^|;&\n]*--test\b`)
	packageRun   = lazyregexp.New(`\b(?:npm|pnpm|yarn|bun)\b((?:\s+-{1,2}[\w-]+(?:[= ][\w./@-]+)?)*)\s+(?:run(?:-script)?\s+)?([\w:.-]+)`)
	makeRun      = lazyregexp.New(`\bmake\b([^|;&\n]*)`)
	stopsAtFirst = lazyregexp.New(`--bail\b(?:[= ]0\b)?|\s-b\b|-failfast\b|\bbail["']?\s*:\s*(?:true|[1-9])`)
)

// recipe follows a command into the scripts of package.json and the Makefile,
// as far as their text says which test commands run.
func recipe(directory, command string, depth int) string {
	text := command
	if depth == 0 {
		return text
	}
	read := func(name string) string {
		body, err := boundedio.ReadRegularFile(filepath.Join(directory, name), maxSourceFile)
		if err != nil {
			return ""
		}
		return string(body)
	}
	for _, match := range packageRun.FindAllStringSubmatch(command, -1) {
		var manifest struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal([]byte(read("package.json")), &manifest) != nil {
			continue
		}
		name := match[2]
		if name == "test" && strings.HasPrefix(match[0], "bun") && !strings.Contains(match[0], "run") {
			// bun test is a runner of its own.
			continue
		}
		if name == "t" {
			name = "test"
		}
		for _, script := range []string{"pre" + name, name, "post" + name} {
			if body := manifest.Scripts[script]; body != "" {
				text += "\n" + recipe(directory, body, depth-1)
			}
		}
	}
	for _, match := range makeRun.FindAllStringSubmatch(command, -1) {
		body := read("Makefile")
		if body == "" {
			body = read("makefile")
		}
		for target := range strings.FieldsSeq(match[1]) {
			text += "\n" + recipe(directory, makeTarget(body, target), depth-1)
		}
	}
	return text
}

// makeTarget returns the lines below the rule of a target and those of the
// targets it needs.
func makeTarget(makefile, target string) string {
	return makeLines(makefile, target, 5)
}

func makeLines(makefile, target string, depth int) string {
	if depth == 0 {
		return ""
	}
	var lines []string
	inside := false
	for line := range strings.Lines(makefile) {
		if strings.HasPrefix(line, "\t") {
			if inside {
				lines = append(lines, line)
			}
			continue
		}
		names, needs, rule := strings.Cut(line, ":")
		inside = rule && !strings.HasPrefix(needs, "=") && slices.Contains(strings.Fields(names), target)
		if inside {
			for need := range strings.FieldsSeq(needs) {
				lines = append(lines, makeLines(makefile, need, depth-1))
			}
		}
	}
	return strings.Join(lines, "")
}

// hiddenFailures says why a failing test can keep others from running.
func hiddenFailures(directory, command string, script bool) string {
	text := recipe(directory, command, 3)
	if len(testRunner.FindAllString(text, -1)) > 1 {
		return "the command runs several test commands, and a failure can hide the later ones"
	}
	if script {
		for _, pattern := range []string{"vitest.config.*", "vitest.workspace.*", "vite.config.*", "jest.config.*", "package.json", "bunfig.toml"} {
			files, err := filepath.Glob(filepath.Join(directory, pattern))
			if err != nil {
				continue
			}
			for _, file := range files {
				if body, err := boundedio.ReadRegularFile(file, maxSourceFile); err == nil {
					text += "\n" + string(body)
				}
			}
		}
	} else {
		// The flag was lifted where the command itself says go test.
		text = strings.TrimPrefix(text, command) + "\n" + plainGoTest(command)
	}
	for _, found := range stopsAtFirst.FindAllString(text, -1) {
		if !strings.HasSuffix(found, "0") {
			return "the tests stop at the first failure (bail or failfast)"
		}
	}
	return ""
}

// removeBuildOutput deletes ignored build results of a JavaScript project from
// the copy of the earlier revision. They were built from the present code.
func removeBuildOutput(ctx context.Context, checkout string) error {
	ignored, err := git(ctx, checkout, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return err
	}
	for name := range strings.SplitSeq(ignored, "\x00") {
		name = strings.TrimSuffix(name, "/")
		if name == "" || strings.Contains("/"+name+"/", "/node_modules/") {
			continue
		}
		base := path.Base(name)
		if slices.Contains([]string{"dist", "build", "out", "lib", "es", "esm", "cjs", "umd", ".output", ".next", "generated"}, base) || strings.HasSuffix(base, ".tsbuildinfo") {
			if err := retention.RemoveTree(filepath.Join(checkout, filepath.FromSlash(name))); err != nil {
				return err
			}
		}
	}
	return nil
}
