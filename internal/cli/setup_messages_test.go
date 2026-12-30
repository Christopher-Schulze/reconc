package cli

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/runtime"
)

func TestInitCoversNestedGoModulesAndSkipsTestData(t *testing.T) {
	lab, _ := newInitLab(t, map[string]string{
		"go.mod": "module x\n\ngo 1.24\n", "a.go": "package x\n", "sub/go.mod": "module x/sub\n\ngo 1.24\n", "sub/b.go": "package sub\n",
		"testdata/broken/go.mod": "module broken\n", "examples/one/go.mod": "module one\n",
	})
	policy := lab.policy()
	if !strings.Contains(policy, `"go test ./..."`) || !strings.Contains(policy, `"cd sub && go test ./..."`) || strings.Contains(policy, "broken") || strings.Contains(policy, "examples") {
		t.Fatalf("policy:\n%s", policy)
	}
	lab.start()
	lab.edit("sub/b.go", "package sub\n\n")
	lab.bash("go test ./...", nil)
	lab.expect(false)
	lab.bash("cd sub && go test ./...", nil)
	lab.expect(true)
}

func TestInitNamesNestedPackagesItCannotProve(t *testing.T) {
	_, output := newInitLab(t, map[string]string{"package.json": npmManifest, "package-lock.json": "{}", "web/package.json": npmManifest, "web/package-lock.json": "{}"})
	if !strings.Contains(output, "may not run the tests in web") {
		t.Fatalf("output:\n%s", output)
	}
}

func TestInitAddsTestsToTheRecordedPolicy(t *testing.T) {
	lab, output := newInitLab(t, map[string]string{"package.json": npmManifest, "a.js": "base\n"})
	if !strings.Contains(output, "--tests") {
		t.Fatalf("output:\n%s", output)
	}
	lab.write(".reconc.yml", "# ours\n"+lab.policy())
	lab.sh("git add -A && git commit -qnm ours")
	if output := lab.init("--tests", "npm test"); !strings.Contains(output, "Tests: `npm test` must pass before an agent may finish.") {
		t.Fatalf("the output does not name the new rule:\n%s", output)
	}
	if policy := lab.policy(); !strings.HasPrefix(policy, "# ours\n") || strings.Count(policy, "require_command_success") != 1 {
		t.Fatalf("policy:\n%s", policy)
	}
	lab.start()
	lab.edit("a.js", "changed\n")
	lab.expect(false)
	lab.bash("npm test", nil)
	lab.expect(true)
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"init", lab.repo, "--tests", "other"}, "test", &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "edit the rule") {
		t.Fatalf("a second command: %v", err)
	}
}

func TestCommandsNameInitInARepositoryWithoutReconc(t *testing.T) {
	for _, entry := range []string{"", "AGENTS.md"} {
		repo := t.TempDir()
		if entry != "" {
			if err := os.WriteFile(repo+"/"+entry, []byte("notes\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, command := range []string{"status", "next", "done", "check"} {
			var stdout, stderr bytes.Buffer
			err := Run([]string{command, repo}, "test", &stdout, &stderr)
			output := stdout.String() + stderr.String()
			if err != nil {
				output += err.Error()
			}
			if !strings.Contains(output, "reconc init") || strings.Contains(output, "reconc refresh") {
				t.Errorf("%s with %q:\n%s", command, entry, output)
			}
		}
	}
}

// The runtime package cannot import the generators.
func TestGeneratedAdaptersAreTheGeneratedScripts(t *testing.T) {
	var scripts []string
	for _, platform := range hooks.Platforms() {
		if strings.HasSuffix(platform.TargetPath, ".js") || strings.HasSuffix(platform.TargetPath, ".ts") {
			scripts = append(scripts, platform.TargetPath)
		}
	}
	slices.Sort(scripts)
	if !slices.Equal(scripts, runtime.GeneratedAdapters) {
		t.Fatalf("generated scripts %v, exempted %v", scripts, runtime.GeneratedAdapters)
	}
}

func TestAnInstalledAdapterAsksForNoTests(t *testing.T) {
	lab, _ := newInitLab(t, map[string]string{"package.json": npmManifest, "package-lock.json": "{}", "a.js": "base\n"})
	var stdout, stderr bytes.Buffer
	if err := Run([]string{"hook", "install", "opencode", lab.repo}, "test", &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	lab.start()
	lab.bash("echo '// newer' >> .opencode/plugins/reconc.js", nil)
	lab.expect(true)
	lab.edit("a.js", "changed\n")
	lab.expect(false)
}
