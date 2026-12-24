package stackdetect

import (
	"path"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"reconc.dev/reconc/internal/shellcommand"
)

// RunsPackageTests reports whether a command calls a test runner whose
// workspace arguments are known, whatever packages they name.
func RunsPackageTests(command string) bool {
	return slices.ContainsFunc(shellcommand.SuccessfulCalls(command), func(call shellcommand.Call) bool {
		selection, known := parseTestCall(call)
		return known && selection.stack != ""
	})
}

// Covered returns the packages whose whole test suite ran if the command
// succeeded. known is false when no part of the command has a known meaning; a
// custom script can test everything or nothing. alone is false when another
// step of the command line can have failed instead.
func (workspace Workspace) Covered(command string) (covered PackageSet, known, alone bool) {
	covered, alone = PackageSet{}, true
	for _, call := range shellcommand.SuccessfulCalls(command) {
		selection, understood := parseTestCall(call)
		if !understood || call.Enclosed {
			continue
		}
		known, alone = true, alone && call.Alone
		for number, one := range workspace.Packages {
			if one.Stack == selection.stack && workspace.selects(selection, one) {
				covered[number] = true
			}
		}
	}
	return covered, known, alone
}

// testCall is what one test command selects.
type testCall struct {
	stack     string
	directory string
	// everything selects each package, members leaves out the root package.
	everything bool
	members    bool
	// below selects each package at or below the directory.
	below    bool
	packages []string
	excluded []string
}

func parseTestCall(call shellcommand.Call) (testCall, bool) {
	switch call.Words[0] {
	case "npm", "pnpm", "yarn", "bun":
		return parseNodeTest(call)
	case "cargo":
		return parseCargoTest(call)
	case "go":
		return parseGoTest(call)
	}
	return testCall{}, false
}

var nodeBareFlags = []string{
	"--if-present", "--silent", "-s", "--stream", "--parallel", "--aggregate-output", "--color", "--no-color",
	"--sequential", "--verbose", "--interlaced", "--topological", "--topological-dev", "-p", "-t", "-i", "-v", "-pt", "-pti", "-ptv", "-ptiv", "-piv", "-pi", "-pv",
}

func parseNodeTest(call shellcommand.Call) (testCall, bool) {
	manager, words := call.Words[0], call.Words[1:]
	selection := testCall{stack: "javascript", directory: call.Directory}
	unknown := testCall{}
	each := false
	if manager == "yarn" && len(words) > 1 {
		switch {
		case words[0] == "workspace":
			selection.packages, words = []string{words[1]}, words[2:]
		case words[0] == "workspaces" && (words[1] == "run" || words[1] == "foreach"):
			selection.everything, each = true, true
			selection.members, words = words[1] == "run", words[2:]
		}
	}
	script, passed := false, false
	for index := 0; index < len(words); index++ {
		word := words[index]
		if script {
			if word == "--" && !passed {
				passed = true
				continue
			}
			if shellcommand.NeutralScriptArgument(word) {
				continue
			}
			if passed || manager != "npm" || !strings.HasPrefix(word, "-") {
				return unknown, false
			}
			// npm reads its own options after the script name, too.
		}
		name, value, joined := strings.Cut(word, "=")
		take := func() bool {
			if !joined && index+1 < len(words) {
				index++
				value, joined = words[index], true
			}
			return joined && value != ""
		}
		switch {
		case word == "run" && !script:
		case (word == "test" || word == "t" && (manager == "npm" || manager == "pnpm")) && !script:
			script = true
			// `bun test` is Bun's own runner: it takes every test file below
			// the directory and knows no workspace.
			if manager == "bun" && !slices.Contains(words[:index], "run") {
				if len(selection.packages) > 0 {
					return unknown, false
				}
				selection.below = true
			}
		case manager == "npm" && (word == "--workspaces" || word == "-ws" || word == "--workspaces=true"):
			selection.everything, selection.members = true, true
		case manager == "npm" && word == "--include-workspace-root":
			selection.members = false
		case manager == "npm" && (name == "-w" || name == "--workspace"):
			if !take() {
				return unknown, false
			}
			// npm takes a name or a directory, also one above several packages.
			selection.packages = append(selection.packages, value, "./"+strings.TrimPrefix(value, "./")+"/**")
		case manager == "pnpm" && (word == "-r" || word == "--recursive"):
			selection.everything, selection.members = true, true
		case manager == "pnpm" && (word == "-w" || word == "--workspace-root"):
			selection.packages = append(selection.packages, "{.}")
		case (manager == "pnpm" || manager == "bun") && (name == "--filter" || name == "-F"):
			if !take() {
				return unknown, false
			}
			if excluded, negative := strings.CutPrefix(value, "!"); negative {
				selection.excluded = append(selection.excluded, excluded)
			} else {
				selection.packages = append(selection.packages, value)
			}
		case manager == "pnpm" && (name == "--workspace-concurrency" || name == "--reporter"):
			if !take() {
				return unknown, false
			}
		case each && (word == "-A" || word == "--all" || word == "-W" || word == "--worktree"):
		case each && (name == "-j" || name == "--jobs"):
			if !take() {
				return unknown, false
			}
		case slices.Contains(nodeBareFlags, word):
		default:
			return unknown, false
		}
	}
	for _, selector := range append(slices.Clone(selection.packages), selection.excluded...) {
		// Selectors by commit or by dependency need more than the manifests.
		if strings.ContainsAny(selector, "[]^") || strings.Contains(selector, "...") {
			return unknown, false
		}
	}
	if !script {
		return unknown, false
	}
	if len(selection.packages) > 0 {
		selection.everything = false
	} else if len(selection.excluded) > 0 {
		selection.everything, selection.members = true, true
	}
	return selection, true
}

func parseCargoTest(call shellcommand.Call) (testCall, bool) {
	rest, known := shellcommand.TestSelection(call.Words)
	selection := testCall{stack: "rust", directory: call.Directory}
	selection.everything = slices.Contains(call.Words, "--workspace") || slices.Contains(call.Words, "--all")
	for index := 0; known && index < len(rest); index++ {
		name, value, joined := strings.Cut(rest[index], "=")
		if !joined && index+1 < len(rest) {
			index++
			value = rest[index]
		}
		switch {
		case value == "":
			known = false
		case name == "-p" || name == "--package":
			selection.packages = append(selection.packages, value)
		case name == "--exclude":
			selection.excluded = append(selection.excluded, value)
		default:
			known = false
		}
	}
	return selection, known
}

func parseGoTest(call shellcommand.Call) (testCall, bool) {
	rest, known := shellcommand.TestSelection(call.Words)
	selection := testCall{stack: "go", directory: call.Directory}
	for _, pattern := range rest {
		if pattern == "work" {
			selection.everything = true
			continue
		}
		if strings.HasPrefix(pattern, "-") {
			return testCall{}, false
		}
		selection.packages = append(selection.packages, pattern)
	}
	return selection, known
}

// selects reports whether the call runs the whole suite of the package.
func (workspace Workspace) selects(call testCall, one WorkspacePackage) bool {
	if !within(workspace.Directory, call.directory) {
		return false
	}
	root := one.Root == workspace.Directory
	switch {
	case slices.ContainsFunc(call.excluded, func(name string) bool { return workspace.names(call, name, one) }):
		return false
	case call.below:
		return within(call.directory, one.Root)
	case call.everything:
		return !(root && call.members)
	case len(call.packages) > 0:
		return slices.ContainsFunc(call.packages, func(name string) bool { return workspace.names(call, name, one) })
	case call.stack == "go":
		return false
	case call.stack == "javascript" && call.directory == workspace.Directory:
		// The root script is the project's own test command.
		return true
	case call.stack == "rust" && call.directory == workspace.Directory && slices.Contains(workspace.virtual, "rust"):
		return !workspace.defaults
	}
	return workspace.owner(call.stack, path.Join(call.directory, "x")) >= 0 &&
		workspace.Packages[workspace.owner(call.stack, path.Join(call.directory, "x"))].Root == one.Root
}

// names reports whether one selector of the call names the package.
func (workspace Workspace) names(call testCall, selector string, one WorkspacePackage) bool {
	if call.stack == "go" {
		base, recursive := strings.CutSuffix(selector, "/...")
		if selector == "..." {
			return false
		}
		if !recursive {
			return false
		}
		if base == "." || base == ".." || strings.HasPrefix(base, "./") || strings.HasPrefix(base, "../") {
			return path.Join(call.directory, base) == one.Root
		}
		return base == one.Name
	}
	if directory, braces := strings.CutPrefix(selector, "{"); braces {
		return path.Join(call.directory, strings.TrimSuffix(directory, "}")) == one.Root
	}
	if strings.HasPrefix(selector, ".") {
		pattern := path.Join(escapeGlob(call.directory), selector)
		matched, err := doublestar.Match(pattern, one.Root)
		return err == nil && matched
	}
	if selector == one.Name {
		return true
	}
	if strings.Contains(selector, "*") {
		matched, err := path.Match(selector, one.Name)
		return selector == "*" || selector == "**" || err == nil && matched
	}
	// pnpm takes a name without its scope if it is unique.
	if call.stack == "javascript" && !strings.HasPrefix(selector, "@") && strings.HasSuffix(one.Name, "/"+selector) {
		count := 0
		for _, other := range workspace.Packages {
			if other.Name == selector {
				return false
			}
			if strings.HasSuffix(other.Name, "/"+selector) {
				count++
			}
		}
		return count == 1
	}
	return false
}

// TestCommand returns one command that runs the suites of the packages. It
// returns nothing when the package manager is unknown.
func (workspace Workspace) TestCommand(packages PackageSet) string {
	groups := map[string][]WorkspacePackage{}
	for number, one := range workspace.Packages {
		if packages[number] && !one.Untested {
			groups[one.Stack] = append(groups[one.Stack], one)
		}
	}
	var parts []string
	for _, stack := range []string{"javascript", "rust", "go"} {
		if len(groups[stack]) == 0 {
			continue
		}
		command := workspace.stackTestCommand(stack, groups[stack])
		if command == "" {
			return ""
		}
		parts = append(parts, command)
	}
	command := strings.Join(parts, " && ")
	if workspace.Directory != "." && command != "" {
		command = "cd " + shellDirectory(workspace.Directory) + " && " + command
	}
	return command
}

func (workspace Workspace) stackTestCommand(stack string, packages []WorkspacePackage) string {
	var names []string
	root := false
	for _, one := range packages {
		if one.Root == workspace.Directory && stack == "javascript" {
			root = true
			continue
		}
		name := shellDirectory(one.Name)
		if stack == "go" {
			relative := one.Root
			if workspace.Directory != "." {
				relative = strings.TrimPrefix(strings.TrimPrefix(one.Root, workspace.Directory), "/")
			}
			name = shellDirectory(path.Join(relative, "...")) // "." joins to "..."
			name = "./" + strings.TrimPrefix(name, "./")
		}
		names = append(names, name)
	}
	list := func(prefix, option, suffix string) string {
		return prefix + " " + option + strings.Join(names, " "+option) + suffix
	}
	switch stack {
	case "rust":
		return list("cargo test", "-p ", "")
	case "go":
		return list("go test", "", "")
	}
	if len(workspace.managers) != 1 {
		return ""
	}
	manager := workspace.managers[0]
	// The root script stands for the whole workspace.
	if root {
		if manager == "bun" {
			return "bun run test"
		}
		return manager + " test"
	}
	switch manager {
	case "npm":
		return list("npm test", "-w ", "")
	case "pnpm":
		return list("pnpm", "--filter ", " test")
	case "bun":
		return list("bun run", "--filter ", " test")
	}
	for index, name := range names {
		names[index] = "yarn workspace " + name + " test"
	}
	return strings.Join(names, " && ")
}
