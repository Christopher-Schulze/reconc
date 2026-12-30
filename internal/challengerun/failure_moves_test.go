//go:build !windows

package challengerun

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/testresult"
)

// What only went to another file of the package is unchanged. The same text is not
// enough where it means something else, such as behind another import. Only what needs a
// real run is here; the tests below tell moved pieces apart without one.
func TestMovedGoCode(t *testing.T) {
	const head = "package v\n\nimport \"testing\"\n\n"
	const other = "package v\n\nfunc Other() int { return 1 }\n"
	const shop = "package v\n\nimport \"strings\"\n\nconst Base = 3\n\ntype Shop struct{ Name string }\n\nfunc (s Shop) Title() string { return strings.ToUpper(s.Name) }\n\nfunc Load() int { return Base }\n"
	const render = "package v\n\nimport (\n\t\"strings\"\n\t\"text/template\"\n)\n\nvar _ error = (*T)(nil)\n\nvar _ interface{ Error() string } = (*T)(nil)\n\ntype T struct{}\n\nfunc (*T) Error() string { return \"\" }\n\nfunc Render(s string) string {\n\tvar b strings.Builder\n\t_ = template.Must(template.New(\"a\").Parse(\"{{.}}\")).Execute(&b, s)\n\treturn b.String()\n}\n"
	const old = head + "func TestOld(t *testing.T) {\n\tif Load() == 3 && (Shop{\"a\"}).Title() == \"A\" {\n\t\tt.Fatal(\"old\")\n\t}\n}\n"
	const rendered = head + "func TestOld(t *testing.T) {\n\tif Render(\"ab\") != \"abc\" {\n\t\tt.Fatal(\"old\")\n\t}\n}\n"
	changed := strings.Replace(other, "1", "2", 1)
	for _, tc := range []struct {
		name        string
		base, edit  files
		want        wantRow
		unmeasured  string
		clearAnswer bool
	}{
		{"to a new file, the old one stays", files{"v.go": shop + other[len("package v\n"):], "v_test.go": old}, files{"v.go": changed, "shop.go": shop},
			wantRow{"", "no entry seen in 1 changed functions", testresult.Same}, "shop.go", true},
		{"another import for the same name", files{"v.go": render, "o.go": other, "v_test.go": rendered}, files{"v.go": strings.Replace(render, "text/template", "html/template", 1), "o.go": changed},
			wantRow{"", "entered Render v.go", testresult.Same}, "", false},
		{"an import that follows its package", files{"shop/shop.go": "package shop\n\nfunc Price() int { return 3 }\n", "v.go": "package v\n\nimport \"v/shop\"\n\nfunc Load() int { return shop.Price() }\n", "o.go": other, "v_test.go": head + "func TestOld(t *testing.T) { t.Fatal(\"old\", Load()) }\n"},
			files{"shop/shop.go": deleted, "internal/shop/shop.go": "package shop\n\nfunc Price() int { return 3 }\n", "v.go": "package v\n\nimport \"v/internal/shop\"\n\nfunc Load() int { return shop.Price() }\n", "o.go": changed},
			wantRow{"", "no entry seen in 1 changed functions", testresult.Same}, "internal/shop/shop.go\nshop/shop.go\nv.go", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.base["go.mod"] = goModule
			p := newProject(t, "go test ./...", tc.base)
			p.write(tc.edit)
			report := p.compare(t, "go test ./...")
			expectRows(t, report, tc.clearAnswer, "", map[string]wantRow{"TestOld": tc.want})
			if got := strings.Join(report.Unmeasured, "\n"); got != tc.unmeasured {
				t.Errorf("not measured:\n%s\nwant:\n%s", got, tc.unmeasured)
			}
		})
	}
}

func TestImportsFollowMovedPackages(t *testing.T) {
	pair := func(name string, old, now string) versionPair {
		return versionPair{path: name, old: []byte(old), new: []byte(now), hasOld: old != "", hasNew: now != ""}
	}
	parsed, broken := goPairs([]versionPair{pair("mod/shop/a.go", "package shop\n", ""), pair("mod/internal/shop/a.go", "", "package shop\n"), pair("mod/x/b.go", "package x\n", ""), pair("mod/y/b.go", "", "package y\n")})
	if len(broken) > 0 {
		t.Fatal(broken)
	}
	moves := movesOf(parsed)
	for _, tc := range []struct {
		old, now string
		want     bool
	}{
		{"example.test/m/shop", "example.test/m/internal/shop", true},
		{"example.test/m/shop", "example.test/n/internal/shop", false},
		{"example.test/m/shop", "example.test/m/other/shop", false},
		{"example.test/m/x", "example.test/m/y", false},
		{"text/template", "html/template", false},
	} {
		if got := moves.samePackage(tc.old, tc.now); got != tc.want {
			t.Errorf("%s -> %s: %t", tc.old, tc.now, got)
		}
	}
}

// A handoff is refused for a changed test. Its text alone does not tell that.
func TestChangedGoTests(t *testing.T) {
	const head = "package v\n\nimport (\n\t\"testing\"\n\t\"text/template\"\n)\n\n"
	const one, two = "func TestOne(t *testing.T) { template.New(\"a\") }\n", "func TestTwo(t *testing.T) { t.Fatal() }\n"
	for _, tc := range []struct {
		name     string
		old, now files
		want     []string
	}{
		{"nothing but a comment", files{"a_test.go": head + one}, files{"a_test.go": head + "// new\n" + one}, nil},
		{"moved to another file", files{"a_test.go": head + one + two}, files{"a_test.go": head + one, "b_test.go": "package v\n\nimport \"testing\"\n\n" + two}, nil},
		{"moved and changed", files{"a_test.go": head + one + two}, files{"a_test.go": head + one, "b_test.go": "package v\n\nimport \"testing\"\n\n" + strings.Replace(two, "t.Fatal()", "t.Skip()", 1)}, []string{"TestTwo"}},
		{"another package by the same name", files{"a_test.go": head + one + two}, files{"a_test.go": strings.Replace(head, "text/template", "html/template", 1) + one + two}, []string{"TestOne"}},
		{"a helper that became a test", files{"a.go": "package v\n\nimport \"testing\"\n\n" + two}, files{"a_test.go": "package v\n\nimport \"testing\"\n\n" + two}, []string{"TestTwo"}},
	} {
		var pairs []versionPair
		for _, name := range []string{"a.go", "a_test.go", "b_test.go"} {
			old, hasOld := tc.old[name]
			now, hasNew := tc.now[name]
			if hasOld || hasNew {
				pairs = append(pairs, versionPair{path: name, old: []byte(old), new: []byte(now), hasOld: hasOld, hasNew: hasNew})
			}
		}
		parsed, broken := goPairs(pairs)
		if len(broken) > 0 {
			t.Fatal(tc.name, broken)
		}
		moves := movesOf(parsed)
		var changed []string
		for _, pair := range parsed {
			if strings.HasSuffix(pair.path, "_test.go") {
				changed = append(changed, changedGoTests(pair, &moves)...)
			}
		}
		if !slices.Equal(changed, tc.want) {
			t.Errorf("%s: changed %q, want %q", tc.name, changed, tc.want)
		}
	}
}

// Names alone do not move code: every place that lost it has to agree.
func TestMovedGoPieces(t *testing.T) {
	const load = "\nfunc Load() int { return 1 }\n"
	const pkg = "package v\n"
	for _, tc := range []struct {
		name     string
		old, now files
		moved    []string
	}{
		{"two directories with one package name", files{"a/m.go": "package main\n" + load, "b/m.go": "package main\n" + strings.Replace(load, "1", "2", 1)},
			files{"a/m.go": "package main\n", "b/m.go": "package main\n", "a/f.go": "package main\n" + load}, []string{"a/f.go Load", "a/m.go Load"}},
		{"a copy", files{"a.go": pkg + load}, files{"a.go": pkg + load, "b/a.go": pkg + load}, nil},
		{"to another directory with its file", files{"a/v.go": pkg + load + "\nconst One = 1\n"}, files{"b/w.go": pkg + load + "\nconst One = 1\n"}, []string{"a/v.go Load", "b/w.go Load"}},
		{"to another directory alone", files{"a/v.go": pkg + load}, files{"a/v.go": pkg, "b/w.go": pkg + load}, nil},
		{"to another package", files{"v.go": pkg + load}, files{"w.go": "package w\n" + load}, nil},
		{"to a file that existed", files{"v.go": pkg + "\nconst One = 1\n" + load, "o.go": pkg}, files{"v.go": pkg + "\nconst One = 1\n", "o.go": pkg + load}, []string{"o.go Load", "v.go Load"}},
		{"with another text", files{"v.go": pkg + load}, files{"w.go": pkg + strings.Replace(load, "return 1", "return +1", 1)}, nil},
		{"to a file with another import", files{"v.go": pkg + "\nimport \"text/template\"\n\nvar Page = template.New(\"a\")\n" + load},
			files{"w.go": pkg + "\nimport \"html/template\"\n\nvar Page = template.New(\"a\")\n" + load}, []string{"v.go Load", "w.go Load"}},
		{"two different versions", files{"a_linux.go": pkg + load, "a_darwin.go": pkg + strings.Replace(load, "1", "2", 1)}, files{"a.go": pkg + load}, nil},
		{"from a file that this system does not build", files{"s_plan9.go": pkg + load}, files{"s.go": pkg + load}, nil},
		{"behind another condition", files{"a.go": "//go:build ignore\n\n" + pkg + load}, files{"b.go": pkg + load}, nil},
		{"a declaration and its directive", files{"a.go": pkg + "\nimport _ \"embed\"\n\n//go:embed a.txt\nvar Text string\n\nconst (\n\tOne = iota\n\tTwo\n)\n"},
			files{"b.go": pkg + "\nimport _ \"embed\"\n\n//go:embed a.txt\nvar Text string\n\nconst (\n\tOne = iota\n\tTwo\n)\n"},
			[]string{"a.go //go:embed a.txt", "a.go One", "a.go Text", "a.go Two", "a.go import _ \"embed\"", "b.go //go:embed a.txt", "b.go One", "b.go Text", "b.go Two", "b.go import _ \"embed\""}},
	} {
		var pairs []versionPair
		for _, name := range slices.Compact(slices.Sorted(func(yield func(string) bool) {
			for _, side := range []files{tc.old, tc.now} {
				for name := range side {
					if !yield(name) {
						return
					}
				}
			}
		})) {
			old, hasOld := tc.old[name]
			now, hasNew := tc.now[name]
			pairs = append(pairs, versionPair{path: name, old: []byte(old), new: []byte(now), hasOld: hasOld, hasNew: hasNew})
		}
		parsed, broken := goPairs(pairs)
		if len(broken) > 0 {
			t.Fatal(broken)
		}
		var moved []string
		for place := range movesOf(parsed).pieces {
			moved = append(moved, place.path+" "+place.key)
		}
		slices.Sort(moved)
		if !slices.Equal(moved, tc.moved) {
			t.Errorf("%s: moved %q, want %q", tc.name, moved, tc.moved)
		}
	}
}

// A name stands for another package after a change of the imports, unless something in
// the function itself has that name.
func TestOnlyUsedImportsChangeAFunction(t *testing.T) {
	const body = "\n\nfunc Load(path []int) int { return cap(path) }\n\nfunc Page() any { return template.New(\"a\") }\n"
	parsed, broken := goPairs([]versionPair{{path: "v.go", hasOld: true, hasNew: true,
		old: []byte("package v\n\nimport \"text/template\"" + body), new: []byte("package v\n\nimport (\n\t\"html/template\"\n\t\"path\"\n)\n\nvar _ = path.Base" + body)}})
	if len(broken) > 0 {
		t.Fatal(broken)
	}
	moves, same := movesOf(parsed), map[string]bool{}
	for _, before := range parsed[0].old.pieces() {
		for _, after := range parsed[0].new.pieces() {
			if before.key == after.key && before.function != nil {
				same[before.key] = moves.same(parsed[0].old, before, parsed[0].new, after)
			}
		}
	}
	if len(same) != 2 || !same["Load"] || same["Page"] {
		t.Fatalf("unchanged functions: %v", same)
	}
}

// A renamed module keeps its functions and statements.
func TestRenamedModuleListsNothing(t *testing.T) {
	check := func(t *testing.T, p *project, command, old, name string) {
		t.Helper()
		p.sh("git mv " + old + " " + name)
		p.sh("sed -i.bak 's/return 1/return 2/' other.* && rm -f other.*.bak")
		report := p.compare(t, command)
		if want := []string{old, name}; !slices.Equal(report.Unmeasured, want) {
			t.Errorf("not measured: %q, want %q", report.Unmeasured, want)
		}
		if !report.Clear() {
			t.Errorf("%+v", report)
		}
	}
	t.Run("python", func(t *testing.T) {
		t.Parallel()
		command := pytestCommand(t)
		check(t, newProject(t, command, files{"shop.py": "import os\n\nBASE = 3\n\nclass Shop:\n    kind = 1\n\n    def title(self):\n        return os.name\n\ndef load():\n    return BASE\n", "other.py": "def other():\n    return 1\n",
			"test_a.py": "import importlib\nimport pathlib\n\nmod = importlib.import_module('shop' if pathlib.Path('shop.py').exists() else 'store')\n\ndef test_old():\n    assert mod.load() == 4\n"}), command, "shop.py", "store.py")
	})
	t.Run("vitest", func(t *testing.T) {
		t.Parallel()
		packages := os.Getenv("RECONC_TEST_SCRIPT_RUNNERS")
		if packages == "" {
			t.Skip("RECONC_TEST_SCRIPT_RUNNERS names no node_modules")
		}
		const command = "node_modules/.bin/vitest run"
		p := newProject(t, command, files{"package.json": "{\"private\":true,\"type\":\"module\"}\n", ".gitignore": "node_modules\n", "other.js": "export function other() { return 1 }\n",
			"shop.js":   "import path from 'node:path'\n\nexport const BASE = 3\n\nexport class Shop { title() { return path.sep } }\n\nexport function load() { return BASE }\n",
			"a.test.js": "import { existsSync } from 'node:fs'\nimport { test, expect } from 'vitest'\nconst mod = await import(existsSync('shop.js') ? './shop.js' : './store.js')\ntest('old', () => { expect(mod.load()).toBe(4) })\n"})
		if err := os.Symlink(packages, filepath.Join(p.root, "node_modules")); err != nil {
			t.Fatal(err)
		}
		check(t, p, command, "shop.js", "store.js")
	})
}
