package yamlbound

import (
	"fmt"
	"strings"
	"testing"
)

func TestDecodeMappingContract(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{name: "empty", body: ""},
		{name: "comment only", body: "# comment\n"},
		{name: "mapping", body: "rules: []\n"},
		{name: "explicit null", body: "null\n", wantErr: "explicit null is not an empty mapping"},
		{name: "sequence root", body: "- item\n", wantErr: "expected a YAML mapping"},
		{name: "duplicate document", body: "rules: []\n---\nrules: []\n", wantErr: "must contain exactly one document"},
		{name: "duplicate key", body: "rules: []\nrules: []\n", wantErr: "already defined"},
		{name: "alias budget", body: "base: &base {value: x}\nrules:\n" + strings.Repeat("  - *base\n", MaxAliases+1), wantErr: "yaml aliases"},
		{name: "depth budget", body: deeplyNestedMapping(MaxDepth + 1), wantErr: "yaml nesting depth"},
		{name: "node budget", body: "items:\n" + strings.Repeat("  - x\n", MaxNodes), wantErr: "yaml nodes"},
		{name: "scalar budget", body: "value: " + strings.Repeat("x", MaxScalarBytes+1) + "\n", wantErr: "decoded scalar bytes"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, mapping, err := DecodeMapping([]byte(test.body), "contract.yml")
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("DecodeMapping: %v", err)
				}
				if mapping == nil {
					t.Fatal("DecodeMapping returned a nil mapping")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) || !strings.Contains(err.Error(), "contract.yml") {
				t.Fatalf("DecodeMapping error = %v, want %q with context", err, test.wantErr)
			}
		})
	}
}

// The line of an error is the one to correct, not the start of the list around it.
func TestDecodeMappingNamesTheBrokenLine(t *testing.T) {
	const good = "default_mode: warn\nrules:\n  - id: a\n    paths: [\"x\",\n      \"y\"]\n    message: one\n  - id: b\n    message: two\n"
	for name, test := range map[string]struct {
		body string
		line int
	}{
		"item one space less":        {good + " - id: c\n    kind: x\n  - id: d\n", 9},
		"item one space more":        {good + "   - id: c\n    kind: x\n", 9},
		"key one space less":         {good + "   paths: [z]\n  - id: d\n", 9},
		"key one space more":         {good + "     paths: [z]\n", 9},
		"root key with a space":      {good + " extends: [default]\n", 9},
		"second list one space less": {"rules:\n  - paths:\n      - x\n     - y\n", 4},
		"tab":                        {good + "\t- id: c\n", 9},
		"open bracket":               {good + "  - id: c\n    paths: [z\n    kind: x\n", 10},
		"open brace":                 {good + "  - {id: c\n  - id: d\n", 9},
		"open bracket in line one":   {"rules: [a\n", 1},
		"open bracket behind lists":  {"a: [x,\n  y]\nb: [z\n", 3},
		"open bracket over lines":    {"a: [x,\n  y]\nb: [z,\n  [q],\n  r\nc: d\n", 3},
		"tab in line one":            {"\trules: []\n", 1},
		"sign in line one":           {"rules: @a\n", 1},
		"no colon":                   {good + "  - id: c\n    kind x\n    message: y\n", 10},
		"unknown alias":              {good + "  - *x\n", 9},
		"windows line ends":          {strings.ReplaceAll(good+" - id: c\n", "\n", "\r\n"), 9},
	} {
		_, _, err := DecodeMapping([]byte(test.body), "policy.yml")
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("line %d:", test.line)) {
			t.Errorf("%s: %v, want line %d", name, err, test.line)
		}
	}
}

func TestDecodeMappingRejectsMergeSemanticsBeforeDecoding(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "direct merge key", body: "base: &base {mode: block}\nrule:\n  <<: *base\n"},
		{name: "nested alias merge", body: "base: &base {mode: block}\nwrapper: &wrapper\n  <<: *base\nrule: *wrapper\n"},
		{name: "explicit short merge tag", body: "base: &base {mode: block}\nrule:\n  !!merge \"<<\": *base\n"},
		{name: "explicit long merge tag", body: "base: &base {mode: block}\nrule:\n  !<tag:yaml.org,2002:merge> \"<<\": *base\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := DecodeMapping([]byte(test.body), "merge.yml"); err == nil ||
				!strings.Contains(err.Error(), "YAML merge keys are not supported") ||
				!strings.Contains(err.Error(), "merge.yml") {
				t.Fatalf("DecodeMapping merge error = %v", err)
			}
		})
	}

	_, mapping, err := DecodeMapping([]byte("\"<<\": literal\n"), "quoted.yml")
	if err != nil || mapping["<<"] != "literal" {
		t.Fatalf("quoted literal merge spelling = %#v, %v", mapping, err)
	}
}

func TestDecodeMappingSeparatesRawAndExpandedNodeBudgets(t *testing.T) {
	t.Run("raw boundary", func(t *testing.T) {
		atLimit := "items:\n" + strings.Repeat("  - x\n", MaxNodes-4)
		if _, _, err := DecodeMapping([]byte(atLimit), "raw-limit.yml"); err != nil {
			t.Fatalf("raw node boundary was rejected: %v", err)
		}
		overLimit := atLimit + "  - x\n"
		if _, _, err := DecodeMapping([]byte(overLimit), "raw-overflow.yml"); err == nil ||
			!strings.Contains(err.Error(), fmt.Sprintf("yaml nodes actual=%d nodes exceeds maximum=%d nodes", MaxNodes+1, MaxNodes)) {
			t.Fatalf("raw node overflow error = %v", err)
		}
	})

	t.Run("expanded boundary", func(t *testing.T) {
		atLimit := expandedAliasDocument(t, MaxExpandedNodes)
		if _, _, err := DecodeMapping([]byte(atLimit), "expanded-limit.yml"); err != nil {
			t.Fatalf("expanded node boundary was rejected: %v", err)
		}
		overLimit := expandedAliasDocument(t, MaxExpandedNodes+1)
		if _, _, err := DecodeMapping([]byte(overLimit), "expanded-overflow.yml"); err == nil ||
			!strings.Contains(err.Error(), fmt.Sprintf("expanded yaml nodes actual=%d nodes exceeds maximum=%d nodes", MaxExpandedNodes+1, MaxExpandedNodes)) {
			t.Fatalf("expanded node overflow error = %v", err)
		}
	})
}

func TestDecodeMappingAliasGraphs(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name: "shared alias",
			body: "base: &base [x, y]\nleft: *base\nright: *base\n",
		},
		{
			name: "nested alias",
			body: "leaf: &leaf [x]\nbranch: &branch [*leaf]\nroot: [*branch, *branch]\n",
		},
		{
			name:    "recursive alias",
			body:    "root: &root\n  child: *root\n",
			wantErr: "recursive yaml alias",
		},
		{
			name: "alias boundary",
			body: "base: &base x\nitems:\n" + strings.Repeat("  - *base\n", MaxAliases),
		},
		{
			name:    "alias overflow",
			body:    "base: &base x\nitems:\n" + strings.Repeat("  - *base\n", MaxAliases+1),
			wantErr: fmt.Sprintf("yaml aliases actual=%d aliases exceeds maximum=%d aliases", MaxAliases+1, MaxAliases),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := DecodeMapping([]byte(test.body), "aliases.yml")
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("DecodeMapping: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("DecodeMapping error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func FuzzDecodeMapping(f *testing.F) {
	for _, seed := range []string{
		"rules: []\n",
		"null\n",
		"base: &base {value: x}\nrules: [*base]\n",
		"rules: []\n---\nrules: []\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, body string) {
		if len(body) > 2*MaxScalarBytes {
			t.Skip()
		}
		_, _, _ = DecodeMapping([]byte(body), "fuzz.yml")
	})
}

func deeplyNestedMapping(levels int) string {
	var body strings.Builder
	for level := 0; level < levels; level++ {
		fmt.Fprintf(&body, "%sa:\n", strings.Repeat("  ", level))
	}
	fmt.Fprintf(&body, "%svalue: x\n", strings.Repeat("  ", levels))
	return body.String()
}

func expandedAliasDocument(t *testing.T, expandedNodes int) string {
	t.Helper()
	// Keep gopkg.in/yaml.v3's independent 99% alias-ratio guard below its
	// threshold while driving Reconc's exact expanded-node boundary.
	const targetScalars = 253
	baseNodes := 6 + targetScalars + MaxAliases*(targetScalars+1)
	paddingScalars := expandedNodes - baseNodes - 2
	if paddingScalars < 0 {
		t.Fatalf("expanded node target %d is too small for boundary fixture", expandedNodes)
	}
	return "base: &base\n" +
		strings.Repeat("  - x\n", targetScalars) +
		"padding:\n" + strings.Repeat("  - p\n", paddingScalars) +
		"items:\n" + strings.Repeat("  - *base\n", MaxAliases)
}
