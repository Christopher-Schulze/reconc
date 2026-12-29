package challenge

import (
	"path"
	"slices"
	"strings"
)

// Group is the role of one changed file.
type Group uint8

const (
	// Code is taken back to its old version when the code is.
	Code Group = iota
	// Tests are taken back to their old version when the tests are.
	Tests
	// Support keeps its new version in every combination: dependencies and
	// build configuration would not match otherwise.
	Support
	// Documentation keeps its new version and needs no mention.
	Documentation
	// Mixed holds code and tests in one file.
	Mixed
)

// RustTestMarker starts a test module inside a Rust source file.
const RustTestMarker = "#[cfg(test)]"

var testDirectories = map[string]bool{
	"test": true, "tests": true, "testdata": true, "__tests__": true, "__snapshots__": true, "e2e": true,
}

// These names also stand for production code, such as the parser of a
// specification. They count unless the file is Go, whose tests have a name of
// their own, or lies in a directory for production code.
var (
	ambiguousTestDirectories = map[string]bool{"spec": true, "specs": true, "fixtures": true}
	productionDirectories    = map[string]bool{"src": true, "lib": true, "internal": true, "pkg": true, "cmd": true, "app": true}
)

var testNames = []string{
	"*_test.*", "test_*.*", "*.test.*", "*.spec.*", "*_spec.*", "*.bats", "*.snap", "conftest.py", "test.sh", "tests.sh", "tests.py",
	"*Test.java", "*Tests.java", "*Test.kt", "*Tests.cs", "*Test.cs", "*Test.php", "*Test.scala", "*Spec.scala",
}

var buildNames = []string{
	"go.mod", "go.sum", "go.work", "go.work.sum", "Cargo.toml", "Cargo.lock", "rust-toolchain*", "package.json", "package-lock.json",
	"npm-shrinkwrap.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "yarn.lock", "bun.lock", "bun.lockb", "bunfig.toml", "pyproject.toml",
	"setup.cfg", "setup.py", "requirements*.txt", "uv.lock", "poetry.lock", "pom.xml", "build.gradle*", "settings.gradle*",
	"gradle.properties", "*.csproj", "*.fsproj", "*.vbproj", "*.sln", "composer.json", "composer.lock", "mix.exs", "mix.lock", "*.zon",
	"build.zig", "Makefile", "*.mk", "CMakeLists.txt", "meson.build", "Dockerfile*", "tsconfig*.json", "jsconfig.json",
}

var supportNames = []string{"tox.ini", "pytest.ini", ".*"}

// BuildInput distinguishes dependency and build inputs from runner settings.
func BuildInput(name string) bool {
	return matchesAny(buildNames, path.Base(name)) || VendorManifest(name)
}

// programSettings are names of runner settings that a program also uses for its
// own. Among its sources they are code.
var (
	programSettings   = []string{"*.config.*"}
	sourceDirectories = map[string]bool{"src": true, "lib": true, "internal": true, "pkg": true, "cmd": true}
)

// VendorManifest is the list that go build checks against go.mod.
func VendorManifest(name string) bool {
	return path.Base(name) == "modules.txt" && path.Base(path.Dir(name)) == "vendor"
}

var documentationNames = []string{"*.md", "*.mdx", "*.rst", "*.adoc", "LICENSE*", "NOTICE*", "CHANGELOG*"}

// GroupOf names the role of a repository-relative slash path. contents are the
// old and the new version, empty where one does not exist.
func GroupOf(name string, contents ...[]byte) Group {
	base := path.Base(name)
	directories := strings.Split(path.Dir(name), "/")
	production := strings.HasSuffix(base, ".go")
	for _, directory := range directories {
		if testDirectories[directory] || ambiguousTestDirectories[directory] && !production {
			return Tests
		}
		production = production || productionDirectories[directory]
	}
	switch {
	case matchesAny(testNames, base):
		return Tests
	case matchesAny(documentationNames, base):
		return Documentation
	case matchesAny(programSettings, base):
		if slices.ContainsFunc(directories, func(directory string) bool { return sourceDirectories[directory] }) {
			return Code
		}
		return Support
	case BuildInput(name), matchesAny(supportNames, base), strings.HasPrefix(directories[0], ".") && directories[0] != ".":
		return Support
	}
	if strings.HasSuffix(base, ".rs") {
		for _, content := range contents {
			if strings.Contains(string(content), RustTestMarker) {
				return Mixed
			}
		}
	}
	return Code
}

func matchesAny(patterns []string, name string) bool {
	for _, pattern := range patterns {
		if matched, err := path.Match(pattern, name); err == nil && matched {
			return true
		}
	}
	return false
}
