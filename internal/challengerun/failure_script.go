package challengerun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
)

// plainScriptOutput asks for the full text report. Some runners shorten it
// for an agent, and Vitest repeats every failure for GitHub.
func plainScriptOutput(env []string) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains([]string{"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "AGENT", "AI_AGENT", "REPL_ID", "GITHUB_ACTIONS", "FORCE_COLOR"}, name)
	})
	return setVariable(env, "NO_COLOR", "1")
}

// scriptMark is one entry into a changed function. Vitest and Jest say which
// test runs, other runners leave the test empty.
type scriptMark struct {
	Label string `json:"label"`
	File  string `json:"file"`
	Test  string `json:"test"`
}

func readScriptMarks(marker string) ([]scriptMark, error) {
	data, err := boundedio.ReadRegularFile(marker, maxLabelOutput)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var marks []scriptMark
	for line := range strings.Lines(string(data)) {
		var mark scriptMark
		if err := json.Unmarshal([]byte(line), &mark); err != nil {
			return nil, err
		}
		if mark.File != "" && concurrent(mark.File) {
			// The runner names the test that started last.
			mark.Test = ""
		}
		marks = append(marks, mark)
	}
	return marks, nil
}

// concurrent reports whether tests of a file can run at the same time.
func concurrent(file string) bool {
	body, err := boundedio.ReadRegularFile(file, maxSourceFile)
	return err != nil || strings.Contains(string(body), "concurrent")
}

// scriptEntries returns the changed functions that one test entered, and one
// that was entered without a known test.
func (o observation) scriptEntries(id string) (entries []string, other string) {
	file, test, _ := strings.Cut(id, "::")
	// Jest joins the names with blanks.
	plain := func(name string) string { return strings.ReplaceAll(name, " > ", " ") }
	for _, mark := range o.marks {
		if mark.File != "" && !namesFile(file, filepath.ToSlash(mark.File)) {
			continue
		}
		switch {
		case mark.Test == "":
			other = mark.Label
		case plain(mark.Test) == plain(test) && !slices.Contains(entries, mark.Label):
			entries = append(entries, mark.Label)
		}
	}
	slices.Sort(entries)
	return entries, other
}

// namesFile compares the file of a report with a full path. Vitest and Jest put
// the name of a project before it.
func namesFile(reported, full string) bool {
	for {
		if full == reported || strings.HasSuffix(full, "/"+reported) {
			return true
		}
		_, rest, found := strings.Cut(reported, " ")
		if !found {
			return false
		}
		reported = rest
	}
}

func (space *workspace) scriptHelper(ctx context.Context, files []versionPair, marker string) (reshaped, bool, error) {
	from := filepath.Join(space.directory, filepath.FromSlash(path.Dir(files[0].path)))
	return space.helper(ctx, "RECONC_RESOLVE_FROM="+quoteArgument(from)+" RECONC_ENTRY_MARKER="+quoteArgument(marker)+" node", "behavior.cjs", scriptBehavior, files)
}

func (o *observation) markScript(ctx context.Context, space *workspace, v *versions, marker string, replacements map[string][]byte) error {
	files, err := v.pairs("script")
	if err != nil || len(files) == 0 {
		return err
	}
	result, usable, err := space.scriptHelper(ctx, files, marker)
	if err != nil || !usable {
		return err
	}
	for name, body := range result.files {
		replacements[name] = body
	}
	for _, fn := range result.emptied {
		o.unmeasured = append(o.unmeasured, fn.Path+": deleted "+fn.Name)
	}
	o.count += len(result.restored)
	o.unmeasured = append(o.unmeasured, result.unmeasured...)
	return nil
}

// checkScriptTests marks the failing tests whose own text changed. Without the
// parser every test of a changed file counts as changed.
func (c *comparison) checkScriptTests(ctx context.Context, space *workspace, versions *versions) error {
	files, err := versions.pairs("script")
	if err != nil || len(files) == 0 {
		return err
	}
	shape, usable, err := space.scriptHelper(ctx, files, "unused")
	if err != nil {
		return err
	}
	for i := range c.report.Tests {
		row := &c.report.Tests[i]
		file, test, _ := strings.Cut(row.ID, "::")
		for _, pair := range files {
			if !namesFile(file, "/"+pair.path) {
				continue
			}
			changed := shape.tests[pair.path]
			if !usable || !pair.hasOld || slices.Contains(changed, "*") || slices.Contains(changed, test) {
				row.edited = true
			}
		}
	}
	return nil
}
