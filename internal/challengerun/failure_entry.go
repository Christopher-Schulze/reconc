package challengerun

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"go/ast"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

//go:embed entry.py
var pythonEntry string

func (o *observation) markPython(ctx context.Context, space *workspace, v *versions, marker string, replacements map[string][]byte) error {
	files, err := v.pairs("python")
	if err != nil || len(files) == 0 {
		return err
	}
	script := "marker = " + strconv.Quote(marker) + "\n" + pythonEntry
	result, usable, err := space.helper(ctx, space.pythonInterpreter()+" -I", "entry.py", script, files)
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

// instrument only rewrites private versions. A file records entry even when
// the runner would swallow the stop or discard process output.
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
		moved := deletedFunctions(files)
		for _, pair := range files {
			if strings.HasSuffix(pair.path, "_test.go") {
				continue
			}
			if err := o.markGo(pair, moved, marker, replacements); err != nil {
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
	found := make(map[string]string)
	for _, pair := range files {
		if pair.hasNew || !pair.hasOld {
			continue
		}
		file, err := parseGo(pair.path, pair.old)
		if err != nil {
			continue
		}
		for _, fn := range file.functions {
			found[file.tree.Name.Name+"."+fn.key] = file.text(fn.node.Pos(), fn.node.End())
		}
	}
	return found
}

func (o *observation) markGo(pair versionPair, moved map[string]string, marker string, replacements map[string][]byte) error {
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
			old[numbered(fn.key, seen)] = before.text(fn.node.Pos(), fn.node.End())
		}
	}
	if pair.hasNew {
		file, err := parseGo(pair.path, pair.new)
		if err != nil {
			return err
		}
		body := string(pair.new)
		alias := "reconcEntryOS"
		addImport := true
		for _, spec := range file.tree.Imports {
			if spec.Path.Value == `"os"` && (spec.Name == nil || spec.Name.Name != "_" && spec.Name.Name != ".") {
				alias = "os"
				if spec.Name != nil {
					alias = spec.Name.Name
				}
				addImport = false
			}
		}
		changed := false
		seen := map[string]int{}
		keys := make([]string, len(file.functions))
		for i, fn := range file.functions {
			keys[i] = numbered(fn.key, seen)
		}
		directory := fmt.Sprintf("reconcEntryDirectory%x", sha256.Sum256([]byte(pair.path)))[:36]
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
			code := fmt.Sprintf(" if mark, err := %s.CreateTemp(%q, %q); err != nil { %s.Exit(87) } else if _, err := mark.WriteString(%s + %s + \"\\n\" + %s.Args[0]); err != nil { %s.Exit(87) }; %s.Exit(86); ",
				alias, filepath.Dir(marker), filepath.Base(marker)+"-*", alias, strconv.Quote(location+"\n"), directory, alias, alias, alias)
			at := file.offset(fn.node.Body.Lbrace) + 1
			body = body[:at] + code + body[at:]
			o.count++
			changed = true
		}
		record(file, false)
		if changed {
			if addImport {
				at := file.offset(file.tree.Name.End())
				body = body[:at] + "\nimport " + alias + " \"os\"\n" + body[at:]
			}
			// The directory at the start names the package of the test process.
			body += fmt.Sprintf("\nvar %s, _ = %s.Getwd()\n", directory, alias)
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
