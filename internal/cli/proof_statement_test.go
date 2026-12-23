package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/proofbundle"
)

const statementRules = `rules:
  - id: checked
    kind: require_command_success
    mode: block
    when_paths: ["src/**"]
    commands: ["sh check.sh"]
    message: run the check
  - id: noted
    kind: require_command_success
    mode: warn
    when_paths: ["src/**"]
    commands: ["sh second.sh"]
    message: run the second check
  - id: untouched
    kind: deny_write
    mode: block
    paths: ["vendor/**"]
    message: do not edit
`

func (lab *contentLab) statement() (proofbundle.Statement, string, int) {
	lab.t.Helper()
	text, code := runText("proof", lab.repo, "--format", "in-toto")
	var statement proofbundle.Statement
	if code != 1 {
		if err := json.Unmarshal([]byte(text), &statement); err != nil {
			lab.t.Fatalf("%v\n%s", err, text)
		}
	}
	return statement, text, code
}

func newStatementLab(t *testing.T) *contentLab {
	lab := newContentLabWithPolicy(t, statementRules)
	lab.write("second.sh", "exit 0\n")
	lab.sh("git add second.sh && git commit -qm second")
	return lab
}

func (lab *contentLab) second() {
	lab.t.Helper()
	if text, code := runText("exec", lab.repo, "--", "sh", "second.sh"); code != 0 {
		lab.t.Fatalf("exec: %d %s", code, text)
	}
}

func TestStatementOfCommittedWork(t *testing.T) {
	lab := newStatementLab(t)
	lab.edit("src/a.txt", "secret-content-7741\n")
	if _, text, code := lab.statement(); code != 1 || !strings.Contains(text, "clean, committed repository: 1 changed path(s), first src/a.txt") {
		t.Fatalf("a dirty repository: %d %s", code, text)
	}
	lab.sh("git commit -qam change")

	failed, _, code := lab.statement()
	if code != 2 || failed.Predicate.Result != "FAILED" || !slices.Contains(failed.Predicate.FailedTests, "checked") || !slices.Equal(failed.Predicate.WarnedTests, []string{"noted"}) {
		t.Fatalf("without the check: %d %+v", code, failed.Predicate)
	}

	lab.exec()
	warned, text, code := lab.statement()
	if code != 0 || warned.Predicate.Result != "WARNED" || !slices.Equal(warned.Predicate.PassedTests, []string{"checked"}) || len(warned.Predicate.FailedTests) != 0 {
		t.Fatalf("with a warning: %d %s", code, text)
	}
	if _, again, _ := lab.statement(); again != text {
		t.Error("two exports of one state differ")
	}
	for _, private := range []string{lab.repo, "secret-content-7741", "check.sh", "src/a.txt", "run the check"} {
		if strings.Contains(text, private) {
			t.Errorf("the statement contains %q", private)
		}
	}

	lab.second()
	passed, _, code := lab.statement()
	if code != 0 || passed.Predicate.Result != "PASSED" || !slices.Equal(passed.Predicate.PassedTests, []string{"checked", "noted"}) {
		t.Fatalf("complete work: %d %+v", code, passed.Predicate)
	}
	lab.sh(fmt.Sprintf("test $(git rev-parse HEAD) = %s && test $(git rev-parse 'HEAD^{tree}') = %s",
		passed.Subject[0].Digest["gitCommit"], passed.Subject[1].Digest["gitTree"]))
}

func TestStatementVerification(t *testing.T) {
	lab := newStatementLab(t)
	lab.edit("src/a.txt", "changed\n")
	lab.sh("git commit -qam change")
	lab.exec()
	lab.second()
	valid, text, _ := lab.statement()
	file := filepath.Join(t.TempDir(), "statement.json")
	verify := func(body string, arguments ...string) (proofVerificationReport, int) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		output, code := runText(append([]string{"proof", "verify", file, "--json"}, arguments...)...)
		var report proofVerificationReport
		if err := json.Unmarshal([]byte(output), &report); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		return report, code
	}
	if report, code := verify(text); code != 0 || report.Status != "valid" || report.ProofFormat != "in-toto" || report.IntegrityValid {
		t.Errorf("without a repository: %d %+v", code, report)
	}
	if report, code := verify(text, "--repo", lab.repo); code != 0 || report.LocalCandidateMatch == nil || !*report.LocalCandidateMatch {
		t.Errorf("unchanged: %d %+v", code, report)
	}

	other := strings.Repeat("ab", 32)
	for name, change := range map[string]func(*proofbundle.Statement){
		"subject.commit":            func(s *proofbundle.Statement) { s.Subject[0].Digest["gitCommit"] = other[:40] },
		"subject.tree":              func(s *proofbundle.Statement) { s.Subject[1].Digest["gitTree"] = other[:40] },
		"configuration.policy_lock": func(s *proofbundle.Statement) { s.Predicate.Configuration[0].Digest["sha256"] = other },
		"configuration.reconc":      func(s *proofbundle.Statement) { s.Predicate.Configuration[1].Digest["sha256"] = other },
		"passed_tests":              func(s *proofbundle.Statement) { s.Predicate.PassedTests = []string{"checked"} },
		"result": func(s *proofbundle.Statement) {
			s.Predicate.Result, s.Predicate.FailedTests = "FAILED", []string{"other"}
		},
	} {
		body, err := json.Marshal(valid)
		if err != nil {
			t.Fatal(err)
		}
		var changed proofbundle.Statement
		if err := json.Unmarshal(body, &changed); err != nil {
			t.Fatal(err)
		}
		change(&changed)
		if body, err = json.Marshal(changed); err != nil {
			t.Fatal(err)
		}
		if report, code := verify(string(body), "--repo", lab.repo); code != 2 || !slices.Contains(report.Mismatches, name) {
			t.Errorf("%s: %d %+v", name, code, report)
		}
	}

	for name, change := range map[string][3]string{
		"a result against its tests": {`"PASSED"`, `"FAILED"`, "invalid"},
		"an unknown field":           {`"_type"`, `"extra": 1, "_type"`, "malformed"},
		"a duplicate field":          {`"_type"`, `"_type": "x", "_type"`, "malformed"},
		"another predicate":          {"test-result/v0.1", "test-result/v9", "unsupported"},
	} {
		if report, code := verify(strings.Replace(text, change[0], change[1], 1)); code != 1 || report.Status != change[2] {
			t.Errorf("%s: %d %+v", name, code, report)
		}
	}

	lab.write("src/b.txt", "drift\n")
	if report, code := verify(text, "--repo", lab.repo); code != 2 || !slices.Equal(report.Mismatches, []string{"subject"}) {
		t.Errorf("a dirty repository: %d %+v", code, report)
	}
}

func TestStatementNeedsACommit(t *testing.T) {
	repo := makeCheckRepo(t, "rules: []\n")
	if text, code := runText("proof", repo, "--format", "in-toto"); code != 1 || !strings.Contains(text, "no Git repository") {
		t.Errorf("without Git: %d %s", code, text)
	}
	initGitRepo(t, repo)
	if text, code := runText("proof", repo, "--format", "in-toto"); code != 1 || !strings.Contains(text, "clean, committed repository") {
		t.Errorf("without a commit: %d %s", code, text)
	}
}

func TestStatementOfARange(t *testing.T) {
	repo := makeCheckRepo(t, statementRules)
	initGitRepo(t, repo)
	commitProofVerifyFixture(t, repo)
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	commitProofVerifyFixture(t, repo)
	for _, test := range []struct {
		arguments []string
		code      int
		result    string
		passed    []string
	}{
		{nil, 2, "FAILED", []string{}},
		{[]string{"--command-success", "sh check.sh"}, 0, "WARNED", []string{"checked"}},
		{[]string{"--command-success", "sh check.sh", "--command-success", "sh second.sh"}, 0, "PASSED", []string{"checked", "noted"}},
		{[]string{"--command-failure", "sh check.sh"}, 2, "FAILED", []string{}},
	} {
		text, code := runText(append([]string{"ci", repo, "--base", "HEAD^", "--format", "in-toto"}, test.arguments...)...)
		statement, err := proofbundle.DecodeStatement([]byte(text))
		if err != nil || code != test.code || statement.Predicate.Result != test.result || !slices.Equal(statement.Predicate.PassedTests, test.passed) {
			t.Errorf("%v: %d %v\n%s", test.arguments, code, err, text)
		}
	}
	for _, arguments := range [][]string{{"--staged"}, {"--base", "HEAD^", "--head", "HEAD^"}} {
		if text, code := runText(append([]string{"ci", repo, "--format", "in-toto"}, arguments...)...); code != 1 {
			t.Errorf("%v: %d %s", arguments, code, text)
		}
	}
}

// TestStatementFollowsTheOfficialDefinitions compares every field name and
// kind with the pinned protobuf definitions of the in-toto project.
func TestStatementFollowsTheOfficialDefinitions(t *testing.T) {
	lab := newStatementLab(t)
	_, text, _ := lab.statement()
	var statement map[string]any
	if err := json.Unmarshal([]byte(text), &statement); err != nil {
		t.Fatal(err)
	}
	messages := map[string]map[string]string{}
	head := regexp.MustCompile(`(?s)message (\w+) \{(.*?)\n\}`)
	field := regexp.MustCompile(`(?m)^\s*((?:repeated )?[\w.]+|map<string, string>) (\w+) = \d+(?: \[json_name = "(\w+)"\])?;`)
	for _, name := range []string{"statement", "resource_descriptor", "test_result"} {
		body, err := os.ReadFile(cliSourceFile("..", "proofbundle", "testdata", "in-toto", name+".proto"))
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range head.FindAllStringSubmatch(string(body), -1) {
			fields := map[string]string{}
			for _, found := range field.FindAllStringSubmatch(message[2], -1) {
				words := strings.Split(found[2], "_")
				for index, word := range words[1:] {
					words[index+1] = strings.ToUpper(word[:1]) + word[1:]
				}
				name := strings.Join(words, "")
				if found[3] != "" {
					name = found[3]
				}
				fields[name] = found[1]
			}
			messages[message[1]] = fields
		}
	}
	if len(messages["Statement"]) != 4 || len(messages["ResourceDescriptor"]) != 7 || len(messages["TestResult"]) != 6 {
		t.Fatalf("definitions = %v", messages)
	}
	var check func(message string, value any)
	check = func(message string, value any) {
		for name, content := range value.(map[string]any) {
			kind, known := messages[message][name]
			list, isList := content.([]any)
			_, isObject := content.(map[string]any)
			_, isText := content.(string)
			switch {
			case !known:
				t.Errorf("%s has no field %s", message, name)
			case strings.HasPrefix(kind, "repeated ") != isList:
				t.Errorf("%s.%s is %s", message, name, kind)
			case (kind == "string") != isText || (strings.HasPrefix(kind, "map") || strings.HasSuffix(kind, "Struct")) != isObject:
				t.Errorf("%s.%s is %s", message, name, kind)
			case strings.HasSuffix(kind, "ResourceDescriptor"):
				for _, item := range list {
					check("ResourceDescriptor", item)
				}
			}
		}
	}
	check("Statement", statement)
	check("TestResult", statement["predicate"])
}
