package parser

import (
	"strings"
	"testing"

	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
)

func TestErrorsNameThePlaceAndTheCorrection(t *testing.T) {
	config := policy.PolicySource{Kind: policy.SourceCompilerConfig, Path: ".reconc.yml"}
	inline := policy.PolicySource{Kind: policy.SourceInlineBlock, Path: "AGENTS.md", BlockID: "AGENTS.md:5", LineStart: 5}
	for name, test := range map[string]struct {
		source  policy.PolicySource
		content string
		want    []string
	}{
		"kind":          {config, "rules:\n  - {id: a, kind: deny_write, paths: [a], message: m}\n  - {id: b, kind: deny-write}\n", []string{".reconc.yml:3:", "'b'", "did you mean 'deny_write'"}},
		"mode":          {config, "rules:\n  - {id: a, kind: deny_write, paths: [a], message: m, mode: blocking}\n", []string{".reconc.yml:2:", "observe, warn, block and fix"}},
		"field":         {config, "rules:\n  - {id: a, kind: deny_write, path: [a], message: m}\n", []string{".reconc.yml:2:", "did you mean 'paths'"}},
		"document":      {config, "rule: []\n", []string{"did you mean 'rules'"}},
		"scope":         {config, "scopes:\n  - paths: [a]\n    rules:\n      - {id: a, kind: deny_write, message: m}\n", []string{".reconc.yml:4:", "requires field 'paths'"}},
		"inline":        {inline, "rules:\n  - {id: a, kind: deny_writes}\n", []string{"AGENTS.md:7:", "did you mean 'deny_write'"}},
		"inline syntax": {inline, "rules:\n  - {id: *.go}\n", []string{"block AGENTS.md:5", "quotes"}},
		"colon":         {config, "rules:\n  - message: Do this: never\n", []string{"line 2", "quotes"}},
		"tab":           {config, "rules:\n\t- id: a\n", []string{"spaces, not with tabs"}},
	} {
		t.Run(name, func(t *testing.T) {
			test.source.Content = test.content
			_, err := ParseRuleDocuments(&ingest.SourceBundle{Sources: []policy.PolicySource{test.source}})
			for _, want := range test.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("error %v lacks %q", err, want)
				}
			}
		})
	}
}
