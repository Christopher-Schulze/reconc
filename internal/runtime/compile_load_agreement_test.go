package runtime

import (
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/compiler"
)

func TestEveryCompiledPolicyLoadsAndEvaluates(t *testing.T) {
	str := []string{`"a"`, `" "`, `"\t"`, `"\r\n"`, `""`, `"x y"`, `"\u00e9"`, `"e\u0301"`, `"a:b"`, `"./a"`, `"/a"`, `"a/"`, `"a\\b"`, `"{x}"`, `"{x"`, `"a[b"`, `"{a.go}"`, `"../a"`, `"a/../b"`, `"a//b"`, `"**"`, `"*"`, `"!a"`, `"~"`, `"C:\\a"`, `"\\\\srv\\x"`, `".."`, `" a "`, `"src/{m}/**"`, `"\\{"`, `"[!a]"`, `"[]"`, `"[^a]"`, `"{,}"`, `"{a,{b,c}}"`, `"\\"`, `"a\\"`}
	ints := []string{"0", "1", "-1", "99999999", "3000000", "9223372036854775807", "9223372036854775808", "1.0", "1e3", "0x10", `"5"`, "null", "true"}
	bools := []string{"true", "false", "null", `"yes"`, "yes"}
	rng := rand.New(rand.NewSource(7))
	pick := func(v []string) string { return v[rng.Intn(len(v))] }
	list := func() string {
		n := 1 + rng.Intn(2)
		out := []string{}
		for range n {
			out = append(out, pick(str))
		}
		return "[" + strings.Join(out, ", ") + "]"
	}
	good := func(s string) string {
		if rng.Intn(3) > 0 {
			return s
		}
		return pick(str)
	}
	check := func() string {
		switch rng.Intn(8) {
		case 0:
			return "{kind: deny_write, paths: " + list() + "}"
		case 1:
			return "{kind: require_evidence, file: " + good(`"a.md"`) + ", must_exist: " + pick(bools) + ", must_contain: " + list() + "}"
		case 2:
			return "{kind: require_evidence, file: " + good(`"a.md"`) + ", must_not_contain: " + pick(str) + ", max_line_count: " + pick(ints) + "}"
		case 3:
			return "{kind: require_fresh_file, path: " + pick(str) + ", max_age_hours: " + pick(ints) + "}"
		case 4:
			return "{kind: require_claim, claims: " + list() + "}"
		case 5:
			return "{kind: require_command, commands: " + list() + ", command_match: prefix}"
		case 6:
			return "{kind: require_script, script: " + pick(str) + ", args: " + list() + ", timeout_sec: " + pick(ints) + ", cache_inputs: " + list() + "}"
		default:
			return "{kind: forbid_command, commands: " + list() + "}"
		}
	}
	rule := func() string {
		head := "id: " + good("r") + ", message: " + good("m") + ", "
		when := "when_paths: " + `["src/**"]`
		if rng.Intn(3) == 0 {
			when = "when_paths: " + list()
		}
		switch rng.Intn(13) {
		case 0:
			return "{" + head + "kind: deny_write, paths: " + list() + ", exclude_paths: " + list() + "}"
		case 1:
			return "{" + head + "kind: require_read, paths: " + list() + ", before_paths: " + list() + "}"
		case 2:
			return "{" + head + "kind: require_command_success, commands: " + list() + ", " + when + ", test_paths: " + list() + "}"
		case 3:
			return "{" + head + "kind: couple_change, paths: " + list() + ", " + when + "}"
		case 4:
			return "{" + head + "kind: require_fresh_file, required_files: [{path: " + pick(str) + ", max_age_hours: " + pick(ints) + ", optional: " + pick(bools) + "}], " + when + "}"
		case 5:
			return "{" + head + "kind: require_evidence, evidence: [{file: " + good(`"a.md"`) + ", must_contain: " + list() + ", must_not_contain: " + pick(str) + ", max_line_count: " + pick(ints) + "}], " + when + "}"
		case 6, 7:
			return "{" + head + "kind: any_of, checks: [" + check() + "], " + when + "}"
		case 8, 9:
			return "{" + head + "kind: all_of, checks: [" + check() + ", " + check() + "], " + when + "}"
		case 10:
			return "{" + head + "kind: not, checks: [" + check() + "], " + when + "}"
		case 11:
			return "{" + head + "kind: require_script, script: " + good(`"s.sh"`) + ", args: " + list() + ", timeout_sec: " + pick(ints) + ", kill_timeout_sec: " + pick(ints) + ", cache_inputs: " + list() + ", " + when + "}"
		default:
			gates := []string{
				"{id: g, type: language_boundary, scan_paths: " + list() + ", allowed_extensions: " + list() + "}",
				"{id: g, type: go_format, scan_paths: " + list() + ", exclude_paths: " + list() + "}",
				"{id: g, type: dependency_pins, manifest_paths: " + list() + ", dependency_sections: " + list() + "}",
				"{id: g, type: substantive_proof, proof_file: " + pick(str) + ", min_samples: " + pick(ints) + ", max_age_hours: " + pick(ints) + "}",
				"{id: g, type: repository_layout, required_root_entries: " + list() + "}",
				"{id: g, type: network_boundary, scan_paths: " + list() + ", site_patterns: " + list() + ", guard_markers: " + list() + ", marker_window_lines: " + pick(ints) + "}",
				"{id: g, type: generated_reference, commands: " + list() + "}",
				"{id: " + pick(str) + ", type: go_concurrency, scan_paths: " + list() + ", exemptions: [{path: " + pick(str) + ", reason: " + pick(str) + "}]}",
			}
			return "{" + head + "kind: require_assurance, assurance: [" + gates[rng.Intn(len(gates))] + "], " + when + "}"
		}
	}
	repo := t.TempDir()
	path := filepath.Join(repo, ".reconc.yml")
	total, ok := 0, 0
	bad := map[string]string{}
	for range 1000 {
		body := "rules:\n  - " + rule() + "\n"
		if rng.Intn(6) == 0 {
			body = "scopes:\n  - paths: " + list() + "\n    id: " + pick(str) + "\n    rules:\n      - " + rule() + "\n"
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		total++
		_, lock, err := compiler.RenderRepoPolicy(repo, "dev")
		if err != nil {
			continue
		}
		ok++
		decoded, err := decodeLockfile(lock)
		if err == nil {
			var plan *runtimePlan
			plan, err = compileRuntimePlanFromLock(decoded)
			if err == nil {
				for _, phase := range []evaluationPhase{evaluationComplete, evaluationPreWrite, evaluationPreCommand} {
					_, evalErr := evaluateRuntimePlan(repo, plan, ExecutionInputs{WritePaths: []string{"src/a/b.go", "a", "docs/x.md"}, ReadPaths: []string{"a"}, Commands: []string{"a", "x y"}, CommandResults: []CommandResult{{Command: "a", Outcome: CommandOutcomeSuccess}}, Claims: []string{"a"}}, nil, phase)
					if evalErr != nil {
						key := "EVAL " + evalErr.Error()
						if _, seen := bad[key]; !seen {
							bad[key] = body
						}
					}
				}
			}
		}
		if err != nil {
			key := err.Error()
			if i := strings.Index(key, "is invalid: "); i > 0 {
				key = key[i:]
			}
			if _, seen := bad[key]; !seen {
				bad[key] = body
			}
		}
	}
	if ok < total/10 {
		t.Fatalf("only %d of %d policies compiled", ok, total)
	}
	for key, body := range bad {
		t.Errorf("%s\n%s", key, body)
	}
}
