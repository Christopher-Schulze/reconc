package runtime

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/presets"
)

const unchangedPolicyConfig = "extends:\n  - default\nrules:\n  - id: generated\n    kind: deny_write\n    mode: block\n    paths: ['gen/**']\n    message: generated\n"

// Nothing but the stored lockfile is ever enforced. It stays valid as long as its
// sources compile to exactly its rules, whatever else changed around them.
func TestTheStoredLockfileCountsWhileItsRulesAreCurrent(t *testing.T) {
	edit := func(path, text string) func(*testing.T, string) {
		return func(t *testing.T, repo string) { writeFile(t, repo, path, text) }
	}
	lock := func(mutate func(map[string]interface{})) func(*testing.T, string) {
		return func(t *testing.T, repo string) { rewriteLockfileWithDigest(t, repo, mutate) }
	}
	// Another version supplies another text for the bundled preset.
	otherPreset := func(p map[string]interface{}) {
		for _, item := range p["sources"].([]interface{}) {
			if source := item.(map[string]interface{}); source["kind"] == "preset" {
				source["content_sha256"] = strings.Repeat("0", 64)
			}
		}
		p["compiler_version"], p["source_digest"] = "0.99.0", serializedSourceDigest(t, p)
	}
	rules := func(p map[string]interface{}) []interface{} { return p["rules"].([]interface{}) }
	block := "# project\n\n```reconc\nrules:\n  - id: docs\n    kind: deny_write\n    mode: block\n    paths: ['old/**']\n    message: old\n```\n"
	const refresh = "reconc refresh ."
	tests := []struct {
		name   string
		change func(*testing.T, string)
		// refused is a part of the message that names the repair, or "".
		refused string
	}{
		{"prose of the entry document", edit("AGENTS.md", "New prose.\n"+block+"More prose.\n"), ""},
		{"new entry document without a policy block", edit("CLAUDE.md", "# notes\n"), ""},
		{"other text of a bundled preset", lock(otherPreset), ""},
		{"other rules of a bundled preset", lock(func(p map[string]interface{}) {
			otherPreset(p)
			extra := maps.Clone(rules(p)[0].(map[string]interface{}))
			extra["id"] = "supplied-by-the-other-version"
			p["rules"], p["rule_count"] = append(rules(p), extra), len(rules(p))+1
		}), "Reconc 0.99.0 compiled other rules"},
		{"rule removed from the lockfile", lock(func(p map[string]interface{}) {
			p["rules"], p["rule_count"] = rules(p)[1:], len(rules(p))-1
		}), refresh},
		{"rule weakened in the lockfile", lock(func(p map[string]interface{}) {
			for _, rule := range rules(p) {
				rule.(map[string]interface{})["mode"] = "warn"
			}
		}), refresh},
		{"rule weakened behind another preset text", lock(func(p map[string]interface{}) {
			otherPreset(p)
			for _, rule := range rules(p) {
				rule.(map[string]interface{})["mode"] = "warn"
			}
		}), refresh},
		{"default mode changed in the lockfile", lock(func(p map[string]interface{}) { p["default_mode"] = "observe" }), refresh},
		{"other schema identity of the same format", lock(func(p map[string]interface{}) {
			p["$schema"] = "urn:reconc:schema:policy-lock:v" + compiler.LockfileFormatVersion + ":sha256:" + strings.Repeat("0", 64)
		}), refresh},
		{"newer lockfile format", lock(func(p map[string]interface{}) {
			p["format_version"], p["$schema"] = "99", "urn:reconc:schema:policy-lock:v99:sha256:"+strings.Repeat("0", 64)
			p["future"] = true
		}), "reconc update"},
		{"policy block edited", edit("AGENTS.md", strings.Replace(block, "old/**", "older/**", 1)), refresh},
		{"policy block added", edit("CLAUDE.md", strings.Replace(block, "id: docs", "id: more", 1)), refresh},
		{"configuration edited", edit(".reconc.yml", strings.Replace(unchangedPolicyConfig, "mode: block", "mode: warn", 1)), refresh},
		{"policy fragment added", edit("policies/more.yml", "rules: []\n"), refresh},
		{"preset replaced by the user", func(t *testing.T, _ string) {
			home, err := presets.ResolveHome()
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, home, "presets/default.yml", "rules: []\n")
		}, refresh},
		{"damaged lockfile", func(t *testing.T, repo string) {
			path := filepath.Join(repo, compiler.LockfileRelativePath)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(data), "gen/**", "none/**", 1)), 0o644); err != nil {
				t.Fatal(err)
			}
		}, refresh},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			withRECONCHome(t)
			repo := makeRepo(t, block, unchangedPolicyConfig, "")
			test.change(t, repo)
			for _, evaluator := range []*Evaluator{NewEvaluator(), NewEvaluatorWithPlanFreshnessFile(func(string) string { return filepath.Join(repo, "record.json") })} {
				for range 2 {
					report, err := evaluator.CheckRepoPolicy(repo, ExecutionInputs{WritePaths: []string{"gen/a.go"}})
					if test.refused != "" {
						if err == nil || !strings.Contains(err.Error(), test.refused) {
							t.Fatalf("error = %v, want %q", err, test.refused)
						}
						continue
					}
					if err != nil || report.Decision != DecisionBlock {
						t.Fatalf("the unchanged policy is not enforced: %+v %v", report, err)
					}
				}
			}
		})
	}
}

// A compile refuses mistakes that earlier versions let through. A policy with
// one of them stays enforced after an update; only the next refresh names it.
func TestAPolicyCompiledBeforeStaysEnforcedDespiteAMistake(t *testing.T) {
	for name, test := range map[string]struct{ config, mistaken, sound, refusal, write string }{
		"pattern that matches no file": {
			"rules:\n  - {id: dead, kind: deny_write, mode: block, paths: ['./x/**'], message: m}\n  - {id: r, kind: deny_write, mode: block, paths: ['gen/**'], message: m}\n",
			"./x/**", "x/**", `write "x/**"`, "gen/a.go"},
		"missing include": {
			"include: ['rules/none.yml']\nrules:\n  - {id: r, kind: deny_write, mode: block, paths: ['gen/**'], message: m}\n",
			"rules/none.yml", "rules/none*.yml", "rules/none.yml does not exist", "gen/a.go"},
		"rule outside of its scope": {
			"scopes:\n  - paths: ['src/**']\n    rules:\n      - {id: r, kind: deny_write, mode: block, paths: ['gen/**'], message: m}\n",
			"'gen/**'", "'src/gen/**'", "no file in common", "gen/a.go"},
	} {
		t.Run(name, func(t *testing.T) {
			withRECONCHome(t)
			repo := t.TempDir()
			lockPolicyOfEarlierVersion(t, repo, test.config, test.mistaken, test.sound)
			report, err := NewEvaluator().CheckRepoPolicy(repo, ExecutionInputs{ReadPaths: []string{"src/a.go"}, WritePaths: []string{test.write}})
			if err != nil || report.Decision != DecisionBlock {
				t.Fatalf("the policy is not enforced: %+v %v", report, err)
			}
			if _, err := compiler.CompileRepoPolicy(repo, "test"); err == nil || !strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("the mistake compiles: %v", err)
			}
		})
	}
}

// lockPolicyOfEarlierVersion writes a policy and the lockfile that an earlier
// version compiled from it. This version refuses the mistaken text, so the
// lockfile is compiled with the sound one and then changed.
func lockPolicyOfEarlierVersion(t *testing.T, repo, config, mistaken, sound string) {
	t.Helper()
	writeFile(t, repo, ".reconc.yml", strings.Replace(config, mistaken, sound, 1))
	if _, err := compiler.CompileRepoPolicy(repo, "0.13.0"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, repo, ".reconc.yml", config)
	rewriteLockfileWithDigest(t, repo, func(p map[string]interface{}) {
		rules, err := json.Marshal(p["rules"])
		if err != nil {
			t.Fatal(err)
		}
		quoted := strings.NewReplacer("'", `"`)
		rules = []byte(strings.Replace(string(rules), quoted.Replace(sound), quoted.Replace(mistaken), 1))
		if err := json.Unmarshal(rules, new(interface{})); err != nil {
			t.Fatal(err)
		}
		p["rules"] = json.RawMessage(rules)
		for _, item := range p["sources"].([]interface{}) {
			if source := item.(map[string]interface{}); source["path"] == ".reconc.yml" {
				source["content_sha256"] = fmt.Sprintf("%x", sha256.Sum256([]byte(config)))
			}
		}
		p["source_digest"] = serializedSourceDigest(t, p)
	})
}

// A user preset stands before the bundled one of the same name. When it is gone,
// the bundled rules are other rules, and they take effect only with a refresh.
func TestARemovedUserPresetChangesNothingByItself(t *testing.T) {
	withRECONCHome(t)
	home, err := presets.ResolveHome()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, home, "presets/default.yml", "rules:\n  - id: own\n    kind: deny_write\n    mode: block\n    paths: ['own/**']\n    message: own\n")
	repo := makeRepo(t, "# project\n", unchangedPolicyConfig, "")
	if err := os.Remove(filepath.Join(home, "presets", "default.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := NewEvaluator().CheckRepoPolicy(repo, ExecutionInputs{WritePaths: []string{"own/a.go"}}); err == nil || !strings.Contains(err.Error(), "reconc refresh .") {
		t.Fatalf("the rule of the removed preset vanished without a refresh: %v", err)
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
