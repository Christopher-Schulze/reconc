package testresult

import (
	"strings"
	"testing"
)

// Each text is what a runner prints. Two different values can share it when a
// part of them is missing.
func TestShortenedValues(t *testing.T) {
	const node = "\n      at TestContext.<anonymous> (a.test.js:1:1) {\n    generatedMessage: %s,\n    code: 'ERR_ASSERTION',\n    actual: { a: { b: [Object] } },\n    expected: { a: { b: [Object] } },\n    operator: '%s',\n    diff: 'simple'\n  }"
	properties := func(generated, operator string) string {
		return strings.NewReplacer("%s,\n    code", generated+",\n    code", "'%s'", "'"+operator+"'").Replace(node)
	}
	const strict = "  AssertionError [ERR_ASSERTION]: Expected values to be strictly deep-equal:\n  + actual - expected\n  \n"
	const loose = "  AssertionError [ERR_ASSERTION]: Expected values to be loosely deep-equal:\n  \n  {\n    a: 1\n  }\n  \n  should loosely deep-equal\n  \n  {\n    a: "
	for name, tc := range map[string]struct {
		text string
		want bool
	}{
		"node, a deep property":           {"  Error: invalid order\n      at a.test.js:4:17 {\n    details: { order: { line: [Object] } }\n  }", true},
		"node, a class":                   {"  Error: x\n      at a.test.js:4:17 {\n    foo: { y: [Foo], z: 1 }\n  }", true},
		"node, no prototype":              {"  Error: x {\n    foo: [Object: null prototype]\n  }", true},
		"node, a long list":               {"  Error: x {\n    list: [\n      1, 2,\n      ... 50 more items\n    ]\n  }", true},
		"node, a long text":               {"  Error: x {\n    text: 'xx'... 5 more characters\n  }", true},
		"node, a thrown value":            {"  { a: { b: { c: [Object] } } }", true},
		"node, a cut message":             {loose + "'xx...\n" + properties("true", "deepEqual"), true},
		"node, a cut list":                {"  AssertionError [ERR_ASSERTION]: Expected \"actual\" not to be strictly deep-equal to:\n  \n  {\n    a: 1,\n  ...\n" + properties("true", "notDeepStrictEqual"), true},
		"node, a cut copy":                {"  AssertionError [ERR_ASSERTION]: Values have same structure but are not reference-equal:\n  \n  ... Skipped lines\n  {\n    a: 1,\n  ...}\n" + properties("true", "strictEqual"), true},
		"node, a message of the user":     {"  AssertionError [ERR_ASSERTION]: wrong order" + properties("false", "deepEqual"), true},
		"node, a cut text of the user":    {"  AssertionError [ERR_ASSERTION]: wrong order {\n    generatedMessage: false,\n    actual: 'xxx...',\n    expected: 'y',\n    operator: '==',\n  }", true},
		"node, an unwanted error":         {"  AssertionError [ERR_ASSERTION]: ifError got unwanted exception: x" + properties("true", "ifError"), true},
		"jest, a thrown value":            {"    thrown: Object {\n      \"a\": Object {\n        \"b\": [Object],\n      },\n    }", true},
		"jest, a long list":               {"    expect(received).toContain(expected) // indexOf\n\n    Expected value: 999\n    Received array: [0, 1, 2, …]", true},
		"jest, a list in the difference":  {"    expect(received).toEqual(expected)\n\n    - Expected  - 1\n    + Received  + 1\n\n      Array [\n    -   1,\n    +   2,\n        …\n      ]", true},
		"jest, more calls":                {"    expect(jest.fn()).toHaveBeenCalledWith(...expected)\n\n    Expected: \"x\"\n    Received\n           1: 0\n           2: 1\n           3: 2\n\n    Number of calls: 6", true},
		"vitest, a short first line":      {"AssertionError: expected [ +0, 1, …(141) ] to include 999\n ❯ a.test.js:16:41", true},
		"vitest, a property":              {"Error: x\n ❯ a.test.js:1:1\n\n⎯⎯⎯⎯\nSerialized Error: { details: { a: { b: { c: [Object] } } } }", true},
		"vitest, a cut difference":        {"AssertionError: expected { …(2) } to deeply equal { …(2) }\n\n- Expected\n+ Received\n\n- 1\n+ 2\n... Diff result is truncated", true},
		"bun, a long text":                {"error: expect(received).toBe(expected)\n\nExpected: \"xx... (11901 bytes truncated) ...x2\"\nReceived: \"xx... (11901 bytes truncated) ...x1\"", true},
		"bun, a deep value":               {"error: expect(received).toBeNull()\n\nReceived: {\n  a: [Object ...],\n}", true},
		"bun, no difference":              {"error: expect(received).toEqual(expected)\n\n\n- Expected  - 0\n+ Received  + 0", true},
		"bun, a value without an error":   {"error\n      at a.test.js:12:36", true},
		"a cut document":                  {"    Unable to find an element\n\n    Ignored nodes: comments, script, style\n    <body>\n      <div>\n        <sp...\n\n      at a.test.js:1:1", true},
		"node, a complete difference":     {strict + "    {\n  +   a: 1\n  -   a: 2\n    }\n  " + properties("true", "deepStrictEqual"), false},
		"node, equal lines left out":      {strict + "  ... Skipped lines\n    {\n  ...\n  +   a: 1\n  -   a: 2\n    }\n  " + properties("true", "deepStrictEqual"), false},
		"node, a difference of the user":  {"  AssertionError [ERR_ASSERTION]: wrong order\n  + actual - expected\n  \n  +   a: 1\n  -   a: 2\n  " + properties("false", "deepStrictEqual"), false},
		"node, two complete values":       {loose + "2\n  }\n" + properties("true", "deepEqual"), false},
		"node, a text with dots":          {"  AssertionError [ERR_ASSERTION]: Expected values to be strictly equal:\n  + actual - expected\n  \n  + 'Loading...'\n  - 'Ready'\n" + properties("true", "strictEqual"), false},
		"node, a cause":                   {"  Error: outer\n      at a.test.js:1:1\n      ... 4 lines matching cause stack trace ...\n    [cause]: Error: inner\n        at a.test.js:1:71 {\n      code: 'X'\n    }\n  }", false},
		"node, small values":              {"  Error: x {\n    a: [ 1, 2 ],\n    f: [Function: f],\n    self: [Circular *1]\n  }", false},
		"jest, an added line":             {"    expect(received).toEqual(expected)\n\n    - Expected  - 0\n    + Received  + 1\n\n      Object {\n    +   \"a\": 1,\n      }", false},
		"jest, a circular value":          {"    expect(received).toBeNull()\n\n    Received: {\"self\": [Circular], \"list\": [NaN]}", false},
		"jest, all calls":                 {"    expect(jest.fn()).toHaveBeenCalledWith(...expected)\n\n    Expected: \"x\"\n    Received\n           1: 0\n           2: 1\n\n    Number of calls: 2", false},
		"jest, a number of calls":         {"    expect(jest.fn()).toHaveBeenCalledTimes(expected)\n\n    Expected number of calls: 1\n    Received number of calls: 6", false},
		"vitest, a complete difference":   {"AssertionError: expected { …(2) } to deeply equal { …(2) }\n\n- Expected\n+ Received\n\n@@ -1,11 +1,11 @@\n  {\n-   \"e\": 2,\n+   \"e\": 1,\n  }", false},
		"vitest, the words of an element": {"TestingLibraryElementError: Unable to find an element with the text: Save\n\nIgnored nodes: comments, script, style\n<body>\n  Loading…\n</body>", false},
	} {
		if got := shortened(tc.text); got != tc.want {
			t.Errorf("%s: %v\n%s", name, got, tc.text)
		}
	}
}

// Different values below the last printed level are no old failure.
func TestShortenedOutputStaysUndecided(t *testing.T) {
	const node = "✖ order (0.5ms)\nℹ fail 1\n\n✖ failing tests:\n\ntest at a.test.js:3:1\n✖ order (0.5ms)\n  Error: invalid order\n      at TestContext.<anonymous> (/p/a.test.js:4:17)\n      at Test.run (node:internal/test_runner/test:1446:25) {\n    details: { order: { line: VALUE } }\n  }\n"
	const vitest = " FAIL  a.test.js > order\nError: outer\n ❯ a.test.js:11:29\n     11| throw\n       |   ^\n\nCaused by: Error: inner\n ❯ a.test.js:11:71\n\n⎯⎯⎯⎯⎯⎯⎯⎯⎯⎯⎯⎯\nSerialized Error: { details: VALUE }\n⎯⎯⎯⎯⎯⎯⎯⎯⎯⎯⎯[1/1]⎯\n\n      Tests  1 failed (1)\n"
	for name, text := range map[string]string{"node": node, "vitest": vitest} {
		one := func(value string) Case {
			report := Script(strings.Replace(text, "VALUE", value, 1), false)
			if len(report.Gaps) != 0 || len(report.Cases) != 1 {
				t.Fatalf("%s: %+v", name, report)
			}
			return report.Cases["a.test.js::order"]
		}
		short, old, other := one("[Object]"), one("1"), one("2")
		if got := Compare([4]Case{short, short, short, short}); got != CannotTell {
			t.Errorf("%s: a shortened value: %s", name, got)
		}
		if got := Compare([4]Case{old, old, old, old}); got != Same {
			t.Errorf("%s: an old failure: %s", name, got)
		}
		if got := Compare([4]Case{old, old, other, other}); got != Different {
			t.Errorf("%s: another value: %s", name, got)
		}
	}
}

func TestSameWithoutPlaces(t *testing.T) {
	for _, tc := range []struct {
		one, other string
		want       bool
	}{
		{"x\n at f (<checkout>/a.js:1:20)", "x\n at f (<checkout>/a.js:1:90)", true}, {"a_test.go:5: x", "a_test.go:6: x", true}, {"File \"a.py\", line 5", "File \"a.py\", line 6", true},
		{"x\n\n at a.js:1:2", "x\n at a.js:1:3", true}, {"x: 5", "x: 6", false}, {"a.js:1:20", "b.js:1:20", false}, {"12:30:15", "12:30:16", false}, {"", "x", false},
	} {
		if got := SameWithoutPlaces(tc.one, tc.other); got != tc.want {
			t.Errorf("%q and %q: %v", tc.one, tc.other, got)
		}
	}
}
