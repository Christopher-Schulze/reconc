package stackdetect

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bmatcuk/doublestar/v4"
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
		{"zig", map[string]string{"build.zig": "const test_step = b.step(\"test\", \"Run the tests\");\n"}, []string{"zig build test"}},
		{"zig without a test step", map[string]string{"build.zig": "b.installArtifact(exe);\n"}, nil},
		{"elixir", map[string]string{"mix.exs": "", "test/a_test.exs": ""}, []string{"mix test"}},
		{"elixir without tests", map[string]string{"mix.exs": ""}, nil},
		{"many lockfiles before the one of the root", manyLockfiles(12), []string{"npm test", "npm run test"}},
		{"swift", map[string]string{"Package.swift": "", "Tests/ATests/a.swift": ""}, []string{"swift test"}},
		{"flutter", map[string]string{"pubspec.yaml": "dev_dependencies:\n  flutter_test:\n", "test/a_test.dart": ""}, []string{"flutter test"}},
		{"deno", map[string]string{"deno.json": `{"tasks":{"test":"deno test"}}`}, []string{"deno task test"}},
		{"pytest by its test files", map[string]string{"setup.py": "", "tests/test_a.py": "def test_a():\n    pass\n"}, []string{"pytest", "python -m pytest", "python3 -m pytest"}},
		{"unittest", map[string]string{"setup.py": "", "test_a.py": "import unittest\n"}, []string{"python -m unittest", "python3 -m unittest"}},
		{"a script that looks like a test", map[string]string{"test_connection.py": "def test_connection():\n    pass\n"}, nil},
		{"django", map[string]string{"requirements.txt": "django\n", "manage.py": "from django.core import management\n"}, []string{"python manage.py test", "python3 manage.py test"}},
		{"make with several targets", map[string]string{"Makefile": ".PHONY: test\ncheck test:\n\t./t\n"}, []string{"make test"}},
		{"make check may only lint", map[string]string{"GNUmakefile": "check:\n\t./t\n"}, nil},
		{"make tests another directory", map[string]string{"go.mod": "module x\n", "Makefile": "test:\n\tcd tools && \\\n\tgo test ./...\n"}, []string{"go test ./..."}},
		{"make can skip the tests", map[string]string{"go.mod": "module x\n", "Makefile": "test:\n\t[ -n \"$(SKIP)\" ] || \\\n\tgo test ./...\n"}, []string{"go test ./..."}},
		{"make ignores failures", map[string]string{"go.mod": "module x\n", "Makefile": ".IGNORE:\ntest:\n\tgo test ./...\n"}, []string{"go test ./..."}},
		{"make runs one shell", map[string]string{"go.mod": "module x\n", "Makefile": ".ONESHELL:\ntest:\n\tgo test ./...\n\techo done\n"}, []string{"go test ./..."}},
		{"task", map[string]string{"Taskfile.yml": "version: 3\ntasks:\n  test:\n    cmds: [./t]\n"}, []string{"task test"}},
		{"a variable of task", map[string]string{"Taskfile.yml": "vars:\n  test: x\ntasks:\n  build: ls\n"}, nil},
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

func manyLockfiles(count int) map[string]string {
	files := map[string]string{"package.json": `{"scripts":{"test":"tsc && jest"}}`, "package-lock.json": "{}"}
	for index := range count {
		files[fmt.Sprintf("examples/e%02d/package.json", index)] = "{}"
		files[fmt.Sprintf("examples/e%02d/package-lock.json", index)] = "{}"
	}
	return files
}

// A project below the root whose tests no rule asks for is named with its command.
func TestDetectTestsNamesUncoveredProjects(t *testing.T) {
	frontend := map[string]string{"web/package.json": `{"scripts":{"test":"tsc && jest"}}`, "web/package-lock.json": "{}"}
	for _, test := range []struct {
		name     string
		files    map[string]string
		commands int
		notes    []string
		example  string
	}{
		{name: "maven beside a frontend", files: map[string]string{"api/pom.xml": "", "api/core/pom.xml": ""}, commands: 1, notes: []string{"api/pom.xml (`cd api && mvn test` needs a rule of its own in .reconc.yml)"}},
		{name: "dotnet beside a frontend", files: map[string]string{"api/Api.csproj": ""}, commands: 1, notes: []string{"api/Api.csproj (`cd api && dotnet test` needs a rule of its own in .reconc.yml)"}},
		{name: "modules of a root project", files: map[string]string{"pom.xml": "", "core/pom.xml": ""}, commands: 2},
		{name: "examples", files: map[string]string{"examples/a/pom.xml": ""}, commands: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			maps.Copy(test.files, frontend)
			if plan := detectTestsIn(t, test.files); len(plan.Commands) != test.commands || !slices.Equal(plan.Notes, test.notes) {
				t.Fatalf("plan: %+v", plan)
			}
		})
	}
	plan := detectTestsIn(t, map[string]string{"backend/pom.xml": ""})
	if len(plan.Commands) != 0 || plan.Example != "cd backend && mvn test" || len(plan.Notes) != 1 || !strings.Contains(plan.Notes[0], "only in backend/pom.xml") {
		t.Fatalf("a project only below the root: %+v", plan)
	}
}

func TestDetectTestsNamesALikelyCommand(t *testing.T) {
	for want, files := range map[string]map[string]string{
		"npm test":               {"package.json": `{"scripts":{"test":"jest"}}`},
		"pnpm run test:unit":     {"package.json": `{"scripts":{"test:unit":"jest"}}`, "pnpm-lock.yaml": ""},
		"ctest --test-dir build": {"CMakeLists.txt": "enable_testing()\n"},
		"make check":             {"Makefile": "check:\n\truff check .\n"},
		"pytest":                 {"test_connection.py": "def test_connection():\n    pass\n"},
	} {
		if plan := detectTestsIn(t, files); plan.Example != want || len(plan.Commands) > 0 {
			t.Errorf("plan %+v, want example %q", plan, want)
		}
	}
}

// A named command may test any language, so its rule covers whatever a detected
// one would, and languages that detection does not know.
func TestExplicitTestsCoverEveryLanguage(t *testing.T) {
	command := ExplicitTests("ctest")
	covers := func(file string) bool {
		return slices.ContainsFunc(command.WhenPaths, func(glob string) bool { return doublestar.MatchUnvalidated(glob, file) })
	}
	files := []string{"a/Main.hs", "a.jl", "core.clj", "x.nim", "s.R", "main.tf", "a.proto", "app.tsx", "lib/w.dart"}
	for _, globs := range testGlobs {
		for _, glob := range globs {
			glob = strings.NewReplacer("**", "dir", "*", "x").Replace(glob)
			before, rest, braces := strings.Cut(glob, "{")
			if !braces {
				files = append(files, glob)
				continue
			}
			names, after, _ := strings.Cut(rest, "}")
			for name := range strings.SplitSeq(names, ",") {
				files = append(files, before+name+after)
			}
		}
	}
	for _, file := range files {
		if !covers(file) {
			t.Errorf("a change of %s does not ask for the named command", file)
		}
	}
	if covers("README.md") || covers("docs/a.txt") {
		t.Error("documentation asks for the named command")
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
	for file := range 40 {
		writeDetectionFile(t, root, filepath.Join("images", strconv.Itoa(file)+".png"), "")
	}
	result, err = detectForSetup(root, budget)
	if err != nil || !slices.Equal(result.Stacks, []string{"go"}) || len(result.Ambiguities) != 1 {
		t.Fatalf("result with a full subdirectory: %+v, %v", result, err)
	}
}
