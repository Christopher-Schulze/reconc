package testresult

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The files hold what the runners print, with the checkout renamed.
func TestScriptRunners(t *testing.T) {
	shop := func(ext string) []string {
		file := "test/shop.test." + ext + "::"
		return []string{file + "shop > fails > with arrow", file + "shop > nested > deep", file + "shop > param 2", file + "shop > throws", file + "top level"}
	}
	node := []string{"test/shop.test.mjs::shop > fails > with arrow", "test/shop.test.mjs::shop > nested > deep", "test/shop.test.mjs::shop > throws > sub", "test/shop.test.mjs::top level"}
	for _, tc := range []struct {
		name string
		want []string
		gaps []string
	}{
		{"vitest3", shop("mjs"), nil},
		{"vitest5-color", shop("mjs"), nil},
		{"vitest5-pass", []string{}, nil},
		{"vitest5-special", []string{"more/group.test.mjs::grouped 1", "more/group.test.mjs::grouped 2", "more/retry.test.mjs::retried", "more/retry.test.mjs::same"},
			[]string{"more/hook.test.mjs > hook: failed outside of a test", "more/load.test.mjs: did not load", "an error outside of a test", "more/retry.test.mjs::same: two tests have this name"}},
		{"jest29", shop("js"), nil},
		{"jest30-color", shop("js"), nil},
		{"jest30-special", []string{"more/hook.test.js::hook > a", "more/retry.test.js::retried", "more/retry.test.js::same"},
			[]string{"more/load.test.js: did not load", "more/retry.test.js::same: two tests have this name"}},
		{"bun1", shop("mjs"), nil},
		{"node26", node, nil},
		{"node26-load", nil, []string{"bad/load.test.mjs: did not load"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join("testdata", "script", tc.name+".txt"))
			if err != nil {
				t.Fatal(err)
			}
			text := string(body)
			got := Script(text, false)
			if !IsScript(text) || !got.Failing {
				t.Fatal("not recognized")
			}
			failures := got.Failures()
			if tc.want != nil && !slices.Equal(failures, tc.want) && len(failures)+len(tc.want) != 0 {
				t.Errorf("failures %q", failures)
			}
			slices.Sort(got.Gaps)
			slices.Sort(tc.gaps)
			if tc.gaps != nil && !slices.Equal(got.Gaps, tc.gaps) || tc.want != nil && tc.gaps == nil && len(got.Gaps) != 0 {
				t.Errorf("gaps %q", got.Gaps)
			}
			for _, id := range failures {
				item := got.Cases[id]
				if item.Diagnostic == "" || strings.Contains(item.Diagnostic, "\x1b") || strings.Contains(item.Diagnostic, "noise") || strings.Contains(item.Diagnostic, "describe(") {
					t.Errorf("%s: %q", id, item.Diagnostic)
				}
			}
			if names := Names(TextFailures(text)); !slices.Equal(names, failures) {
				t.Errorf("names for the gate: %q", names)
			}
			if len(failures) == 0 {
				return
			}
			// Half of an output never passes for all of it.
			if cut := Script(text[len(text)/2:], false); len(cut.Gaps) == 0 && len(cut.Failures()) != len(failures) {
				t.Errorf("a cut output has no gap: %q", cut.Failures())
			}
			if cut := Script(text, true); len(cut.Gaps) == 0 {
				t.Error("truncated output has no gap")
			}
		})
	}
}

func TestScriptDiagnosticKeepsTheAssertion(t *testing.T) {
	block := func(received, line string) string {
		return " FAIL  a.test.ts > t\nAssertionError: expected { a: 1 } to deeply equal { a: 2 }\n\n- Expected\n+ Received\n\n-   \"a\": 2,\n+   \"a\": " + received + ",\n\n ❯ a.test.ts:3:9\n      3|   " + line + "\n       |   ^\n\n⎯⎯⎯⎯⎯[1/1]⎯\n\n      Tests  1 failed (1)\n"
	}
	one := func(text string) Case { return Script(text, false).Cases["a.test.ts::t"] }
	old, excerpt, value := one(block("1", "expect(a)")), one(block("1", "expect( a )")), one(block("3", "expect(a)"))
	if Compare([4]Case{old, old, excerpt, excerpt}) != Same {
		t.Errorf("the excerpt of the source is no part of the failure: %q %q", old.Diagnostic, excerpt.Diagnostic)
	}
	if Compare([4]Case{old, old, value, value}) != Different {
		t.Errorf("a later line of the assertion is lost: %q", value.Diagnostic)
	}
	short := one(" FAIL  a.test.ts > t\nAssertionError: expected [ Array(60) ] to include 5\n ❯ a.test.ts:3:9\n\n⎯⎯⎯⎯⎯[1/1]⎯\n\n      Tests  1 failed (1)\n")
	if short.State != Failed || short.Diagnostic != "" {
		t.Errorf("a shortened value is no complete diagnostic: %q", short.Diagnostic)
	}
	if IsScript("ok  \tm.test\t0.1s\n") || IsScript("FAILED a.py::t - x\n") {
		t.Error("another runner is taken for a JavaScript one")
	}
}

func TestScriptCallers(t *testing.T) {
	const node = "✖ t (1ms)\nℹ fail 1\n\n✖ failing tests:\n\ntest at a.test.mjs:1:1\n✖ t (1ms)\n  Error: x\n      at TestContext.setup (file:///p/a.test.mjs:3:25)\n      at %s.run (node:internal/test_runner/test:1446:25)\n      at Test.run (node:internal/test_runner/test:1406:27)\n"
	const bun = "bun test v1.5.0 (1)\n\na.test.js:\nerror: x\n      at setup (/p/a.test.js:1:1)\n(fail) %s [1ms]\n\n 1 fail\n"
	for _, tc := range []struct {
		text, value, id string
		want            Caller
	}{
		{node, "TestHook", "a.test.mjs::t", CalledByHook}, {node, "async TestHook", "a.test.mjs::t", CalledByHook}, {node, "Test", "a.test.mjs::t", CalledByTest},
		{bun, "(unnamed)", "a.test.js::(unnamed)", CalledByHook}, {bun, "shop > (unnamed)", "a.test.js::shop > (unnamed)", CalledByHook}, {bun, "t", "a.test.js::t", ""},
	} {
		item, found := Script(strings.Replace(tc.text, "%s", tc.value, 1), false).Cases[tc.id]
		if !found || item.Caller != tc.want || strings.Contains(item.Diagnostic, "node:internal") {
			t.Errorf("%s: %+v", tc.value, item)
		}
	}
}
