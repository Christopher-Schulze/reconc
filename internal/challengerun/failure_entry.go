package challengerun

import (
	"context"
	_ "embed"
	"fmt"
	"go/ast"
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
func (o *observation) instrument(ctx context.Context, space *workspace, v *versions, marker string) error {
	replacements := make(map[string][]byte)
	if strings.Contains(space.command, "pytest") || strings.Contains(space.command, "py.test") {
		if err := o.markPython(ctx, space, v, marker, replacements); err != nil {
			return err
		}
	} else {
		files, err := v.pairs("go")
		if err != nil {
			return err
		}
		for _, pair := range files {
			if strings.HasSuffix(pair.path, "_test.go") {
				continue
			}
			if err := o.markGo(pair, marker, replacements); err != nil {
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

func (o *observation) markGo(pair versionPair, marker string, replacements map[string][]byte) error {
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
		for _, fn := range before.functions {
			old[fn.key] = before.text(fn.node.Pos(), fn.node.End())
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
			if spec.Path.Value == `"os"` {
				alias = "os"
				if spec.Name != nil {
					alias = spec.Name.Name
				}
				addImport = false
			}
		}
		changed := false
		for _, fn := range slices.Backward(file.functions) {
			prior := old[fn.key]
			delete(old, fn.key)
			if fn.node.Body == nil || prior == file.text(fn.node.Pos(), fn.node.End()) {
				continue
			}
			location := fmt.Sprintf("%s %s:%d", fn.key, pair.path, file.set.Position(fn.node.Pos()).Line)
			code := fmt.Sprintf(" if err := %s.WriteFile(%q, []byte(%s), 0600); err != nil { %s.Exit(87) }; %s.Exit(86); ", alias, marker, strconv.Quote(location), alias, alias)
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
