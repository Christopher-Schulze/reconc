package challengerun

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/lazyregexp"
)

//go:embed entry.cjs
var scriptEntry string

// lostScriptMark is what a program prints that cannot write its marks.
const lostScriptMark = "reconc: an entry into a changed function could not be recorded"

// lostMark looks for the text on a line of its own. An excerpt of a marked file
// can hold it as well.
func lostMark(output string) bool {
	for line := range strings.Lines(output) {
		if strings.TrimSpace(line) == lostScriptMark {
			return true
		}
	}
	return false
}

// scriptMark is one entry into a changed function. Vitest and Jest say which
// test runs. The test is empty for other runners and for an entry that serves
// every test of the file, an empty file means every file.
type scriptMark struct {
	Label string `json:"label"`
	File  string `json:"file"`
	Test  string `json:"test"`
	// Stack comes with a second mark for an entry during a test when the runner
	// is not on the stack. The places in the project then say who began it.
	Stack string `json:"stack"`
}

const recorderText = `
;function __reconcBind(){try{return Reflect.get(globalThis,"Function")(BODY)()}catch{Reflect.get(globalThis,"console").error(LOST);return()=>{}}}` +
	`var __reconcMark=__reconcBind();function __reconcEnter(label=""){(__reconcMark=__reconcMark||__reconcBind())(globalThis,label)}
`

// scriptRecorder is what a changed file gets at its end: the function that the
// marks call. The recorder is bound while the module loads, before a test can
// put a mock in place of what it needs. Reflect keeps the text free of types
// that a compiler could reject.
func scriptRecorder(body string) (string, error) {
	quoted, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	return strings.NewReplacer("BODY", string(quoted), "LOST", strconv.Quote(lostScriptMark)).Replace(recorderText), nil
}

func (space *workspace) readScriptMarks(marker string) ([]scriptMark, error) {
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
			mark.Test, mark.Stack = "", ""
		}
		if mark.Stack != "" && space.beganInTest(mark.Stack) {
			continue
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
	for _, mark := range o.marks {
		if mark.File != "" && !namesFile(file, filepath.ToSlash(mark.File)) {
			continue
		}
		switch {
		case mark.Test == "":
			other = mark.Label
		case plainScriptName(mark.Test) == plainScriptName(test) && !slices.Contains(entries, mark.Label):
			entries = append(entries, mark.Label)
		}
	}
	slices.Sort(entries)
	return entries, other
}

// plainScriptName is what stays the same in every form of a name: Jest joins the
// parts with blanks, and an output shows one line without colors.
func plainScriptName(name string) string {
	name, _, _ = strings.Cut(name, "\n")
	name = scriptColor.ReplaceAllString(name, "")
	return strings.Join(strings.FieldsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || r == '>' || r == '›' }), " ")
}

var scriptColor = lazyregexp.New("\x1b\\[[0-9;?]*[ -/]*[@-~]")

// namesFile compares the file of a report with a full path. Vitest and Jest put
// the name of a project before it.
func namesFile(reported, full string) bool {
	for {
		for _, above := range []string{"./", "../"} {
			for strings.HasPrefix(reported, above) {
				reported = reported[len(above):]
			}
		}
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

func (space *workspace) scriptHelper(ctx context.Context, files []versionPair) (reshaped, bool, error) {
	from := filepath.Join(space.directory, filepath.FromSlash(path.Dir(files[0].path)))
	return space.helper(ctx, "RECONC_ENTRY_MARKS=1 RECONC_RESOLVE_FROM="+quoteArgument(from)+" node", "behavior.cjs", scriptBehavior, files)
}

func (o *observation) markScript(ctx context.Context, space *workspace, v *versions, marker string, replacements map[string][]byte) error {
	files, err := v.pairs("script")
	if err != nil || len(files) == 0 {
		return err
	}
	result, usable, err := space.scriptHelper(ctx, files)
	if err != nil || !usable {
		return err
	}
	body := strings.NewReplacer("PLACE", strconv.Quote(marker), "LOST", strconv.Quote(lostScriptMark)).Replace(scriptEntry)
	recorder, err := scriptRecorder(body)
	if err != nil {
		return err
	}
	for name, text := range result.files {
		replacements[name] = append(text, recorder...)
	}
	// Every program of the run binds what a mark needs before a test can start.
	preload := marker + ".cjs"
	if err := os.WriteFile(preload, []byte("(() => {\n"+body+"})();\n"), 0o600); err != nil {
		return err
	}
	space.environment = extend(space.environment, "NODE_OPTIONS", "--require "+strconv.Quote(preload))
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
	shape, usable, err := space.scriptHelper(ctx, files)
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
