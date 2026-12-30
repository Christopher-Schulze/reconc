package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

// Whoever deletes the test of a changed file has not updated it.
func TestADeletedCompanionIsNoUpdate(t *testing.T) {
	withRECONCHome(t)
	repo := makeRepo(t, "# project\n", "", `rules:
  - {id: any, kind: couple_change, mode: block, paths: ['src/**'], when_paths: ['test/**'], message: m}
  - {id: owner, kind: couple_change, mode: block, paths: ['lib/{m}.go'], when_paths: ['lib/{m}_test.go'], message: m}
`)
	for _, name := range []string{"src/a.go", "test/kept.go", "lib/a.go", "lib/a_test.go"} {
		full := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name   string
		writes []string
		git    bool
		other  bool
		want   Decision
	}{
		{"nothing beside it", []string{"src/a.go"}, true, false, DecisionBlock},
		{"an updated companion", []string{"src/a.go", "test/kept.go"}, true, false, DecisionPass},
		{"a deleted companion", []string{"src/a.go", "test/gone.go"}, true, false, DecisionBlock},
		{"one of each", []string{"src/a.go", "test/gone.go", "test/kept.go"}, true, false, DecisionPass},
		{"both sides deleted", []string{"src/gone.go", "test/gone.go"}, true, false, DecisionPass},
		{"a question about paths that need not exist", []string{"src/a.go", "test/gone.go"}, false, false, DecisionPass},
		{"a revision that is not checked out", []string{"src/a.go", "test/gone.go"}, true, true, DecisionPass},
		{"its own companion", []string{"lib/a.go", "lib/a_test.go"}, true, false, DecisionPass},
		{"its own companion deleted", []string{"lib/b.go", "lib/b_test.go", "lib/a.go"}, true, false, DecisionBlock},
		{"both of one owner deleted", []string{"lib/b.go", "lib/b_test.go"}, true, false, DecisionPass},
	} {
		inputs := Empty()
		inputs.WritePaths, inputs.OtherRevision = test.writes, test.other
		if test.git {
			inputs.GitPaths = map[string]struct{}{}
			for _, path := range test.writes {
				inputs.GitPaths[path] = struct{}{}
			}
		}
		report, err := CheckRepoPolicy(repo, inputs)
		if err != nil || report.Decision != test.want {
			t.Errorf("%s: %v, decision %s, want %s", test.name, err, report.Decision, test.want)
		}
	}
	if err := os.Remove(filepath.Join(repo, "lib", "a_test.go")); err != nil {
		t.Fatal(err)
	}
	inputs := Empty()
	inputs.WritePaths = []string{"lib/a.go", "lib/a_test.go"}
	inputs.GitPaths = map[string]struct{}{"lib/a.go": {}, "lib/a_test.go": {}}
	if report, err := CheckRepoPolicy(repo, inputs); err != nil || report.Decision != DecisionBlock {
		t.Errorf("the test of a changed owner deleted: %v, %s", err, report.Decision)
	}
}
