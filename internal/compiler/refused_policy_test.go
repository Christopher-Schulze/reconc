package compiler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/ingest"
)

// A refused policy names the line, what is wrong there, and what is valid.
func TestARefusedPolicyNamesTheLineAndTheValidValues(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	const tools = "actions:\n  tools:\n    - {id: t, transport: mcp_stdio, server_label: s, tool: x, effect: {kind: external}}\n  rules:\n"
	const selector = "selector: {tool_ids: [t], phases: [pre_call]}"
	for _, test := range []struct{ name, config, want string }{
		{"decision", tools + "    - {id: r, " + selector + ", decision: deny}\n", `.reconc.yml:5: actions: actions.rules[0]: decision is invalid: "deny"; valid are allow, warn, require_approval, and block`},
		{"operator", tools + "    - {id: q, " + selector + ", decision: block}\n    - {id: r, " + selector + ", when: {predicate: {source: arguments, pointer: /a, op: equals, value: 1}}, decision: block}\n", `.reconc.yml:6: actions: actions.rules[1]: predicate.op is invalid: "equals"; valid are exists, eq,`},
		{"source", tools + "    - {id: r, " + selector + ", when: {predicate: {source: argument, pointer: /a, op: eq, value: 1}}, decision: block}\n", `predicate.source is invalid: "argument"; valid are arguments, context, result, and progress`},
		{"phase", tools + "    - {id: r, selector: {tool_ids: [t], phases: [before]}, decision: block}\n", `invalid value "before"; valid are pre_call,`},
		{"effect", "actions:\n  tools:\n    - {id: t, transport: mcp_stdio, server_label: s, tool: x, effect: {kind: read}}\n", `.reconc.yml:3: actions: actions.tools[0]: effect.kind is invalid: "read"; valid are repository_read,`},
		{"unknown field", tools + "    - {id: r, " + selector + ", decision: block, other: 1}\n", ".reconc.yml:5: unknown field in .reconc.yml actions.rules[0]: other"},
		{"unquoted exclamation mark", "rules:\n  - id: a\n    kind: deny_write\n    paths:\n      - src/**\n      - !gen/**\n    message: m\n", `.reconc.yml:2: rule 'a' field 'paths' must be a list of non-empty strings: entry 2 is empty; put a value that starts with "!" or "#" in quotes`},
		{"number", "rules:\n  - {id: a, kind: deny_write, paths: [12], message: m}\n", "entry 1 is the value 12"},
		{"directory in include", "include: [rules]\n", "included policy file rules is a directory; include the files in it, as in rules/*.yml"},
		{"missing include", "include: [none.yml]\n", "included policy file none.yml does not exist"},
	} {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "rules"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".reconc.yml"), []byte(test.config), 0o644); err != nil {
			t.Fatal(err)
		}
		bundle, err := ingest.LoadPolicySources(root)
		if err == nil {
			_, _, err = renderPolicyBundle(bundle, "test")
		}
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %v, want %q", test.name, err, test.want)
		}
	}
}

// A pattern that also names the compiler config does not include it in itself.
func TestAnIncludePatternLeavesOutTheConfig(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	root := t.TempDir()
	for name, text := range map[string]string{
		".reconc.yml": "include: ['*.yml']\n",
		"team.yml":    "rules:\n  - {id: team, kind: deny_write, paths: ['gen/**'], message: m}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := ingest.LoadPolicySources(root)
	if err != nil {
		t.Fatal(err)
	}
	compiled, _, err := renderPolicyBundle(bundle, "test")
	if err != nil || compiled.RuleCount != 1 {
		t.Errorf("compiled %+v, %v", compiled, err)
	}
}
