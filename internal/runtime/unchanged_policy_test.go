package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/presets"
)

const unchangedPolicyConfig = "extends:\n  - default\nrules:\n  - id: generated\n    kind: deny_write\n    mode: block\n    paths: ['gen/**']\n    message: generated\n"

// TestUnchangedPolicyStaysEnforcedAcrossVersions covers every way a stored
// lockfile can differ from what this binary writes while nobody edited the
// policy, and every way that must stay refused.
func TestUnchangedPolicyStaysEnforcedAcrossVersions(t *testing.T) {
	edit := func(path, text string) func(*testing.T, string) {
		return func(t *testing.T, repo string) { writeFile(t, repo, path, text) }
	}
	lock := func(mutate func(map[string]interface{})) func(*testing.T, string) {
		return func(t *testing.T, repo string) { rewriteLockfileWithDigest(t, repo, mutate) }
	}
	block := "# project\n\n```reconc\nrules:\n  - id: docs\n    kind: deny_write\n    mode: block\n    paths: ['old/**']\n    message: old\n```\n"
	tests := []struct {
		name     string
		change   func(*testing.T, string)
		enforced bool
	}{
		{"prose of the entry document", edit("AGENTS.md", "New prose.\n"+block+"More prose.\n"), true},
		{"new entry document without a policy block", edit("CLAUDE.md", "# notes\n"), true},
		{"other schema identity of the same format", lock(func(p map[string]interface{}) {
			p["$schema"] = "urn:reconc:schema:policy-lock:v7:sha256:" + strings.Repeat("0", 64)
		}), true},
		{"newer lockfile format", lock(func(p map[string]interface{}) {
			p["format_version"], p["$schema"] = "99", "urn:reconc:schema:policy-lock:v99:sha256:"+strings.Repeat("0", 64)
			p["future"] = true
		}), true},
		{"other text of a bundled preset", lock(func(p map[string]interface{}) {
			for _, item := range p["sources"].([]interface{}) {
				if source := item.(map[string]interface{}); source["kind"] == "preset" {
					source["content_sha256"] = strings.Repeat("0", 64)
				}
			}
			p["source_digest"] = serializedSourceDigest(t, p)
		}), true},
		{"rule removed from the lockfile", lock(func(p map[string]interface{}) {
			p["rules"] = []interface{}{}
			p["rule_count"] = json.Number("0")
		}), true},
		{"policy block edited", edit("AGENTS.md", strings.Replace(block, "old/**", "older/**", 1)), false},
		{"policy block added", edit("CLAUDE.md", strings.Replace(block, "id: docs", "id: more", 1)), false},
		{"configuration edited", edit(".reconc.yml", strings.Replace(unchangedPolicyConfig, "mode: block", "mode: warn", 1)), false},
		{"policy fragment added", edit("policies/more.yml", "rules: []\n"), false},
		{"preset replaced by the user", func(t *testing.T, _ string) {
			home, err := presets.ResolveHome()
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, home, "presets/default.yml", "rules: []\n")
		}, false},
		{"damaged lockfile", func(t *testing.T, repo string) {
			path := filepath.Join(repo, compiler.LockfileRelativePath)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(data), "gen/**", "none/**", 1)), 0o644); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			withRECONCHome(t)
			repo := makeRepo(t, block, unchangedPolicyConfig, "")
			test.change(t, repo)
			for _, evaluator := range []*Evaluator{NewEvaluator(), NewEvaluatorWithPlanFreshnessFile(func(string) string { return filepath.Join(repo, "record.json") })} {
				for range 2 {
					report, err := evaluator.CheckRepoPolicy(repo, ExecutionInputs{WritePaths: []string{"gen/a.go"}})
					if !test.enforced {
						if err == nil || !strings.Contains(err.Error(), "reconc refresh .") {
							t.Fatalf("changed policy was accepted: %v", err)
						}
						continue
					}
					if err != nil || report.Decision != DecisionBlock {
						t.Fatalf("unchanged policy is not enforced: %+v %v", report, err)
					}
				}
			}
		})
	}
}

func serializedSourceDigest(t *testing.T, payload map[string]interface{}) string {
	t.Helper()
	digest, err := compiler.ComputeLockDigest(map[string]interface{}{
		"source_precedence": payload["source_precedence"], "sources": payload["sources"],
	})
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// TestPersistedPlanFreshnessBelongsToOneBinary: another binary can carry other
// presets and another parser, so it validates again.
func TestPersistedPlanFreshnessBelongsToOneBinary(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", unchangedPolicyConfig, "")
	record := filepath.Join(t.TempDir(), "plan-freshness.json")
	locate := func(string) string { return record }
	if _, err := NewEvaluatorWithPlanFreshnessFile(locate).loadFreshRuntimePlan(repo); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, []byte(strings.Replace(string(body), checkerIdentity(), "/other/reconc:1:1", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	evaluator := NewEvaluatorWithPlanFreshnessFile(locate)
	loads := countingSourceLoads(evaluator)
	if _, err := evaluator.loadFreshRuntimePlan(repo); err != nil || *loads != 1 {
		t.Fatalf("the record of another binary skipped the validation: loads=%d err=%v", *loads, err)
	}
}
