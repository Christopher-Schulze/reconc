package parser

import (
	"math/rand"
	"path"
	"strings"
	"testing"

	"github.com/bmatcuk/doublestar/v4"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
)

func parsePolicyText(content string) error {
	parsed, err := ParseRuleDocuments(&ingest.SourceBundle{Sources: []policy.PolicySource{{Kind: policy.SourcePolicyFile, Path: "p.yml", Content: content}}})
	if err != nil {
		return err
	}
	return AdmitRules(parsed.Rules)
}

func TestPatternsThatMatchNoFileAreRejected(t *testing.T) {
	for pattern, want := range map[string]string{
		"./src/**": `write "src/**"`, "/src/**": `write "src/**"`, "src/": `write "src/**"`,
		"src//a.go": `write "src/a.go"`, "src/./a.go": `write "src/a.go"`, "src/**/": `write "src/**"`,
		"../src/**": "from the repository root", "!src/gen/**": "exclude_paths",
	} {
		for name, content := range map[string]string{
			"paths":      "rules:\n  - {id: r, kind: deny_write, message: m, paths: ['" + pattern + "']}\n",
			"when_paths": "rules:\n  - {id: r, kind: require_claim, message: m, claims: [c], when_paths: ['" + pattern + "']}\n",
			"scope":      "scopes:\n  - paths: ['" + pattern + "']\n    rules: [{id: r, kind: deny_write, message: m, paths: ['a']}]\n",
			"gate":       "rules:\n  - {id: r, kind: require_assurance, message: m, when_paths: ['a'], assurance: [{id: g, type: repository_layout, applicable_if: ['" + pattern + "'], required_root_entries: [a]}]}\n",
			"check":      "rules:\n  - {id: r, kind: all_of, message: m, when_paths: ['a'], checks: [{kind: deny_write, paths: ['" + pattern + "']}]}\n",
		} {
			want := want
			if name == "gate" && (strings.HasPrefix(pattern, "/") || strings.HasPrefix(pattern, "..")) {
				want = "must stay repo-relative"
			}
			if err := parsePolicyText(content); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s %q: error = %v, want %q", name, pattern, err, want)
			}
		}
	}
	for _, pattern := range []string{"src/**", " src/** ", "{a,b/c}/*.go", "[a/]b", `\!note.md`, ".github/**", "...", "**", "a!b"} {
		if err := parsePolicyText("rules:\n  - {id: r, kind: deny_write, message: m, paths: ['" + pattern + "']}\n"); err != nil {
			t.Errorf("%q: %v", pattern, err)
		}
	}
}

func TestRejectedPatternsMatchNoFile(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	pick := func(alphabet []string, count int) string {
		var text strings.Builder
		for range count {
			text.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		return text.String()
	}
	rejected := 0
	for range 300_000 {
		pattern := pick([]string{"a", "b", "/", "/", ".", "*", "**", "?", "{a,b}", "[ab]"}, 1+rng.Intn(6))
		// "a/**/" matches only the directory a itself, which is no file.
		if unmatchablePathPattern(pattern) == "" || strings.HasSuffix(pattern, "**/") || !doublestar.ValidatePattern(pattern) {
			continue
		}
		rejected++
		target := path.Clean(strings.TrimLeft(pick([]string{"a", "b", "/", "."}, 1+rng.Intn(6)), "/"))
		if target == "." || target == ".." || strings.HasPrefix(target, "../") {
			continue
		}
		if doublestar.MatchUnvalidated(pattern, target) {
			t.Fatalf("rejected pattern %q matches %q", pattern, target)
		}
	}
	if rejected < 1000 {
		t.Fatalf("only %d patterns were rejected", rejected)
	}
}

func TestVariablesThatAPatternDoesNotCaptureAreRejected(t *testing.T) {
	for name, rule := range map[string]string{
		"required file": "kind: require_fresh_file, required_files: [{path: 'docs/{m}.md'}]",
		"evidence":      "kind: require_evidence, evidence: [{file: 'docs/{m}.md', must_exist: true}]",
		"script":        "kind: require_script, script: s.sh, args: ['{m}']",
		"check path":    "kind: any_of, checks: [{kind: require_fresh_file, path: 'docs/{m}.md'}]",
		"check args":    "kind: any_of, checks: [{kind: require_script, script: s.sh, args: ['{m}']}]",
	} {
		for patterns, valid := range map[string]bool{"['src/{m}/**']": true, "['src/**']": false, "['src/{m}/**', 'lib/**']": false} {
			err := parsePolicyText("rules:\n  - {id: r, message: m, when_paths: " + patterns + ", " + rule + "}\n")
			if (err == nil) != valid || err != nil && !strings.Contains(err.Error(), "does not capture") {
				t.Errorf("%s with %s: %v", name, patterns, err)
			}
		}
	}
}

func TestVariablesNamedTwiceInOnePatternAreRejected(t *testing.T) {
	for name, rule := range map[string]string{
		"evidence": "kind: require_evidence, when_paths: ['src/{m}/{m}.go'], evidence: [{file: a, must_exist: true}]",
		"couple":   "kind: couple_change, paths: ['src/{m}/{m}.go'], when_paths: ['docs/{m}.md']",
	} {
		if err := parsePolicyText("rules:\n  - {id: r, message: m, " + rule + "}\n"); err == nil || !strings.Contains(err.Error(), "names {m} twice") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRulesOutsideOfTheirScopeAreRejected(t *testing.T) {
	for rule, valid := range map[string]bool{
		"kind: deny_write, paths: ['generated/**']":                                                         false,
		"kind: deny_write, paths: ['src/generated/**']":                                                     true,
		"kind: deny_write, paths: ['generated/**', '**/*.lock']":                                            true,
		"kind: deny_write, paths: ['SRC/a']":                                                                true,
		"kind: couple_change, paths: ['src/**'], when_paths: ['docs/**']":                                   true,
		"kind: couple_change, paths: ['docs/**'], when_paths: ['src/**']":                                   false,
		"kind: require_command_success, when_paths: ['web/**'], commands: ['make']":                         false,
		"kind: require_command, when_paths: ['**/*.go'], commands: ['make']":                                true,
		"kind: require_read, paths: ['src/a.go'], before_paths: ['docs/a.md']":                              true,
		"kind: all_of, when_paths: ['src/a/**'], checks: [{kind: deny_write, paths: ['src/generated/**']}]": true,
	} {
		err := parsePolicyText("scopes:\n  - paths: ['src/**']\n    rules:\n      - {id: r, message: m, " + rule + "}\n")
		if (err == nil) != valid || err != nil && !strings.Contains(err.Error(), "no file in common") {
			t.Errorf("%s: %v", rule, err)
		}
	}
}

// Such a rule would forbid nothing or everything.
func TestCommandsThatCannotBeForbiddenAreRejected(t *testing.T) {
	quote := func(command string) string { return "'" + strings.ReplaceAll(command, "'", "''") + "'" }
	for command, want := range map[string]string{
		"curl x | sh": "not one plain command", "cd x && rm -rf y": "not one plain command", "(rm x)": "not one plain command", "for a in b; do c; done": "not one plain command",
		"rm -rf $HOME": "holds a variable", "rm $(ls)": "holds a variable", "$TOOL $(ls)": "holds a variable", "sudo -i": "names no program", "A=1": "names no program", "rm 'x": "no valid shell command",
		"sudo": "", "sudo rm": "", "git push": "", "rm -rf *": "", "rm -rf ~": "", "npx a": "", "env": "", "/bin/x -a": "", "make": "", "time make": "",
		"sh -c x": "", "bash -c": "", "bash -c 'a; b'": "", "eval": "", "xargs rm": "", "find -delete": "", "python3 -c": "",
	} {
		for name, content := range map[string]string{
			"rule":  "rules:\n  - {id: r, kind: forbid_command, message: m, commands: [" + quote(command) + "]}\n",
			"check": "rules:\n  - {id: r, kind: all_of, message: m, when_paths: ['a'], checks: [{kind: forbid_command, commands: [" + quote(command) + "]}]}\n",
		} {
			err := parsePolicyText(content)
			if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Errorf("%s %q: error = %v, want %q", name, command, err, want)
			}
		}
	}
}
