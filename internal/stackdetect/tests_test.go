package stackdetect

import (
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func detectTestsIn(t *testing.T, files map[string]string) TestPlan {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		writeDetectionFile(t, root, name, body)
	}
	detection, err := Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	return DetectTests(root, detection)
}

func TestDetectTestsFindsTheUsualCommandOfEachStack(t *testing.T) {
	const npm = `{"scripts":{"test":"SCRIPT"}}`
	lock := func(script string) map[string]string {
		return map[string]string{"package.json": strings.Replace(npm, "SCRIPT", script, 1), "package-lock.json": "{}"}
	}
	for _, test := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"vitest", lock("vitest"), []string{"npm test", "npm run test", "npx vitest run"}},
		{"jest with options", lock("jest --ci"), []string{"npm test", "npm run test", "npx jest --ci"}},
		{"a script with more than one command", lock("tsc && jest"), []string{"npm test", "npm run test"}},
		{"a script with a variable", lock("NODE_OPTIONS=x jest"), []string{"npm test", "npm run test"}},
		{"maven", map[string]string{"pom.xml": "<project/>"}, []string{"mvn test", "mvn verify"}},
		{"gradle", map[string]string{"build.gradle.kts": ""}, []string{"gradle test", "gradle check", "gradle build"}},
		{"solution of the new format", map[string]string{"A.slnx": "<Solution/>"}, []string{"dotnet test"}},
		{"phpunit", map[string]string{"composer.json": "{}", "phpunit.xml": ""}, []string{"vendor/bin/phpunit", "./vendor/bin/phpunit"}},
		{"rspec", map[string]string{"Gemfile": "", ".rspec": ""}, []string{"bundle exec rspec", "rspec", "bin/rspec"}},
		{"rails", map[string]string{"Gemfile": "", "bin/rails": "", "test/a_test.rb": ""}, []string{"bin/rails test", "rails test", "bundle exec rails test"}},
		{"swift", map[string]string{"Package.swift": "", "Tests/ATests/a.swift": ""}, []string{"swift test"}},
		{"flutter", map[string]string{"pubspec.yaml": "dev_dependencies:\n  flutter_test:\n", "test/a_test.dart": ""}, []string{"flutter test"}},
		{"deno", map[string]string{"deno.json": `{"tasks":{"test":"deno test"}}`}, []string{"deno task test"}},
		{"pytest by its test files", map[string]string{"tests/test_a.py": "def test_a():\n    pass\n"}, []string{"pytest", "python -m pytest", "python3 -m pytest"}},
		{"unittest", map[string]string{"test_a.py": "import unittest\n"}, []string{"python -m unittest", "python3 -m unittest"}},
		{"django", map[string]string{"requirements.txt": "django\n", "manage.py": "from django.core import management\n"}, []string{"python manage.py test", "python3 manage.py test"}},
		{"make with several targets", map[string]string{"Makefile": ".PHONY: test\ncheck test:\n\t./t\n"}, []string{"make test"}},
		{"make check", map[string]string{"GNUmakefile": "check:\n\t./t\n"}, []string{"make check"}},
		{"a make variable", map[string]string{"Makefile": "test := 1\n"}, nil},
		{"make calls the detected command", map[string]string{"go.mod": "module x\n", "Makefile": "test: vet\n\t@go test -race ./...\n"}, []string{"go test ./...", "make test"}},
		{"make calls less", map[string]string{"go.mod": "module x\n", "Makefile": "test:\n\tgo test ./cmd\n"}, []string{"go test ./..."}},
		{"make hides a failure", map[string]string{"go.mod": "module x\n", "Makefile": "test:\n\t-go test ./...\n"}, []string{"go test ./..."}},
		{"just", map[string]string{"justfile": "test:\n    ./t\n"}, []string{"just test"}},
		{"documentation", map[string]string{"README.md": "x"}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan := detectTestsIn(t, test.files)
			var got []string
			if len(plan.Commands) > 0 {
				got = plan.Commands[0].Commands
			}
			if len(plan.Commands) > 1 || !slices.Equal(got, test.want) || (got == nil) != (len(plan.Notes) > 0) {
				t.Fatalf("plan: %+v, want %q", plan, test.want)
			}
		})
	}
}

func TestDetectTestsNamesALikelyCommand(t *testing.T) {
	for want, files := range map[string]map[string]string{
		"npm test":               {"package.json": `{"scripts":{"test":"jest"}}`},
		"pnpm run test:unit":     {"package.json": `{"scripts":{"test:unit":"jest"}}`, "pnpm-lock.yaml": ""},
		"ctest --test-dir build": {"CMakeLists.txt": "enable_testing()\n"},
	} {
		if plan := detectTestsIn(t, files); plan.Example != want || len(plan.Commands) > 0 {
			t.Errorf("plan %+v, want example %q", plan, want)
		}
	}
}

// A named command may test languages that detection does not know, so what was
// detected never narrows the rule.
func TestExplicitTestsCoverUndetectedLanguages(t *testing.T) {
	command := ExplicitTests("ctest", Result{Stacks: []string{"cpp", "python"}})
	for _, glob := range append(slices.Clone(testGlobs["make"]), testGlobs["python"]...) {
		if !slices.Contains(command.WhenPaths, glob) {
			t.Errorf("rule for a named command misses %s", glob)
		}
	}
}

func TestDetectLeavesOtherCheckoutsAlone(t *testing.T) {
	plan := detectTestsIn(t, map[string]string{
		"go.mod":                           "module x\n",
		".claude/worktrees/feature/.git":   "gitdir: ../../../.git/worktrees/feature\n",
		".claude/worktrees/feature/go.mod": "module x\n",
		"clones/other/.git/HEAD":           "ref: refs/heads/main\n",
		"clones/other/package.json":        `{"scripts":{"test":"jest"}}`,
		"clones/other/package-lock.json":   "{}",
	})
	if len(plan.Commands) != 1 || plan.Commands[0].Commands[0] != "go test ./..." || len(plan.Notes) > 0 {
		t.Fatalf("plan: %+v", plan)
	}
}

func TestDetectForSetupReadsTheTopOfAVeryLargeRepository(t *testing.T) {
	root := t.TempDir()
	writeDetectionFile(t, root, "go.mod", "module x\n")
	writeDetectionFile(t, root, "web/package.json", "{}")
	for file := range 40 {
		writeDetectionFile(t, root, filepath.Join("data", "deep", strconv.Itoa(file)+".txt"), "")
	}
	const budget = 20
	if _, err := detect(root, maxDepth, budget); !errors.Is(err, errEntryBudget) {
		t.Fatalf("the repository does not exceed the budget: %v", err)
	}
	result, err := detectForSetup(root, budget)
	if err != nil || !slices.Equal(result.Stacks, []string{"go", "javascript"}) || len(result.Ambiguities) != 1 {
		t.Fatalf("result: %+v, %v", result, err)
	}
}
