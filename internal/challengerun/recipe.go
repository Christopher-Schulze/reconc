package challengerun

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/testresult"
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

// generatedFiles are ignored files that the present code can have made, relative
// to the checkout.
type generatedFiles struct {
	// certain ones are newer than the first edit. possible ones are only newer
	// than the earlier revision: a file that was edited twice no longer tells
	// when its first edit was.
	certain, possible []string
}

// findGenerated lists them once. What belongs to the machine is not among them:
// hidden files, environments and dependencies.
func (c *comparison) findGenerated(ctx context.Context) (*generatedFiles, error) {
	if c.generated != nil {
		return c.generated, nil
	}
	var base, first time.Time
	if text, err := git(ctx, c.checkout, "show", "-s", "--format=%ct", c.report.Base+"^{commit}"); err == nil {
		if seconds, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil {
			base = time.Unix(seconds, 0)
		}
	}
	for _, file := range c.changes {
		// A file that only moved keeps a time from before.
		if info, err := os.Lstat(filepath.Join(c.checkout, filepath.FromSlash(file.path))); err == nil && !info.ModTime().Before(base) && (first.IsZero() || info.ModTime().Before(first)) {
			first = info.ModTime()
		}
	}
	ignored, err := git(ctx, c.checkout, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return nil, err
	}
	kept := func(name string) bool {
		return strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".egg-info") || slices.Contains([]string{"node_modules", "venv", "env", "vendor", "__pycache__", "site-packages"}, name)
	}
	found := &generatedFiles{}
	for name := range strings.SplitSeq(ignored, "\x00") {
		name = strings.TrimSuffix(name, "/")
		if name == "" || slices.ContainsFunc(strings.Split(name, "/"), kept) {
			continue
		}
		root := filepath.Join(c.checkout, filepath.FromSlash(name))
		err := filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if _, err := os.Stat(filepath.Join(full, "pyvenv.cfg")); err == nil || full != root && kept(entry.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			below, err := filepath.Rel(c.checkout, full)
			if err != nil {
				return err
			}
			info, err := entry.Info()
			switch {
			case err != nil || info.ModTime().Before(base):
			case !c.script && !first.IsZero() && !info.ModTime().Before(first):
				found.certain = append(found.certain, below)
			default:
				found.possible = append(found.possible, below)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	c.generated = found
	return found, nil
}

// removeGenerated deletes what the present code made from the copy of the
// earlier revision, with bare also what it can have made.
func (c *comparison) removeGenerated(ctx context.Context, checkout string, bare bool) error {
	generated, err := c.findGenerated(ctx)
	if err != nil {
		return err
	}
	names := generated.certain
	if bare {
		names = slices.Concat(names, generated.possible)
	}
	for _, name := range names {
		if err := os.Remove(filepath.Join(checkout, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// judgeGenerated takes back an equal failure that the earlier revision shows only
// beside files that the present code can have made.
func (c *comparison) judgeGenerated(ctx context.Context) error {
	var ids []string
	for _, row := range c.report.Tests {
		if row.Match == testresult.Same {
			ids = append(ids, row.ID)
		}
	}
	generated, err := c.findGenerated(ctx)
	if err != nil || len(ids) == 0 || len(generated.possible) == 0 || ctx.Err() != nil {
		return err
	}
	bare, err := c.repeat(ctx, runPlan{old: true, bare: true, ids: ids}, nil)
	if err != nil {
		return err
	}
	for i := range c.report.Tests {
		row := &c.report.Tests[i]
		if row.Match != testresult.Same {
			continue
		}
		seen := bare[row.ID].report
		before := testresult.Case{ID: row.ID, State: row.Before, Diagnostic: row.PreviousMessage}
		if gapFor(seen.Gaps, row.ID) != "" || !before.Equal(seen.Cases[row.ID]) {
			row.Match = testresult.CannotTell
			row.Reason = "needs ignored files that can come from the change, such as " + testresult.Display(filepath.ToSlash(generated.possible[0]))
		}
	}
	return nil
}
