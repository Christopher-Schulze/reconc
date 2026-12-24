package runtime

import "testing"

func TestScopedRuleJudgesOnlyItsScope(t *testing.T) {
	repo := makeRepoWithFiles(t, `scopes:
  - id: api
    paths: ["packages/api/**"]
    rules:
      - {id: generated, kind: deny_write, mode: block, message: m, paths: ["**/generated/**"]}
      - {id: tests, kind: require_command_success, mode: block, message: m, when_paths: ["**/*.go"], commands: ["make api"]}
      - {id: notes, kind: couple_change, mode: block, message: m, paths: ["**/*.proto"], when_paths: ["docs/**"]}
      - {id: owner, kind: all_of, mode: block, message: m, when_paths: ["**/*.sql"], checks: [{kind: require_claim, claims: [reviewed]}]}
`, nil)
	inScopeRead := []string{"packages/api/README.md"}
	for name, test := range map[string]struct {
		inputs ExecutionInputs
		want   []string
	}{
		"other subtree after a read in the scope": {ExecutionInputs{ReadPaths: inScopeRead,
			WritePaths: []string{"web/generated/x", "web/a.go", "web/a.proto", "web/a.sql"}}, nil},
		"other subtree with a write in the scope": {ExecutionInputs{
			WritePaths: []string{"packages/api/README.md", "web/generated/x", "web/a.go", "web/a.proto", "web/a.sql"}}, nil},
		"inside": {ExecutionInputs{WritePaths: []string{"packages/api/generated/x", "packages/api/a.go", "packages/api/a.proto", "packages/api/a.sql"}},
			[]string{"generated", "tests", "notes", "owner"}},
		"companion outside of the scope counts": {ExecutionInputs{WritePaths: []string{"packages/api/a.proto", "docs/api.md"}}, nil},
		"change outside of the scope keeps the result": {ExecutionInputs{WritePaths: []string{"packages/api/a.go", "web/a.go"},
			CommandResults: []CommandResult{{Command: "make api", Outcome: CommandOutcomeSuccess, Content: &ContentBinding{ChangedSince: []string{"web/a.go"}}}}}, nil},
		"change inside of the scope ends the result": {ExecutionInputs{WritePaths: []string{"packages/api/a.go"},
			CommandResults: []CommandResult{{Command: "make api", Outcome: CommandOutcomeSuccess, Content: &ContentBinding{ChangedSince: []string{"packages/api/a.go"}}}}}, []string{"tests"}},
	} {
		t.Run(name, func(t *testing.T) {
			report, err := CheckRepoPolicy(repo, test.inputs)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, violation := range report.Violations {
				got = append(got, violation.RuleID)
			}
			if len(got) != len(test.want) {
				t.Fatalf("violations = %v, want %v", got, test.want)
			}
			for index := range got {
				if got[index] != test.want[index] {
					t.Fatalf("violations = %v, want %v", got, test.want)
				}
			}
		})
	}
}
