package challengerun

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"reconc.dev/reconc/internal/boundedio"
)

var (
	//go:embed entry.py
	pythonEntry string
	//go:embed reconc_entry.py
	pythonNote string
)

// runningPage is the size of the page that names the running test to every
// Python process, as reconc_entry.py expects it.
const runningPage = 1 << 16

func (o *observation) markPython(ctx context.Context, space *workspace, v *versions, marker string, replacements map[string][]byte) error {
	files, err := v.pairs("python")
	if err != nil || len(files) == 0 {
		return err
	}
	head := "marker = " + strconv.Quote(marker) + "\n"
	if err := errors.Join(
		os.WriteFile(filepath.Join(space.home, "reconc_entry.py"), []byte(head+pythonNote), 0o600),
		os.WriteFile(filepath.Join(space.home, "running"), make([]byte, runningPage), 0o600),
	); err != nil {
		return err
	}
	result, usable, err := space.helper(ctx, space.pythonInterpreter()+" -I", "entry.py", head+pythonEntry, files)
	if err != nil || !usable {
		return err
	}
	for path, body := range result.files {
		replacements[path] = body
	}
	for _, fn := range result.emptied {
		o.unmeasured = append(o.unmeasured, fn.Path+": deleted "+fn.Name)
	}
	o.count += len(result.restored)
	o.unmeasured = append(o.unmeasured, result.unmeasured...)
	return nil
}

const entryImports = `; import MARKos "os"; import MARKrt "runtime"; import MARKsync "sync"`

// entryHelper notes who enters a changed function, and lets it go on. The test is
// the function that the testing package runs on this stack. A goroutine has none:
// who started it need not be who waits for it. Neither has a process that go
// test did not start. Equal stacks are noted once.
const entryHelper = `

var MARKdirectory, _ = MARKos.Getwd()
var MARKseen, MARKnoted MARKsync.Map

type MARKstack struct { label string; sum uint64 }

func MARK(label string) {
	var places [256]uintptr
	count := MARKrt.Callers(2, places[:])
	stack := MARKstack{label, 14695981039346656037}
	for _, place := range places[:count] { stack.sum = (stack.sum ^ uint64(place)) * 1099511628211 }
	if _, seen := MARKseen.LoadOrStore(stack, true); seen { return }
	test, started := "", false
	for _, argument := range MARKos.Args { started = started || argument == "-test.paniconexit0" }
	if started {
		before := MARKrt.Frame{}
		for frames, more := MARKrt.CallersFrames(places[:count]), true; more; {
			var frame MARKrt.Frame
			frame, more = frames.Next()
			if frame.Function == "testing.tRunner" { test = before.Function + "\t" + before.File }
			before = frame
		}
	}
	if _, noted := MARKnoted.LoadOrStore(label+"\n"+test, true); noted { return }
	if mark, err := MARKos.CreateTemp(PLACE, NAME); err != nil {
		MARKos.Exit(87)
	} else if _, err := mark.WriteString(label + "\n" + MARKdirectory + "\n" + MARKos.Args[0] + "\n" + test); err != nil {
		MARKos.Exit(87)
	} else {
		_ = mark.Close()
	}
}
`

// goTests knows the tests of a directory. reused ones are named elsewhere as
// well, for example as the function of a subtest, so they do not say which test runs.
type goTests struct{ real, reused map[string]bool }

func readGoTests(directory string) goTests {
	found := goTests{map[string]bool{}, map[string]bool{}}
	names, err := filepath.Glob(filepath.Join(directory, "*_test.go"))
	if err != nil {
		return found
	}
	for _, name := range names {
		body, err := boundedio.ReadRegularFile(name, maxSourceFile)
		if err != nil {
			continue
		}
		tree, err := parser.ParseFile(token.NewFileSet(), name, body, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		heads := map[*ast.Ident]bool{}
		for _, one := range tree.Decls {
			function, ok := one.(*ast.FuncDecl)
			if !ok {
				continue
			}
			heads[function.Name] = true
			if function.Recv == nil && function.Type.Params.NumFields() == 1 && testName(function.Name.Name) {
				found.real[function.Name.Name] = true
			}
		}
		ast.Inspect(tree, func(node ast.Node) bool {
			if name, ok := node.(*ast.Ident); ok && !heads[name] && strings.HasPrefix(name.Name, "Test") {
				found.reused[name.Name] = true
			}
			return true
		})
	}
	return found
}

// testName reports whether go test runs a function of this name by itself. Another
// one that the testing package runs is the function of a subtest, and it does not
// say of which test.
func testName(name string) bool {
	for _, prefix := range []string{"Test", "Fuzz"} {
		if rest, found := strings.CutPrefix(name, prefix); found {
			first, _ := utf8.DecodeRuneInString(rest)
			return rest == "" || !unicode.IsLower(first)
		}
	}
	return false
}

// goTest names the test of a mark, or nothing where that is not sure.
func (space *workspace) goTest(mark string) string {
	function, file, found := strings.Cut(mark, "\t")
	if !found || !strings.HasSuffix(file, "_test.go") {
		return ""
	}
	_, name, _ := strings.Cut(function[strings.LastIndexByte(function, '/')+1:], ".")
	if end := strings.IndexAny(name, ".["); end >= 0 {
		name = name[:end]
	}
	directory := filepath.Dir(file)
	tests, known := space.goTests[directory]
	if !known {
		tests = readGoTests(directory)
		if space.goTests == nil {
			space.goTests = map[string]goTests{}
		}
		space.goTests[directory] = tests
	}
	if !tests.real[name] || tests.reused[name] {
		return ""
	}
	return name
}

// instrument only rewrites private versions. A mark records entry even when the
// runner discards the output of a process.
func (o *observation) instrument(ctx context.Context, space *workspace, v *versions, marker string, script bool) error {
	replacements := make(map[string][]byte)
	if usesPytest(space.command) {
		if err := o.markPython(ctx, space, v, marker, replacements); err != nil {
			return err
		}
	} else if script {
		if err := o.markScript(ctx, space, v, marker, replacements); err != nil {
			return err
		}
	} else {
		files, err := v.pairs("go")
		if err != nil {
			return err
		}
		moved, arrived := deletedFunctions(files), addedFunctions(files)
		for _, pair := range files {
			if strings.HasSuffix(pair.path, "_test.go") {
				continue
			}
			if err := o.markGo(pair, moved, arrived, marker, replacements); err != nil {
				o.unmeasured = append(o.unmeasured, pair.path+": cannot parse")
			}
		}
	}
	for _, path := range v.paths {
		if _, ok := replacements[path]; !ok {
			o.unmeasured = append(o.unmeasured, path)
		}
	}
	slices.Sort(o.unmeasured)
	v.reshape(replacements)
	return v.put(func(path string) content {
		if _, ok := replacements[path]; ok {
			return content{version: behaviorVersion, round: v.round}
		}
		return content{}
	})
}

// deletedFunctions holds the functions of files that are gone. A moved file
// keeps its functions, and moving alone changes nothing that a test can enter.
func deletedFunctions(files []versionPair) map[string]string {
	return functionsOf(files, func(pair versionPair) ([]byte, bool) { return pair.old, pair.hasOld && !pair.hasNew })
}

// addedFunctions holds the functions of new files.
func addedFunctions(files []versionPair) map[string]string {
	return functionsOf(files, func(pair versionPair) ([]byte, bool) { return pair.new, pair.hasNew && !pair.hasOld })
}

func functionsOf(files []versionPair, pick func(versionPair) ([]byte, bool)) map[string]string {
	found := make(map[string]string)
	for _, pair := range files {
		body, wanted := pick(pair)
		if !wanted {
			continue
		}
		file, err := parseGo(pair.path, body)
		if err != nil {
			continue
		}
		for _, fn := range file.functions {
			found[file.tree.Name.Name+"."+fn.key] = file.text(fn.node.Pos(), fn.node.End())
		}
	}
	return found
}

func (o *observation) markGo(pair versionPair, moved, arrived map[string]string, marker string, replacements map[string][]byte) error {
	old := map[string]string{}
	declarations := map[string]string{}
	record := func(file *goFile, previous bool) {
		observe := func(name, text string, line int) {
			if previous {
				declarations[name] = text
				return
			}
			if declarations[name] != text {
				o.unmeasured = append(o.unmeasured, fmt.Sprintf("%s:%d %s", pair.path, line, name))
			}
			delete(declarations, name)
		}
		for _, decl := range file.tree.Decls {
			if d, ok := decl.(*ast.GenDecl); ok {
				for _, name := range declaredNames(d) {
					observe(name, file.text(d.Pos(), d.End()), file.set.Position(d.Pos()).Line)
				}
			}
		}
		for _, group := range file.tree.Comments {
			for _, comment := range group.List {
				for _, prefix := range []string{"//go:build ", "// +build ", "//go:embed "} {
					if strings.HasPrefix(comment.Text, prefix) {
						observe(strings.TrimSpace(prefix), comment.Text, file.set.Position(comment.Pos()).Line)
					}
				}
			}
		}
	}
	if pair.hasOld {
		before, err := parseGo(pair.path, pair.old)
		if err != nil {
			return err
		}
		record(before, true)
		seen := map[string]int{}
		for _, fn := range before.functions {
			text := before.text(fn.node.Pos(), fn.node.End())
			if !pair.hasNew && arrived[before.tree.Name.Name+"."+fn.key] == text {
				// It only moved to another file.
				continue
			}
			old[numbered(fn.key, seen)] = text
		}
	}
	if pair.hasNew {
		file, err := parseGo(pair.path, pair.new)
		if err != nil {
			return err
		}
		body := string(pair.new)
		mark := fmt.Sprintf("reconcEntry%x", sha256.Sum256([]byte(pair.path)))[:27]
		changed := false
		seen := map[string]int{}
		keys := make([]string, len(file.functions))
		for i, fn := range file.functions {
			keys[i] = numbered(fn.key, seen)
		}
		for i, fn := range slices.Backward(file.functions) {
			prior, known := old[keys[i]]
			delete(old, keys[i])
			if !known && !pair.hasOld {
				prior = moved[file.tree.Name.Name+"."+fn.key]
			}
			if fn.node.Body == nil || prior == file.text(fn.node.Pos(), fn.node.End()) {
				continue
			}
			location := fmt.Sprintf("%s %s:%d", fn.key, pair.path, file.set.Position(fn.node.Pos()).Line)
			code := " " + mark + "(" + strconv.Quote(location) + "); "
			at := file.offset(fn.node.Body.Lbrace) + 1
			body = body[:at] + code + body[at:]
			o.count++
			changed = true
		}
		record(file, false)
		if changed {
			at := file.offset(file.tree.Name.End())
			body = body[:at] + strings.ReplaceAll(entryImports, "MARK", mark) + body[at:] +
				strings.NewReplacer("MARK", mark, "PLACE", strconv.Quote(filepath.Dir(marker)), "NAME", strconv.Quote(filepath.Base(marker)+"-*")).Replace(entryHelper)
			replacements[pair.path] = []byte(body)
		}
	}
	for name := range old {
		o.unmeasured = append(o.unmeasured, pair.path+": deleted "+name)
	}
	for name := range declarations {
		o.unmeasured = append(o.unmeasured, pair.path+": deleted "+name)
	}
	return nil
}

// numbered tells several functions of one name apart, such as init.
func numbered(key string, seen map[string]int) string {
	seen[key]++
	if seen[key] == 1 {
		return key
	}
	return fmt.Sprintf("%s#%d", key, seen[key])
}
