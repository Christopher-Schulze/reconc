package parser

import (
	"context"
	"testing"

	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
)

func TestTemplateReferencesAreFoundInEverySpelling(t *testing.T) {
	utf16LE := func(text string) string {
		encoded := []byte{0xff, 0xfe}
		for _, char := range []byte(text) {
			encoded = append(encoded, char, 0)
		}
		return string(encoded)
	}
	body := "rules:\n  - id: r\n    template: no-generated-writes\n"
	for name, content := range map[string]string{
		"plain":         body,
		"quoted":        "rules:\n  - id: r\n    'template': no-generated-writes\n",
		"escaped key":   "rules:\n  - id: r\n    \"\\x74emplate\": no-generated-writes\n",
		"unicode key":   "rules:\n  - id: r\n    \"\\u0074emplate\": no-generated-writes\n",
		"folded key":    "rules:\n  - id: r\n    ? \"temp\\\n      late\"\n    : no-generated-writes\n",
		"alias key":     "rules:\n  - id: &key template\n  - id: r\n    *key : no-generated-writes\n",
		"UTF-16 source": utf16LE(body),
	} {
		t.Run(name, func(t *testing.T) {
			dependencies, err := ResolveTemplateDependenciesWithContext(context.Background(), &ingest.SourceBundle{
				Sources: []policy.PolicySource{{Kind: policy.SourcePolicyFile, Path: "p.yml", Content: content}},
			})
			if err != nil || len(dependencies) != 1 || dependencies[0].Name != "no-generated-writes" {
				t.Fatalf("dependencies = %+v, %v", dependencies, err)
			}
		})
	}
}

func FuzzSourcesWithoutTemplateNameHaveNoReference(f *testing.F) {
	f.Add("rules:\n  - id: r\n    template: no-generated-writes\n")
	f.Add("rules:\n  - id: r\n    kind: deny_write\n")
	f.Fuzz(func(t *testing.T, content string) {
		if mayNameTemplate(content) {
			return
		}
		document, err := decodeRuleSourceDocumentBounded(policy.PolicySource{Kind: policy.SourcePolicyFile, Path: "p.yml", Content: content})
		if err != nil {
			return
		}
		rules, _ := document.mapping["rules"].([]interface{})
		for _, raw := range rules {
			rule, _ := raw.(map[string]interface{})
			if _, named := rule["template"]; named {
				t.Fatalf("source without the name holds a reference: %q", content)
			}
		}
	})
}
