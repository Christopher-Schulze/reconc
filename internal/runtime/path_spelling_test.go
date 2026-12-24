package runtime

import (
	goruntime "runtime"
	"testing"

	"golang.org/x/text/unicode/norm"
)

func TestComposedAndDecomposedNamesAreOnePathOnMacOS(t *testing.T) {
	composed, decomposed := "docs/\u00dcbersicht.md", norm.NFD.String("docs/\u00dcbersicht.md")
	for _, inPolicy := range []string{composed, decomposed} {
		repo := makeRepoWithFiles(t, "rules:\n"+
			"  - {id: deny, kind: deny_write, mode: block, message: m, paths: ['"+inPolicy+"']}\n"+
			"  - {id: read, kind: require_read, mode: block, message: m, paths: ['src/**'], before_paths: ['"+inPolicy+"']}\n"+
			"  - {id: doc, kind: require_evidence, mode: block, message: m, when_paths: ['docs/{name}.md'], evidence: [{file: 'docs/{name}.md', must_exist: true}]}\n",
			map[string]string{composed: "x"})
		for _, given := range []string{composed, decomposed} {
			same := goruntime.GOOS == "darwin" || given == inPolicy
			written, err := CheckRepoPolicy(repo, ExecutionInputs{WritePaths: []string{given}})
			if err != nil {
				t.Fatal(err)
			}
			if denied := len(written.Violations) > 0 && written.Violations[0].RuleID == "deny"; denied != same {
				t.Errorf("policy %q, write %q: denied = %v, want %v", inPolicy, given, denied, same)
			}
			read, err := CheckRepoPolicy(repo, ExecutionInputs{WritePaths: []string{"src/a.go"}, ReadPaths: []string{given}})
			if err != nil {
				t.Fatal(err)
			}
			if satisfied := len(read.Violations) == 0; satisfied != same {
				t.Errorf("policy %q, read %q: satisfied = %v, want %v", inPolicy, given, satisfied, same)
			}
		}
	}
}
