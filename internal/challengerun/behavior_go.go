package challengerun

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"path"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/challenge"
)

// goFile is one parsed version of a changed file.
type goFile struct {
	path      string
	source    []byte
	set       *token.FileSet
	tree      *ast.File
	functions []*goFunction
	// names are the package-level names, methods as Type.Method.
	names map[string]bool
	// packages are the imports by the names that the file uses for them.
	packages map[string]string
}

type goFunction struct {
	key  string
	file *goFile
	node *ast.FuncDecl
}

func (one *goFunction) text() string { return one.file.text(one.node.Pos(), one.node.End()) }

// does reports whether the function can run and has something to do.
func (one *goFunction) does() bool {
	return one.node.Body != nil && len(one.node.Body.List) > 0 && one.node.Name.Name != "_"
}

func parseGo(name string, source []byte) (*goFile, error) {
	return parseGoIn(token.NewFileSet(), name, source)
}

func parseGoIn(set *token.FileSet, name string, source []byte) (*goFile, error) {
	file := &goFile{path: name, source: source, set: set, names: map[string]bool{}}
	tree, err := parser.ParseFile(file.set, name, source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	file.tree, file.packages = tree, importedPackages(tree)
	for _, declaration := range tree.Decls {
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			key := goKey(declaration)
			file.names[key] = true
			file.functions = append(file.functions, &goFunction{key: key, file: file, node: declaration})
		case *ast.GenDecl:
			for _, name := range declaredNames(declaration) {
				file.names[name] = true
			}
		}
	}
	return file, nil
}

func goKey(function *ast.FuncDecl) string {
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return function.Name.Name
	}
	kind := function.Recv.List[0].Type
	for {
		switch inner := kind.(type) {
		case *ast.StarExpr:
			kind = inner.X
		case *ast.ParenExpr:
			kind = inner.X
		case *ast.IndexExpr:
			kind = inner.X
		case *ast.IndexListExpr:
			kind = inner.X
		case *ast.Ident:
			return inner.Name + "." + function.Name.Name
		default:
			return "?." + function.Name.Name
		}
	}
}

func declaredNames(declaration *ast.GenDecl) []string {
	var names []string
	for _, spec := range declaration.Specs {
		switch spec := spec.(type) {
		case *ast.TypeSpec:
			names = append(names, spec.Name.Name)
		case *ast.ValueSpec:
			for _, name := range spec.Names {
				names = append(names, name.Name)
			}
		}
	}
	return names
}

func (file *goFile) offset(position token.Pos) int { return file.set.Position(position).Offset }

func (file *goFile) text(from, to token.Pos) string {
	return string(file.source[file.offset(from):file.offset(to)])
}

func (file *goFile) lines(from, to token.Pos) lineRange {
	return lineRange{from: file.line(from), to: file.line(to)}
}

// line is a line of the file itself. Generated code can claim other ones with //line.
func (file *goFile) line(at token.Pos) int { return file.set.PositionFor(at, false).Line }

// fixed functions run by themselves and keep their new content.
func (function *goFunction) fixed() bool {
	return function.node.Body == nil || function.node.Recv == nil && (function.key == "init" || function.key == "main" || function.key == "_")
}

// plain prints a node without comments and layout.
func (function *goFunction) plain(node ast.Node) string {
	var text bytes.Buffer
	if err := printer.Fprint(&text, token.NewFileSet(), node); err != nil {
		return function.file.text(node.Pos(), node.End())
	}
	return strings.Join(strings.Fields(text.String()), " ")
}

// goBehavior gives the changed Go files their old behavior. A key in dropped
// ("path name") has an old body that does not build: a changed function becomes
// empty then, and a removed one stays away.
func goBehavior(files []versionPair, dropped map[string]bool) (reshaped, error) {
	result := newReshaped()
	oldFiles, newFiles := map[string]*goFile{}, map[string]*goFile{}
	var order []string
	for _, pair := range files {
		order = append(order, pair.path)
		var err error
		if pair.hasOld {
			if oldFiles[pair.path], err = parseGo(pair.path, pair.old); err != nil {
				return result, err
			}
		}
		if pair.hasNew {
			if newFiles[pair.path], err = parseGo(pair.path, pair.new); err != nil {
				return result, err
			}
		}
	}
	before, after := groupGo(order, oldFiles), groupGo(order, newFiles)
	used := map[*goFunction]bool{}
	twins := oldTwins(order, newFiles, before, after)
	for _, name := range order {
		file := newFiles[name]
		if file == nil {
			continue
		}
		edits := goEdits{file: file, twins: twins[path.Dir(name)], imports: map[string]bool{}, present: map[string]bool{}}
		for _, one := range file.tree.Imports {
			edits.present[importName(one)] = true
		}
		result.inertGo(file)
		for _, function := range file.functions {
			if function.fixed() {
				continue
			}
			origin := originOf(function, before, after)
			if origin != nil {
				used[origin] = true
				edits.twin(origin, dropped)
			}
			start := function.node.Pos()
			if function.node.Doc != nil {
				start = function.node.Doc.Pos()
			}
			covered := func() { result.covered[name] = append(result.covered[name], file.lines(start, function.node.End())) }
			if origin == nil {
				covered()
				result.names = true
				result.emptied = append(result.emptied, challenge.Function{Path: name, Name: function.key})
				edits.empty(function)
				continue
			}
			sameSignature := function.plain(function.node.Type) == origin.plain(origin.node.Type)
			result.oldCovered[origin.file.path] = append(result.oldCovered[origin.file.path], origin.file.lines(origin.node.Pos(), origin.node.End()))
			covered()
			result.names = result.names || !sameSignature
			if function.plain(function.node.Body) == origin.plain(origin.node.Body) {
				continue
			}
			if dropped[name+" "+function.key] || !edits.restore(function, origin) {
				result.emptied = append(result.emptied, challenge.Function{Path: name, Name: function.key})
				edits.empty(function)
				continue
			}
			result.restored = append(result.restored, challenge.Function{Path: name, Name: function.key})
		}
		edits.bringBack(&result, oldFiles[name], used, after, dropped)
		text := edits.apply()
		if text != string(file.source) {
			result.files[name] = []byte(text)
		}
	}
	for _, name := range order {
		if file := oldFiles[name]; file != nil && newFiles[name] == nil {
			// The declarations of a removed file come back in their own file.
			empty := *file
			end := file.offset(file.tree.Name.End())
			empty.source = append(slices.Clone(file.source[:end]), '\n')
			edits := goEdits{file: &empty, twins: twins[path.Dir(name)], imports: map[string]bool{}}
			edits.bringBack(&result, file, used, after, dropped)
			if len(edits.appended) > 0 {
				result.files[name] = []byte(edits.apply())
			}
		}
	}
	for _, file := range oldFiles {
		result.inertOldGo(file)
	}
	return result, nil
}

// oldTwins names the functions whose types changed, by directory. Old bodies
// call them in the old way, so each gets a second function with its old
// signature. A method counts only if no other type has one of that name.
func oldTwins(order []string, files map[string]*goFile, before, after goPackages) map[string]map[string]string {
	twins := map[string]map[string]string{}
	for _, name := range order {
		file := files[name]
		if file == nil {
			continue
		}
		directory := path.Dir(name)
		for _, function := range file.functions {
			origin := originOf(function, before, after)
			if function.fixed() || origin == nil || function.kinds() == origin.kinds() {
				continue
			}
			bare := function.node.Name.Name
			if function.node.Recv != nil && before[directory].methods(bare) != 1 {
				continue
			}
			if twins[directory] == nil {
				twins[directory] = map[string]string{}
			}
			twins[directory][function.key] = "reconcOld" + bare
		}
	}
	return twins
}

// kinds are the types of a signature without the names.
func (function *goFunction) kinds() string {
	var text strings.Builder
	for _, list := range []*ast.FieldList{function.node.Type.Params, function.node.Type.Results} {
		for _, one := range function.file.parameters(list) {
			text.WriteString(one.kind + ",")
		}
		text.WriteString(";")
	}
	return text.String()
}

// methods counts the methods of a name.
func (group *goPackage) methods(name string) int {
	count := 0
	for key := range group.functions {
		if strings.HasSuffix(key, "."+name) {
			count++
		}
	}
	return count
}

// goPackages maps a directory to the functions and names of its changed files.
type goPackages map[string]*goPackage

type goPackage struct {
	functions map[string][]*goFunction
	names     map[string]bool
}

func groupGo(order []string, files map[string]*goFile) goPackages {
	packages := goPackages{}
	for _, name := range order {
		file := files[name]
		if file == nil {
			continue
		}
		directory := path.Dir(name)
		if packages[directory] == nil {
			packages[directory] = &goPackage{functions: map[string][]*goFunction{}, names: map[string]bool{}}
		}
		for _, function := range file.functions {
			packages[directory].functions[function.key] = append(packages[directory].functions[function.key], function)
		}
		for declared := range file.names {
			packages[directory].names[declared] = true
		}
	}
	return packages
}

// originOf finds the old version of a function: in the same file, or in another
// changed file of the package that lost it. Files for different platforms can
// hold the same function, so an ambiguous one has no origin elsewhere.
func originOf(function *goFunction, before, after goPackages) *goFunction {
	directory := path.Dir(function.file.path)
	if before[directory] == nil {
		return nil
	}
	candidates := before[directory].functions[function.key]
	for _, candidate := range candidates {
		if candidate.file.path == function.file.path && candidate.node.Body != nil {
			return candidate
		}
	}
	var elsewhere []*goFunction
	for _, candidate := range candidates {
		stays := slices.ContainsFunc(after[directory].functions[function.key], func(other *goFunction) bool { return other.file.path == candidate.file.path })
		if !stays && candidate.node.Body != nil {
			elsewhere = append(elsewhere, candidate)
		}
	}
	if len(elsewhere) == 1 {
		return elsewhere[0]
	}
	return nil
}

type goEdit struct {
	from, to int
	text     string
}

// goEdits collects the changes of one new file.
type goEdits struct {
	file *goFile
	// twins are the functions whose old signature lives on under another name.
	twins map[string]string
	// present are the names of the packages that the file imports itself.
	present  map[string]bool
	edits    []goEdit
	imports  map[string]bool
	appended []string
}

func (edits *goEdits) apply() string {
	slices.SortStableFunc(edits.edits, func(a, b goEdit) int { return b.from - a.from })
	text := string(edits.file.source)
	for _, edit := range edits.edits {
		text = text[:edit.from] + edit.text + text[edit.to:]
	}
	var imports strings.Builder
	for _, line := range slices.Sorted(maps.Keys(edits.imports)) {
		imports.WriteString("; import " + line)
	}
	at := edits.file.offset(edits.file.tree.Name.End())
	text = text[:at] + imports.String() + text[at:]
	if len(edits.appended) > 0 {
		text += "\n" + strings.Join(edits.appended, "\n") + "\n"
	}
	return text
}

// body replaces the body of a function. The new one stays where it never runs,
// so every import that it needs stays used.
func (edits *goEdits) body(function *goFunction, text string) {
	block := function.node.Body
	now := edits.file.text(block.Lbrace+1, block.Rbrace)
	edits.edits = append(edits.edits, goEdit{from: edits.file.offset(block.Lbrace), to: edits.file.offset(block.Rbrace) + 1,
		text: "{ if false {" + now + "\n}\n" + text + "\n}"})
}

// empty lets a function return zero values at once. Blank names for the results
// give them without naming their types a second time.
func (edits *goEdits) empty(function *goFunction) {
	if results := function.node.Type.Results; results != nil && len(results.List) > 0 && len(results.List[0].Names) == 0 {
		kinds := make([]string, len(results.List))
		for index, field := range results.List {
			kinds[index] = "_ " + edits.file.text(field.Type.Pos(), field.Type.End())
		}
		edits.edits = append(edits.edits, goEdit{from: edits.file.offset(results.Pos()), to: edits.file.offset(results.End()), text: "(" + strings.Join(kinds, ", ") + ")"})
	}
	edits.body(function, "return")
}

func hasLabels(block *ast.BlockStmt) bool {
	found := false
	ast.Inspect(block, func(node ast.Node) bool {
		_, label := node.(*ast.LabeledStmt)
		_, inner := node.(*ast.FuncLit)
		found = found || label
		return !inner && !found
	})
	return found
}

// parameter is one receiver, parameter or result.
type parameter struct {
	name, kind string
	variadic   bool
	node       *ast.Field
}

func (file *goFile) parameters(list *ast.FieldList) []parameter {
	if list == nil {
		return nil
	}
	var all []parameter
	for _, field := range list.List {
		one := parameter{node: field, kind: file.text(field.Type.Pos(), field.Type.End())}
		if inner, variadic := field.Type.(*ast.Ellipsis); variadic {
			one.variadic, one.kind = true, "..."+file.text(inner.Elt.Pos(), inner.Elt.End())
		}
		if len(field.Names) == 0 {
			all = append(all, one)
		}
		for _, name := range field.Names {
			one.name = name.Name
			all = append(all, one)
		}
	}
	return all
}

func names(all []parameter) []string {
	result := make([]string, len(all))
	for index, one := range all {
		result[index] = one.name
	}
	return result
}

// old is the text of an old node, with calls of the old twins.
func (edits *goEdits) old(file *goFile, node ast.Node, from, to token.Pos) string {
	if len(edits.twins) == 0 {
		return file.text(from, to)
	}
	methods := map[string]string{}
	for key, twin := range edits.twins {
		if _, name, isMethod := strings.Cut(key, "."); isMethod {
			methods[name] = twin
		}
	}
	type rename struct {
		at         token.Pos
		name, twin string
	}
	var renames []rename
	skip := map[*ast.Ident]bool{}
	ast.Inspect(node, func(one ast.Node) bool {
		switch one := one.(type) {
		case *ast.SelectorExpr:
			skip[one.Sel] = true
			if twin := methods[one.Sel.Name]; twin != "" {
				renames = append(renames, rename{one.Sel.Pos(), one.Sel.Name, twin})
			}
		case *ast.KeyValueExpr:
			if key, ok := one.Key.(*ast.Ident); ok {
				skip[key] = true
			}
		case *ast.FuncDecl:
			skip[one.Name] = true
		case *ast.Field:
			for _, name := range one.Names {
				skip[name] = true
			}
		case *ast.Ident:
			if twin := edits.twins[one.Name]; twin != "" && !skip[one] {
				renames = append(renames, rename{one.Pos(), one.Name, twin})
			}
		}
		return true
	})
	slices.SortFunc(renames, func(a, b rename) int { return int(b.at) - int(a.at) })
	text, start := file.text(from, to), file.offset(from)
	for _, one := range renames {
		if one.at < from || one.at >= to {
			continue
		}
		at := file.offset(one.at) - start
		text = text[:at] + one.twin + text[at+len(one.name):]
	}
	return text
}

// twin appends an old function under its second name if it has one.
func (edits *goEdits) twin(origin *goFunction, dropped map[string]bool) {
	node, file := origin.node, origin.file
	name := edits.twins[origin.key]
	if name == "" || dropped[edits.file.path+" "+strings.TrimSuffix(origin.key, node.Name.Name)+name] {
		return
	}
	edits.need(file, node)
	edits.appended = append(edits.appended, file.text(node.Pos(), node.Name.Pos())+name+edits.old(file, node, node.Name.End(), node.End()))
}

// restore gives a function its old body. A changed signature is bridged where
// the types say how; ok is false where they do not.
func (edits *goEdits) restore(function, origin *goFunction) bool {
	old, fresh := origin.node, function.node
	oldText := edits.old(origin.file, old, old.Body.Lbrace+1, old.Body.Rbrace)
	oldIn, newIn := origin.file.parameters(old.Type.Params), function.file.parameters(fresh.Type.Params)
	oldOut, newOut := origin.file.parameters(old.Type.Results), function.file.parameters(fresh.Type.Results)
	oldSelf, newSelf := origin.file.parameters(old.Recv), function.file.parameters(fresh.Recv)
	edits.need(origin.file, old)
	direct := slices.Equal(names(oldIn), names(newIn)) && slices.Equal(names(oldOut), names(newOut)) && slices.Equal(names(oldSelf), names(newSelf))
	if direct {
		if hasLabels(old.Body) && hasLabels(fresh.Body) {
			// Labels belong to the whole function, so the new body goes.
			edits.edits = append(edits.edits, goEdit{from: edits.file.offset(fresh.Body.Lbrace), to: edits.file.offset(fresh.Body.Rbrace) + 1, text: "{" + oldText + "}"})
			return true
		}
		edits.body(function, oldText)
		return true
	}
	return edits.bridge(function, oldText, oldSelf, oldIn, oldOut, newSelf, newIn, newOut)
}

// bridge calls the old function with those new parameters that fit it.
func (edits *goEdits) bridge(function *goFunction, oldText string, oldSelf, oldIn, oldOut, newSelf, newIn, newOut []parameter) bool {
	named := append(slices.Clone(newSelf), newIn...)
	edits.nameParameters(function, named)
	var arguments, inputs []string
	declare := func(one parameter) {
		name := one.name
		if name == "" {
			name = "_"
		}
		inputs = append(inputs, name+" "+one.kind)
	}
	if len(oldSelf) == 1 && len(newSelf) == 1 {
		self := named[0].name
		switch oldPointer, newPointer := strings.HasPrefix(oldSelf[0].kind, "*"), strings.HasPrefix(newSelf[0].kind, "*"); {
		case oldPointer && !newPointer:
			self = "&" + self
		case !oldPointer && newPointer:
			self = "*" + self
		}
		declare(oldSelf[0])
		arguments = append(arguments, self)
	}
	offset := len(newSelf)
	taken := make([]bool, len(newIn))
	for _, one := range oldIn {
		found := -1
		for index, candidate := range newIn {
			if !taken[index] && candidate.kind == one.kind && (found < 0 || candidate.name == one.name && newIn[found].name != one.name) {
				found = index
			}
		}
		declare(one)
		switch {
		case found >= 0:
			taken[found] = true
			argument := named[offset+found].name
			if one.variadic {
				argument += "..."
			}
			arguments = append(arguments, argument)
		case !one.variadic:
			return false
		}
	}
	results := make([]string, len(oldOut))
	for index, one := range oldOut {
		results[index] = strings.TrimSpace(one.name + " " + one.kind)
	}
	call := "func(" + strings.Join(inputs, ", ") + ") (" + strings.Join(results, ", ") + ") {" + oldText + "}(" + strings.Join(arguments, ", ") + ")"
	same := len(oldOut) == len(newOut)
	for index := range oldOut {
		same = same && oldOut[index].kind == newOut[index].kind
	}
	switch {
	case same && len(oldOut) > 0:
		call = "return " + call
	case !same:
		call = combineResults(call, oldOut, newOut)
	}
	edits.body(function, call)
	return true
}

func combineResults(call string, oldOut, newOut []parameter) string {
	var text strings.Builder
	given := make([]string, len(oldOut))
	for index := range oldOut {
		given[index] = fmt.Sprintf("reconcOld%d", index)
	}
	if len(given) > 0 {
		text.WriteString(strings.Join(given, ", ") + " := ")
	}
	text.WriteString(call + "\n")
	taken := make([]bool, len(oldOut))
	values := make([]string, len(newOut))
	for index, one := range newOut {
		values[index] = fmt.Sprintf("reconcNew%d", index)
		text.WriteString("var " + values[index] + " " + one.kind + "\n")
		for from := range oldOut {
			if !taken[from] && oldOut[from].kind == one.kind {
				taken[from], values[index] = true, given[from]
				text.WriteString("_ = " + fmt.Sprintf("reconcNew%d", index) + "\n")
				break
			}
		}
	}
	for index := range given {
		text.WriteString("_ = " + given[index] + "\n")
	}
	text.WriteString("return " + strings.Join(values, ", "))
	return text.String()
}

// nameParameters gives unnamed parameters of the new signature a name.
func (edits *goEdits) nameParameters(function *goFunction, all []parameter) {
	for index := range all {
		if all[index].name != "" && all[index].name != "_" {
			continue
		}
		name, field := fmt.Sprintf("reconcIn%d", index), all[index].node
		if all[index].name == "" {
			at := edits.file.offset(field.Type.Pos())
			edits.edits = append(edits.edits, goEdit{from: at, to: at, text: name + " "})
			all[index].name = name
			continue
		}
		for _, blank := range field.Names {
			if at := edits.file.offset(blank.Pos()); blank.Name == "_" && !slices.ContainsFunc(edits.edits, func(edit goEdit) bool { return edit.from == at }) {
				edits.edits = append(edits.edits, goEdit{from: at, to: at + 1, text: name})
				all[index].name = name
				break
			}
		}
	}
}

// need adds the imports of the old file that a node uses and the new file lacks.
func (edits *goEdits) need(origin *goFile, node ast.Node) {
	packages := map[string]bool{}
	ast.Inspect(node, func(one ast.Node) bool {
		if selector, ok := one.(*ast.SelectorExpr); ok {
			if name, ok := selector.X.(*ast.Ident); ok {
				packages[name.Name] = true
			}
		}
		return true
	})
	for _, one := range origin.tree.Imports {
		name := importName(one)
		if name == "_" || name == "." || !packages[name] || edits.present[name] {
			continue
		}
		edits.imports[name+" "+one.Path.Value] = true
	}
}

// importName is the name a file uses for a package. Without the package itself
// it follows the usual rules for paths.
func importName(one *ast.ImportSpec) string {
	if one.Name != nil {
		return one.Name.Name
	}
	full := strings.Trim(one.Path.Value, "\"`")
	name := path.Base(full)
	if len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" && strings.Contains(full, "/") {
		name = path.Base(path.Dir(full))
	}
	if before, version, found := strings.Cut(name, ".v"); found && strings.Trim(version, "0123456789") == "" {
		name = before
	}
	name = strings.TrimSuffix(strings.TrimPrefix(name, "go-"), "-go")
	return strings.ReplaceAll(name, "-", "_")
}

// bringBack appends the declarations that the change removed: old bodies and
// old tests can use them.
func (edits *goEdits) bringBack(result *reshaped, old *goFile, used map[*goFunction]bool, after goPackages, dropped map[string]bool) {
	if old == nil {
		return
	}
	present := map[string]bool{}
	if group := after[path.Dir(old.path)]; group != nil {
		present = group.names
	}
	for _, function := range old.functions {
		if used[function] || function.fixed() || present[function.key] || dropped[old.path+" "+function.key] {
			continue
		}
		result.oldCovered[old.path] = append(result.oldCovered[old.path], old.lines(function.node.Pos(), function.node.End()))
		result.restored = append(result.restored, challenge.Function{Path: old.path, Name: function.key})
		edits.need(old, function.node)
		edits.appended = append(edits.appended, edits.old(old, function.node, function.node.Pos(), function.node.End()))
	}
	for _, declaration := range old.tree.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok == token.IMPORT {
			continue
		}
		declared := declaredNames(general)
		gone := len(declared) > 0 && !slices.ContainsFunc(declared, func(name string) bool { return name == "_" || present[name] })
		text := edits.old(old, general, general.Pos(), general.End())
		if !gone || dropped[old.path+" "+declared[0]] || general.Doc != nil && strings.Contains(old.text(general.Doc.Pos(), general.Doc.End()), "//go:") {
			continue
		}
		result.oldCovered[old.path] = append(result.oldCovered[old.path], old.lines(general.Pos(), general.End()))
		edits.need(old, general)
		edits.appended = append(edits.appended, text)
	}
}

// inertGo marks lines that no test can notice alone: the package clause and the
// imports.
func (result *reshaped) inertGo(file *goFile) {
	result.inert[file.path] = append(result.inert[file.path], goInert(file)...)
}

func (result *reshaped) inertOldGo(file *goFile) {
	result.oldInert[file.path] = append(result.oldInert[file.path], goInert(file)...)
}

func goInert(file *goFile) []lineRange {
	ranges := []lineRange{file.lines(file.tree.Package, file.tree.Name.End())}
	for _, declaration := range file.tree.Decls {
		if general, ok := declaration.(*ast.GenDecl); ok && general.Tok == token.IMPORT {
			ranges = append(ranges, file.lines(general.Pos(), general.End()))
		}
	}
	return ranges
}

// goDeclarationAt names the declaration of a reshaped file that holds a line.
func goDeclarationAt(name string, source []byte, line int) string {
	file, err := parseGo(name, source)
	if err != nil {
		return ""
	}
	for _, declaration := range file.tree.Decls {
		if at := file.lines(declaration.Pos(), declaration.End()); line < at.from || line > at.to {
			continue
		}
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			return goKey(declaration)
		case *ast.GenDecl:
			if declared := declaredNames(declaration); len(declared) > 0 {
				return declared[0]
			}
		}
	}
	return ""
}

// changedGoTests names the tests of a file that are new or do something else. With
// moves a test that only went to another file is unchanged, and one that means
// another package by a name is changed.
func changedGoTests(pair goPair, moves *goMoves) []string {
	if pair.new == nil {
		return nil
	}
	plain := func(function *goFunction) string {
		return function.plain(function.node.Type) + function.plain(function.node.Body)
	}
	before := map[string]*goFunction{}
	if pair.old != nil {
		for _, function := range pair.old.functions {
			before[function.key] = function
		}
	}
	var changed []string
	for _, function := range pair.new.functions {
		// A suite runs its methods as subtests with their names.
		name := function.node.Name.Name
		rest, isTest := strings.CutPrefix(name, "Test")
		isTest = isTest && (rest == "" || strings.ToLower(rest[:1]) != rest[:1] || rest[0] == '_' || rest[0] >= '0' && rest[0] <= '9')
		if !isTest || name == "TestMain" || moves != nil && moves.pieces[goPlace{pair.path, function.key, false}] {
			continue
		}
		if old := before[function.key]; old == nil || plain(old) != plain(function) || moves != nil && !moves.samePackages(pair.old, pair.new, function.node) {
			changed = append(changed, function.key)
		}
	}
	return changed
}
