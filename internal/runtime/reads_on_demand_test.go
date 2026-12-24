package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/pathidentity"
)

// Recorded reads are inspected only for a rule that needs them for this call,
// and a decision never differs from the one that inspects them always.
func TestReadsOnDemandKeepEveryRefusal(t *testing.T) {
	requireRead := func(mode string) string {
		return "  - id: read-docs\n    kind: require_read\n    mode: " + mode + "\n    paths: ['src/**']\n    before_paths: ['docs/**']\n    message: read the docs\n"
	}
	const scoped = "scopes:\n  - id: src\n    paths: ['src/**']\n    rules:\n      - id: scoped-deny\n        kind: deny_write\n        mode: block\n        paths: ['generated/**']\n        message: generated\n"
	for _, test := range []struct {
		name, policy, read, write string
		inspects                  bool
		class                     bool
	}{
		{"no rule consumes reads", "rules:\n  - id: deny\n    kind: deny_write\n    mode: block\n    paths: ['generated/**']\n    message: generated\n", "docs/a.md", "src/a.go", false, true},
		{"the rule is not triggered", "rules:\n" + requireRead("block"), "docs/a.md", "other/a.go", false, true},
		{"a refusing rule is satisfied", "rules:\n" + requireRead("block"), "docs/a.md", "src/a.go", true, true},
		{"a refusing rule is violated", "rules:\n" + requireRead("block"), "src/b.go", "src/a.go", true, true},
		{"a warning is not judged for its reads", "rules:\n" + requireRead("warn"), "docs/a.md", "src/a.go", false, false},
		{"a read brings its scope in", scoped, "src/b.go", "generated/a.go", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("RECONC_HOME", t.TempDir())
			repo := t.TempDir()
			for _, path := range []string{"docs/a.md", "src/a.go", "src/b.go", "other/a.go", "generated/a.go"} {
				if err := os.MkdirAll(filepath.Join(repo, filepath.Dir(path)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(repo, path), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if test.policy == scoped {
				// Only a lockfile of an earlier version holds a rule about files
				// outside of its scope.
				lockPolicyOfEarlierVersion(t, repo, scoped, "'generated/**'", "'src/generated/**'")
			} else if err := os.WriteFile(filepath.Join(repo, ".reconc.yml"), []byte(test.policy), 0o600); err != nil {
				t.Fatal(err)
			} else if _, err := compiler.CompileRepoPolicy(repo, "test"); err != nil {
				t.Fatal(err)
			}
			inspected := false
			original := normalizeEvidencePath
			t.Cleanup(func() { normalizeEvidencePath = original })
			normalizeEvidencePath = func(raw, root string, resolver *pathidentity.ProspectiveResolver) (string, bool, error) {
				inspected = inspected || raw == test.read
				return original(raw, root, resolver)
			}
			inputs := ExecutionInputs{ReadPaths: []string{test.read}, WritePaths: []string{test.write}}
			always, err := NewEvaluator().CheckRepoPolicyForPreWriteContext(context.Background(), repo, inputs)
			if err != nil {
				t.Fatal(err)
			}
			inspected = false
			onDemand, err := NewEvaluator().CheckRepoPolicyForPreWriteContext(WithReadsOnDemand(context.Background()), repo, inputs)
			if err != nil {
				t.Fatal(err)
			}
			if inspected != test.inspects || onDemand.CacheableDecision() != test.class {
				t.Fatalf("inspected=%t classified=%t, want %t and %t", inspected, onDemand.CacheableDecision(), test.inspects, test.class)
			}
			refuses := func(report *CheckReport) bool { return report.Decision == DecisionBlock }
			if refuses(always) != refuses(onDemand) {
				t.Fatalf("on demand decides %s, always %s", onDemand.Decision, always.Decision)
			}
		})
	}
}
