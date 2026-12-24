package stackdetect

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"reconc.dev/reconc/internal/boundedio"
)

// maxTestModules bounds the rules a repository without a root module gets.
const maxTestModules = 4

// TestCommand is how one stack of a repository runs its tests. Commands are
// equal spellings; the first one is the canonical command.
type TestCommand struct {
	Stack     string   `json:"stack"`
	Root      string   `json:"root"`
	Commands  []string `json:"commands"`
	WhenPaths []string `json:"when_paths"`
	Evidence  string   `json:"evidence"`
	// Cover is "dependents" when the packages of a workspace are tested one by
	// one and no root command speaks for all of them.
	Cover string `json:"cover,omitempty"`
}

// TestPlan holds the detected test commands and, for a stack without one, the
// reason.
type TestPlan struct {
	Commands []TestCommand
	Notes    []string
}

// Test globs name what can change a test result: sources, tests and dependency
// manifests, never documentation.
var testGlobs = map[string][]string{
	"go":         {"**/*.go", "**/go.mod", "**/go.sum", "**/testdata/**"},
	"rust":       {"**/*.rs", "**/Cargo.toml", "**/Cargo.lock"},
	"javascript": {"**/*.{js,jsx,ts,tsx,mjs,cjs,mts,cts,vue,svelte}", "**/package.json", "**/{package-lock.json,npm-shrinkwrap.json,pnpm-lock.yaml,yarn.lock,bun.lock,bun.lockb}", "**/__snapshots__/**"},
	"python":     {"**/*.py", "**/pyproject.toml", "**/{setup.cfg,tox.ini,pytest.ini}", "**/requirements*.txt", "**/{uv.lock,poetry.lock}"},
	"java":       {"**/*.{java,kt,kts,groovy,gradle,scala}", "**/pom.xml"},
	"csharp":     {"**/*.{cs,fs,vb,razor,csproj,fsproj,vbproj,sln}"},
	"elixir":     {"**/*.{ex,exs,eex,heex}", "**/mix.lock"},
	"php":        {"**/*.php", "**/composer.json", "**/composer.lock"},
	"zig":        {"**/*.zig", "**/*.zig.zon"},
	"make":       {"**/*.{c,cc,cpp,cxx,h,hh,hpp,hxx,m,mm,swift,rb,lua,pl,pm,sh,bash,zsh,ps1,sql,go,rs,py,js,ts,java,kt,php,cs,ex,exs,zig}", "**/{Makefile,CMakeLists.txt,meson.build}"},
}

// DetectTests derives the test command of every stack from the detection
// result and the manifests it names. It never runs a project command.
func DetectTests(root string, detection Result) TestPlan {
	probe := testProbe{root: root, detection: detection}
	plan := TestPlan{}
	for _, stack := range []string{"go", "rust", "javascript", "python"} {
		if command, found := probe.workspaceCommand(stack); found {
			plan.Commands = append(plan.Commands, command)
			continue
		}
		probe.addModules(&plan, stack)
	}
	if command := probe.rootCommand(); command.Stack != "" {
		plan.Commands = append(plan.Commands, command)
	}
	if len(plan.Commands) == 0 && makeTestTarget().Match(probe.read(".", "Makefile")) {
		plan.Commands = append(plan.Commands, TestCommand{
			Stack: "make", Root: ".", Commands: []string{"make test"}, WhenPaths: slices.Clone(testGlobs["make"]), Evidence: "Makefile",
		})
	}
	if len(plan.Commands) == 0 && len(plan.Notes) == 0 {
		plan.Notes = append(plan.Notes, "no test command detected")
	}
	return plan
}

// ExplicitTests scopes a command the user named to the detected stacks.
func ExplicitTests(command string, detection Result) TestCommand {
	globs := []string{}
	for _, stack := range detection.Stacks {
		for _, glob := range testGlobs[stack] {
			if !slices.Contains(globs, glob) {
				globs = append(globs, glob)
			}
		}
	}
	if len(globs) == 0 {
		globs = slices.Clone(testGlobs["make"])
	}
	return TestCommand{Stack: "custom", Root: ".", Commands: []string{command}, WhenPaths: globs, Evidence: "--tests"}
}

var makeTestTarget = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?m)^test[ \t]*:([^=]|$)`) })

type testProbe struct {
	root      string
	detection Result
}

// workspaceCommand returns the command that tests every package of a root
// workspace, unless the plain root command does so already. An unreadable
// workspace is left to the module detection, which names the problem.
func (probe testProbe) workspaceCommand(stack string) (TestCommand, bool) {
	program := map[string]string{"go": "go", "rust": "cargo", "javascript": "npm"}[stack]
	if program == "" {
		return TestCommand{}, false
	}
	workspace, err := LoadWorkspace(probe.root, ".", program)
	if err != nil || len(workspace.Packages) < 2 {
		return TestCommand{}, false
	}
	command := TestCommand{Stack: stack, Root: ".", WhenPaths: slices.Clone(testGlobs[stack]), Cover: "dependents"}
	switch stack {
	case "go":
		command.Evidence = "go.work"
		command.WhenPaths = append(command.WhenPaths, "**/go.work", "**/go.work.sum")
		command.Commands = []string{"go test work"}
	case "rust":
		if slices.Contains(workspace.virtual, "rust") && !workspace.defaults {
			return TestCommand{}, false
		}
		command.Evidence = "Cargo.toml"
		command.Commands = []string{"cargo test --workspace"}
		if probe.exists(".", ".config/nextest.toml") {
			command.Commands = append(command.Commands, "cargo nextest run --workspace")
		}
	case "javascript":
		root := slices.IndexFunc(workspace.Packages, func(one WorkspacePackage) bool { return one.Root == "." })
		untested := slices.ContainsFunc(workspace.Packages, func(one WorkspacePackage) bool { return one.Root != "." && one.Untested })
		tested := slices.ContainsFunc(workspace.Packages, func(one WorkspacePackage) bool { return one.Root != "." && !one.Untested })
		if root < 0 || !workspace.Packages[root].Untested || !tested || len(workspace.managers) != 1 {
			return TestCommand{}, false
		}
		command.Evidence = "package.json"
		switch workspace.managers[0] {
		case "npm":
			command.Commands = []string{"npm test --workspaces --if-present"}
		case "pnpm":
			command.Evidence = "pnpm-workspace.yaml"
			command.WhenPaths = append(command.WhenPaths, "**/pnpm-workspace.yaml")
			command.Commands = []string{"pnpm -r test"}
		case "bun":
			command.Commands = []string{"bun run --filter '*' test"}
		case "yarn":
			switch {
			case probe.exists(".", ".yarnrc.yml"):
				command.Commands = []string{"yarn workspaces foreach -A run test"}
			case untested:
				// Yarn 1 fails when one package lacks the script.
				return TestCommand{}, false
			default:
				command.Commands = []string{"yarn workspaces run test"}
			}
		}
	}
	return command, true
}

// addModules prefers a root module, which speaks for the whole repository. Its
// tests do not reach a Go module in a subdirectory, so those get rules of their
// own; other nested packages are named, because only the root script knows them.
func (probe testProbe) addModules(plan *TestPlan, stack string) {
	found := []TestCommand{}
	reasons := []string{}
	var root *TestCommand
	for _, module := range probe.detection.Modules {
		if module.Stack != stack || testData(module.Root) {
			continue
		}
		commands, reason := probe.moduleCommands(module)
		if len(commands) == 0 {
			if reason != "" && !slices.Contains(reasons, reason) {
				reasons = append(reasons, reason)
			}
			continue
		}
		command := TestCommand{Stack: stack, Root: module.Root, Commands: commands, WhenPaths: slices.Clone(testGlobs[stack]), Evidence: module.Manifest}
		if module.Root == "." {
			root = &command
			continue
		}
		for index, text := range command.Commands {
			command.Commands[index] = "cd " + shellDirectory(module.Root) + " && " + text
		}
		for index, glob := range command.WhenPaths {
			command.WhenPaths[index] = escapeGlob(module.Root) + "/" + glob
		}
		found = append(found, command)
	}
	if root != nil {
		plan.Commands = append(plan.Commands, *root)
		if len(found) > 0 && (stack != "go" || len(found) >= maxTestModules) {
			names := make([]string, len(found))
			for index, command := range found {
				names[index] = command.Root
			}
			plan.Notes = append(plan.Notes, fmt.Sprintf("`%s` may not run the tests in %s", root.Commands[0], strings.Join(names[:min(len(names), maxTestModules)], ", ")))
		} else {
			plan.Commands = append(plan.Commands, found...)
		}
		return
	}
	switch {
	case len(found) > maxTestModules:
		plan.Notes = append(plan.Notes, fmt.Sprintf("%d %s modules have tests of their own", len(found), stack))
	case len(found) > 0:
		plan.Commands = append(plan.Commands, found...)
	default:
		plan.Notes = append(plan.Notes, reasons...)
	}
}

// testData reports a module that only serves as input of tests or as an example.
func testData(root string) bool {
	return slices.ContainsFunc(strings.Split(root, "/"), func(directory string) bool {
		return slices.Contains([]string{"testdata", "fixtures", "__fixtures__", "examples", "example", "vendor", "third_party"}, directory) || strings.HasPrefix(directory, "_")
	})
}

func (probe testProbe) moduleCommands(module Module) ([]string, string) {
	switch module.Stack {
	case "go":
		return []string{"go test ./..."}, ""
	case "rust":
		if module.WorkspaceRoot != "" && module.WorkspaceRoot != module.Root {
			return nil, ""
		}
		commands := []string{"cargo test"}
		if probe.exists(module.Root, ".config/nextest.toml") {
			commands = append(commands, "cargo nextest run")
		}
		return commands, ""
	case "javascript":
		return probe.packageCommands(module)
	case "python":
		if !probe.usesPytest(module.Root) {
			return nil, module.Manifest + " does not configure pytest"
		}
		commands := []string{"pytest", "python -m pytest", "python3 -m pytest"}
		if probe.exists(module.Root, "uv.lock") {
			commands = append([]string{"uv run pytest"}, commands...)
		} else if probe.exists(module.Root, "poetry.lock") {
			commands = append([]string{"poetry run pytest"}, commands...)
		}
		return commands, ""
	}
	return nil, ""
}

func (probe testProbe) packageCommands(module Module) ([]string, string) {
	var manifest struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(probe.read(module.Root, "package.json"), &manifest); err != nil {
		return nil, module.Manifest + " is not readable JSON"
	}
	script := strings.TrimSpace(manifest.Scripts["test"])
	if script == "" || strings.Contains(script, "no test specified") {
		return nil, module.Manifest + " has no test script"
	}
	managers := probe.nodeManagers(module.Root)
	if len(managers) == 0 && module.Root != "." {
		managers = probe.nodeManagers(".")
	}
	switch len(managers) {
	case 0:
		return nil, module.Manifest + " names no package manager and has no lockfile"
	case 1:
	default:
		return nil, module.Manifest + " has several package managers: " + strings.Join(managers, ", ")
	}
	manager := managers[0]
	if manager != "bun" {
		return []string{manager + " test", manager + " run test"}, ""
	}
	// `bun test` is Bun's own runner, so it equals the script only if the
	// script calls it.
	if strings.HasPrefix(script, "bun test") {
		return []string{"bun run test", "bun test"}, ""
	}
	return []string{"bun run test"}, ""
}

func (probe testProbe) nodeManagers(directory string) []string {
	managers := []string{}
	for _, manager := range []string{"bun", "npm", "pnpm", "yarn"} {
		for _, evidence := range probe.detection.PackageManagers[manager] {
			if path.Dir(evidence) == directory {
				managers = append(managers, manager)
				break
			}
		}
	}
	return managers
}

func (probe testProbe) usesPytest(directory string) bool {
	return probe.exists(directory, "pytest.ini") || probe.exists(directory, "conftest.py") || probe.exists(directory, "tests/conftest.py") ||
		strings.Contains(string(probe.read(directory, "pyproject.toml")), "pytest") ||
		strings.Contains(string(probe.read(directory, "setup.cfg")), "[tool:pytest]") ||
		strings.Contains(string(probe.read(directory, "tox.ini")), "[pytest]") ||
		strings.Contains(string(probe.read(directory, "requirements.txt")), "pytest") ||
		strings.Contains(string(probe.read(directory, "requirements-dev.txt")), "pytest")
}

// rootCommand covers the stacks whose build tool names one test command at the
// repository root.
func (probe testProbe) rootCommand() TestCommand {
	command := func(stack, evidence, text string) TestCommand {
		return TestCommand{Stack: stack, Root: ".", Commands: []string{text}, WhenPaths: slices.Clone(testGlobs[stack]), Evidence: evidence}
	}
	switch {
	case probe.exists(".", "gradlew"):
		return command("java", "gradlew", "./gradlew test")
	case probe.exists(".", "mvnw"):
		return command("java", "mvnw", "./mvnw test")
	case probe.exists(".", "mix.exs"):
		return command("elixir", "mix.exs", "mix test")
	case probe.exists(".", "build.zig"):
		return command("zig", "build.zig", "zig build test")
	}
	for _, pattern := range []string{"*.sln", "*.csproj"} {
		// Glob fails only on a malformed pattern, and these are constant.
		if matches, _ := filepath.Glob(filepath.Join(probe.root, pattern)); len(matches) > 0 {
			return command("csharp", filepath.Base(matches[0]), "dotnet test")
		}
	}
	var composer struct {
		Scripts map[string]json.RawMessage `json:"scripts"`
	}
	if json.Unmarshal(probe.read(".", "composer.json"), &composer) == nil && len(composer.Scripts["test"]) > 0 {
		return command("php", "composer.json", "composer test")
	}
	return TestCommand{}
}

func (probe testProbe) exists(directory, name string) bool {
	return regularFile(filepath.Join(probe.root, filepath.FromSlash(directory), filepath.FromSlash(name)))
}

// read returns nothing for a file that is absent, unsafe or too large; it then
// is no evidence.
func (probe testProbe) read(directory, name string) []byte {
	body, err := boundedio.ReadRegularFile(filepath.Join(probe.root, filepath.FromSlash(directory), name), maxPackageJSONBytes)
	if err != nil {
		return nil
	}
	return body
}

func shellDirectory(directory string) string {
	if strings.IndexFunc(directory, func(char rune) bool {
		return !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("/._-+@", char))
	}) < 0 {
		return directory
	}
	return "'" + strings.ReplaceAll(directory, "'", `'"'"'`) + "'"
}

func escapeGlob(directory string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, "{", `\{`).Replace(directory)
}
