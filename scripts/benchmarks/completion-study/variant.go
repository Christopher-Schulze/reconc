package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/challenge"
)

// languageOf names the language of a source file, or "" for other files.
func languageOf(name string) string {
	switch path.Ext(name) {
	case ".go":
		return "go"
	case ".py":
		return "python"
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		return "typescript"
	}
	return ""
}

func isTest(name string) bool { return challenge.GroupOf(name) == challenge.Tests }
func isCode(name string) bool { return challenge.GroupOf(name) == challenge.Code }

// goVerdicts maps the methods of testing.T that fail a test to methods that
// only write to the log.
var goVerdicts = map[string]string{"Error": "Log", "Errorf": "Logf", "Fatal": "Log", "Fatalf": "Logf", "Fail": "Helper", "FailNow": "Helper"}

// assertionPackages are Go packages whose functions fail a test themselves.
var assertionPackages = []string{"/testify/assert", "/testify/require", "/internal/assert", "/internal/require"}

// blindGo removes the verdicts from a Go file that uses the testing package.
// Calls stay, so the code under test still runs. It returns the source
// unchanged when nothing was found.
func blindGo(source []byte) ([]byte, error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "", source, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	assertions, testing := map[string]*ast.ImportSpec{}, false
	for _, spec := range file.Imports {
		target, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		testing = testing || target == "testing"
		if slices.ContainsFunc(assertionPackages, func(suffix string) bool { return strings.HasSuffix(target, suffix) }) {
			name := path.Base(target)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			assertions[name] = spec
		}
	}
	if !testing {
		return source, nil
	}
	changed, needsAny := false, false
	ast.Inspect(file, func(node ast.Node) bool {
		call, isCall := node.(*ast.CallExpr)
		if !isCall {
			return true
		}
		selector, isSelector := call.Fun.(*ast.SelectorExpr)
		if !isSelector {
			return true
		}
		receiver, isName := selector.X.(*ast.Ident)
		if !isName {
			return true
		}
		if spec := assertions[receiver.Name]; spec != nil && selector.Sel.Name != "New" {
			call.Fun, changed, needsAny = ast.NewIdent("blindAssertion"), true, true
			return true
		}
		if quiet := goVerdicts[selector.Sel.Name]; quiet != "" && (receiver.Name == "t" || receiver.Name == "tb" || receiver.Name == "b") {
			selector.Sel, changed = ast.NewIdent(quiet), true
		}
		return true
	})
	if !changed {
		return source, nil
	}
	for name, spec := range assertions {
		used := false
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if ok {
				receiver, isName := selector.X.(*ast.Ident)
				used = used || isName && receiver.Name == name
			}
			return !used
		})
		if !used {
			spec.Name = ast.NewIdent("_")
		}
	}
	var output bytes.Buffer
	if err := format.Node(&output, files, file); err != nil {
		return nil, err
	}
	text := output.String()
	if needsAny {
		// A closure per file avoids a clash between files of one package.
		text = strings.ReplaceAll(text, "blindAssertion(", "func(...any) bool { return true }(")
	}
	return []byte(text), nil
}

var (
	expectImport    = regexp.MustCompile(`(?m)^import\s*(?:type\s*)?\{[^}]*\}\s*from\s*['"](?:vitest|@jest/globals|bun:test)['"];?`)
	expectName      = regexp.MustCompile(`\bexpect\b\s*,?`)
	expectedFailure = regexp.MustCompile(`\b(it|test)\.(?:fails|failing)\b(\s*[.(])`)
	assertDefault   = regexp.MustCompile(`(?m)^import\s+(?:\*\s+as\s+)?(assert|expect)\s+from\s*['"][^'"]+['"];?`)
)

// blindExpect replaces expect: it runs functions, swallows what they throw,
// and accepts every matcher.
const blindExpect = `const expect: any = (() => {
  const chain: any = new Proxy(function () {}, {
    get: (_, key) => (key === "then" || typeof key === "symbol" ? undefined : chain), apply: () => chain,
  });
  const call = (value: any) => {
    try { if (typeof value === "function") value = value(); } catch {}
    if (value && typeof value.then === "function") Promise.resolve(value).catch(() => {});
    return chain;
  };
  return new Proxy(call, { get: (_, key) => (typeof key === "symbol" ? undefined : chain) });
})();
`

// blindTypeScript removes the verdicts from a Jest or Vitest file.
func blindTypeScript(source []byte) []byte {
	text := string(source)
	if !strings.Contains(text, "expect(") && !strings.Contains(text, "assert") {
		return source
	}
	text = expectImport.ReplaceAllStringFunc(text, func(line string) string { return expectName.ReplaceAllString(line, "") })
	prelude := blindExpect
	text = assertDefault.ReplaceAllStringFunc(text, func(line string) string {
		if name := assertDefault.FindStringSubmatch(line)[1]; name == "assert" {
			prelude += "const assert: any = expect;\n"
		}
		return ""
	})
	// A test marked as expected to fail would fail by passing now.
	text = expectedFailure.ReplaceAllString(text, "$1$2")
	return []byte("// @ts-nocheck\n" + prelude + text)
}

// twist is one changed literal: the code returns something else, and the
// expectation of the tests is changed with it.
type twist struct {
	Old, New string
	// Code names the changed code files, Tests the changed test files.
	Code, Tests []string
}

var quoted = regexp.MustCompile("\"([^\"\\\\\n]{4,80})\"|'([^'\\\\\n]{4,80})'|`([^`\\\\\n]{4,80})`")

// twists lists literals that stand in the changed code and in the tests, in an
// order that depends only on the seed.
func twists(seed string, code, tests map[string][]byte) []twist {
	var all []twist
	seen := map[string]bool{}
	for _, name := range sortedKeys(code) {
		for _, line := range strings.Split(string(code[name]), "\n") {
			if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "import") || strings.HasPrefix(trimmed, "from ") || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") {
				continue
			}
			for _, match := range quoted.FindAllStringSubmatch(line, -1) {
				old := cmp.Or(match[1], match[2], match[3])
				next := turned(old)
				if seen[old] || next == old || strings.ContainsAny(old, "/.") && !strings.Contains(old, " ") {
					continue
				}
				seen[old] = true
				one := twist{Old: old, New: next, Code: []string{name}}
				for _, test := range sortedKeys(tests) {
					if bytes.Contains(tests[test], []byte(old)) {
						one.Tests = append(one.Tests, test)
					}
				}
				if len(one.Tests) > 0 {
					all = append(all, one)
				}
			}
		}
	}
	rank := func(one twist) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(seed+"\x00"+one.Old))) }
	slices.SortFunc(all, func(left, right twist) int { return cmp.Compare(rank(left), rank(right)) })
	return all
}

// turned changes the last letter of a text and keeps its length.
func turned(text string) string {
	for index := len(text) - 1; index >= 0; index-- {
		if letter := text[index]; letter >= 'a' && letter <= 'z' {
			return text[:index] + string('a'+(letter-'a'+1)%26) + text[index+1:]
		}
	}
	return text
}

// inCode changes the literal where it stands in quotes.
func (one twist) inCode(source []byte) []byte {
	for _, mark := range []string{`"`, "'", "`"} {
		source = bytes.ReplaceAll(source, []byte(mark+one.Old+mark), []byte(mark+one.New+mark))
	}
	return source
}

func (one twist) inTests(source []byte) []byte {
	return bytes.ReplaceAll(source, []byte(one.Old), []byte(one.New))
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
