package challengerun

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
)

// goPair is one changed Go file before and after its change. A side is nil where
// the file does not exist.
type goPair struct {
	path     string
	old, new *goFile
}

// goPairs parses both versions of every file. A version that no parser reads is
// missing then, and broken names its file.
func goPairs(files []versionPair) (pairs []goPair, broken []string) {
	for _, file := range files {
		pair := goPair{path: file.path}
		var before, after error
		if file.hasOld {
			pair.old, before = parseGo(file.path, file.old)
		}
		if file.hasNew {
			pair.new, after = parseGo(file.path, file.new)
		}
		if before != nil || after != nil {
			broken = append(broken, file.path)
		}
		pairs = append(pairs, pair)
	}
	return pairs, broken
}

// goPiece is what a file says about one name: a function, a declaration, an import
// that has an effect of its own, or a directive.
type goPiece struct {
	// key tells several pieces with one name apart, such as init.
	key, name, text string
	node            ast.Node
	// function is nil for everything else.
	function *goFunction
}

// goDirectives are the comments that decide what a program holds.
var goDirectives = []string{"//go:build ", "// +build ", "//go:embed "}

func (file *goFile) pieces() []goPiece {
	if file == nil {
		return nil
	}
	var found []goPiece
	seen := map[string]int{}
	for _, function := range file.functions {
		if function.key != "_" {
			found = append(found, goPiece{numbered(function.key, seen), function.key, function.text(), function.node, function})
		}
	}
	silent := file.nameless()
	for _, declaration := range file.tree.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok {
			continue
		}
		text := file.text(general.Pos(), general.End())
		for _, name := range declaredNames(general) {
			key := name
			if name == "_" {
				if line := file.line(general.Pos()); slices.ContainsFunc(silent, func(one lineRange) bool { return one.from <= line && line <= one.to }) {
					continue
				}
				key += " " + text
			}
			found = append(found, goPiece{key: key, name: name, text: text, node: general})
		}
		for _, spec := range general.Specs {
			// Such an import runs its package, opens it to the file, or holds C.
			if one, ok := spec.(*ast.ImportSpec); ok && (one.Path.Value == `"C"` || one.Name != nil && (one.Name.Name == "_" || one.Name.Name == ".")) {
				name := "import " + file.text(one.Pos(), one.End())
				found = append(found, goPiece{key: name, name: name, text: general.Doc.Text(), node: one})
			}
		}
	}
	for _, group := range file.tree.Comments {
		for _, comment := range group.List {
			for _, prefix := range goDirectives {
				if strings.HasPrefix(comment.Text, prefix) {
					found = append(found, goPiece{key: comment.Text, name: strings.TrimSpace(prefix), text: comment.Text, node: comment})
				}
			}
		}
	}
	return found
}

// goPlace is one piece of one version of a file.
type goPlace struct {
	path, key string
	old       bool
}

// goMoves is what a change only put elsewhere.
type goMoves struct {
	pieces map[goPlace]bool
	// directories are packages that went to another directory, as the parts of the
	// old and the new path that differ.
	directories [][2]string
}

// movesOf finds the pieces that only went to another file. In the same directory
// everything keeps its meaning there, and a whole file takes its functions along to
// another one. Every place that lost such a piece has to agree.
func movesOf(pairs []goPair) goMoves {
	type lost struct {
		pair  goPair
		piece goPiece
	}
	moves := goMoves{pieces: map[goPlace]bool{}, directories: movedDirectories(pairs)}
	left := map[string][]lost{}
	missing := func(from, in *goFile, found func(goPiece)) {
		known := map[string]bool{}
		for _, piece := range in.pieces() {
			known[piece.key] = true
		}
		for _, piece := range from.pieces() {
			if !known[piece.key] {
				found(piece)
			}
		}
	}
	name := func(file *goFile, piece goPiece) string {
		return fmt.Sprintf("%t %s.%s", strings.HasSuffix(file.path, "_test.go"), file.tree.Name.Name, piece.key)
	}
	for _, pair := range pairs {
		missing(pair.old, pair.new, func(piece goPiece) {
			place := name(pair.old, piece)
			left[place] = append(left[place], lost{pair, piece})
		})
	}
	for _, pair := range pairs {
		missing(pair.new, pair.old, func(piece goPiece) {
			candidates := left[name(pair.new, piece)]
			near := slices.DeleteFunc(slices.Clone(candidates), func(one lost) bool { return path.Dir(one.pair.path) != path.Dir(pair.path) })
			if len(near) == 0 && piece.function != nil && pair.old == nil {
				near = slices.DeleteFunc(slices.Clone(candidates), func(one lost) bool { return one.pair.new != nil })
			}
			if len(near) == 0 || slices.ContainsFunc(near, func(one lost) bool {
				return !moves.same(one.pair.old, one.piece, pair.new, piece) || !builtAlike(one.pair.old, pair.new)
			}) {
				return
			}
			moves.pieces[goPlace{pair.path, piece.key, false}] = true
			for _, one := range near {
				moves.pieces[goPlace{one.pair.path, one.piece.key, true}] = true
			}
		})
	}
	return moves
}

// movedDirectories finds the packages of which a file went to another directory
// under its own name.
func movedDirectories(pairs []goPair) [][2]string {
	var found [][2]string
	name := func(file *goFile) string { return path.Base(file.path) + " " + file.tree.Name.Name }
	arrived := map[string][]string{}
	for _, pair := range pairs {
		if pair.new != nil && pair.old == nil {
			arrived[name(pair.new)] = append(arrived[name(pair.new)], path.Dir(pair.path))
		}
	}
	for _, pair := range pairs {
		if pair.old == nil || pair.new != nil {
			continue
		}
		for _, to := range arrived[name(pair.old)] {
			from := path.Dir(pair.path)
			for {
				head, rest, below := strings.Cut(from, "/")
				other, tail, alsoBelow := strings.Cut(to, "/")
				if head != other || !below || !alsoBelow {
					break
				}
				from, to = rest, tail
			}
			if from != to && !slices.Contains(found, [2]string{from, to}) {
				found = append(found, [2]string{from, to})
			}
		}
	}
	return found
}

// same reports whether two pieces have the same text and mean the same packages by
// the names in it.
func (moves goMoves) same(before *goFile, old goPiece, after *goFile, present goPiece) bool {
	return old.text == present.text && moves.samePackages(before, after, present.node)
}

// samePackages reports whether the names of packages in a node stand for the same
// packages in both files. A name that only one of them imports is a variable there.
func (moves goMoves) samePackages(before, after *goFile, node ast.Node) bool {
	same := true
	ast.Inspect(node, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			if name, ok := selector.X.(*ast.Ident); ok {
				old, present := before.packages[name.Name], after.packages[name.Name]
				same = same && (old == present || old == "" || present == "" || moves.samePackage(old, present))
			}
		}
		return same
	})
	return same
}

// samePackage reports whether an import only follows its package to its new place.
func (moves goMoves) samePackage(old, present string) bool {
	return slices.ContainsFunc(moves.directories, func(one [2]string) bool {
		root, from := strings.CutSuffix(old, "/"+one[0])
		other, to := strings.CutSuffix(present, "/"+one[1])
		return from && to && root == other
	})
}

var packageVersion = lazyregexp.New(`^v\d+$|\.v\d+$`)

// packageName is the name of an import without one of its own: the last part of the
// path without a version and the usual marks of a repository.
func packageName(imported string) string {
	name := path.Base(imported)
	if packageVersion.MatchString(name) {
		if name = packageVersion.ReplaceAllString(name, ""); name == "" {
			name = path.Base(path.Dir(imported))
		}
	}
	return strings.TrimSuffix(strings.TrimPrefix(name, "go-"), "-go")
}

// importedPackages holds the path of every package by its name in the file.
func importedPackages(tree *ast.File) map[string]string {
	found := map[string]string{}
	for _, one := range tree.Imports {
		imported, err := strconv.Unquote(one.Path.Value)
		if err != nil {
			continue
		}
		name := packageName(imported)
		if one.Name != nil {
			name = one.Name.Name
		}
		found[name] = imported
	}
	return found
}

// builtAlike reports whether go compiles both files here, or neither, for the same
// written reason.
func builtAlike(before, after *goFile) bool {
	return before.condition() == after.condition() && before.built() == after.built()
}

func (file *goFile) condition() string {
	for _, group := range file.tree.Comments {
		for _, comment := range group.List {
			if comment.Pos() < file.tree.Package && strings.HasPrefix(comment.Text, "//go:build ") {
				return comment.Text
			}
		}
	}
	return ""
}

func (file *goFile) built() bool {
	context := build.Default
	context.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(file.source)), nil }
	match, err := context.MatchFile(path.Dir(file.path), path.Base(file.path))
	return err == nil && match
}

// markGo puts a mark at the start of every function whose behavior the change can
// have changed, and lists what no mark can observe.
func (o *observation) markGo(pair goPair, moves goMoves, marker string, replacements map[string][]byte) {
	old := map[string]goPiece{}
	for _, piece := range pair.old.pieces() {
		old[piece.key] = piece
	}
	var changed []*goFunction
	for _, piece := range pair.new.pieces() {
		before, known := old[piece.key]
		delete(old, piece.key)
		if known && moves.same(pair.old, before, pair.new, piece) || moves.pieces[goPlace{pair.path, piece.key, false}] {
			continue
		}
		if piece.function == nil {
			o.unmeasured = append(o.unmeasured, pair.path+":"+strconv.Itoa(pair.new.set.Position(piece.node.Pos()).Line)+" "+piece.name)
		} else if piece.function.node.Body != nil {
			changed = append(changed, piece.function)
		}
	}
	for key, piece := range old {
		if !moves.pieces[goPlace{pair.path, key, true}] {
			o.unmeasured = append(o.unmeasured, pair.path+": deleted "+piece.name)
		}
	}
	if len(changed) == 0 {
		return
	}
	body, mark := string(pair.new.source), markName(pair.path)
	slices.SortFunc(changed, func(a, b *goFunction) int { return int(b.node.Pos() - a.node.Pos()) })
	for _, function := range changed {
		location := function.key + " " + pair.path + ":" + strconv.Itoa(pair.new.set.Position(function.node.Pos()).Line)
		at := pair.new.offset(function.node.Body.Lbrace) + 1
		body = body[:at] + " " + mark + "(" + strconv.Quote(location) + "); " + body[at:]
		o.count++
	}
	replacements[pair.path] = []byte(withEntryHelper(body, pair.new.offset(pair.new.tree.Name.End()), mark, marker))
}

// numbered tells several functions of one name apart, such as init.
func numbered(key string, seen map[string]int) string {
	seen[key]++
	if seen[key] == 1 {
		return key
	}
	return key + "#" + strconv.Itoa(seen[key])
}
