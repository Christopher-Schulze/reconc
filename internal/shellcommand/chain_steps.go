package shellcommand

import (
	"path"
	"slices"
	"strings"
	"sync"

	"mvdan.cc/sh/v3/syntax"
)

// steadyPrograms read, build, check, format or test. None of them puts an
// earlier version of a file back.
var steadyPrograms = programSet(`
	cd echo printf true false : test [ pwd date sleep which type uname whoami hostname kill pkill lsof
	ls cat bat head tail less more wc stat file du df tree fd rg grep egrep fgrep ag ack uniq cut tr diff cmp comm jq
	basename dirname realpath readlink mkdir column nl printenv shasum sha256sum md5sum
	go gofmt goimports staticcheck golangci-lint govulncheck gotestsum ginkgo
	cargo rustfmt cross
	npm pnpm yarn bun tsc eslint prettier biome oxlint vite webpack rollup esbuild turbo nx lerna
	jest vitest mocha ava tap playwright cypress
	pytest py.test unittest compileall venv build tox nox ruff black isort flake8 pylint mypy pyright bandit coverage pip pip3 uv poetry pdm hatch pipenv
	make gmake just task cmake ctest ninja meson gradle gradlew mvn mvnw bazel sbt
	dotnet swift swiftlint swiftformat xcodebuild mix rake rubocop rspec composer phpunit pest phpstan zig flutter dart
	shellcheck shfmt hadolint bats docker docker-compose podman gh glab reconc`)

// unsteadySubcommands start another program or replace files.
var unsteadySubcommands = map[string][]string{
	"go": {"run", "generate"}, "cargo": {"run"}, "swift": {"run"}, "dotnet": {"run"}, "zig": {"run"}, "dart": {"run"},
	"npm": {"exec", "x"}, "pnpm": {"exec", "dlx"}, "yarn": {"exec", "dlx", "node"}, "bun": {"x", "exec"},
	"uv": {"run"}, "poetry": {"run"}, "pdm": {"run"}, "hatch": {"run"}, "pipenv": {"run"}, "coverage": {"run"},
	"docker": {"run", "exec", "cp"}, "podman": {"run", "exec", "cp"}, "docker-compose": {"run", "exec", "cp"},
}

// steadyGitCommands leave the files of the working tree alone.
var steadyGitCommands = programSet(`add commit push fetch status diff log show rev-parse rev-list ls-files ls-tree branch tag describe
	blame remote config grep merge-base cat-file shortlog reflog`)

func programSet(names string) func() map[string]struct{} {
	return sync.OnceValue(func() map[string]struct{} {
		set := map[string]struct{}{}
		for name := range strings.FieldsSeq(names) {
			set[name] = struct{}{}
		}
		return set
	})
}

// steady reports whether a step of a chain, with everything it starts, is known
// not to exchange files. A program it does not know may do anything.
func steady(statement *syntax.Stmt) bool {
	known := true
	syntax.Walk(statement, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.CallExpr:
			known = known && steadyCall(node)
		case *syntax.Redirect:
			known = known && !unsteadyRedirect(node)
		}
		return known
	})
	return known
}

func steadyCall(call *syntax.CallExpr) bool {
	const computed = "\x00"
	words := make([]string, 0, len(call.Args))
	for _, word := range call.Args {
		value, static := staticWordParts(word.Parts)
		if !static {
			value = computed
		}
		words = append(words, value)
	}
	if len(words) == 0 {
		return len(call.Assigns) > 0
	}
	if activatesEnvironment(words) {
		return true
	}
	words = Unwrap(words)
	if len(words) > 2 && (words[0] == "python" || words[0] == "python3") && words[1] == "-m" {
		words = words[2:]
	}
	if len(words) == 0 {
		return false
	}
	name := path.Base(words[0])
	if name == "git" {
		dynamic := make([]bool, len(words))
		for index, word := range words {
			dynamic[index] = word == computed
		}
		index, resolved := gitSubcommandIndex(Invocation{Words: words, DynamicWords: dynamic})
		if !resolved || index >= len(words) {
			return resolved
		}
		for position := 1; position < index; position++ {
			if words[position] == "-c" && harmlessGitSetting(words[position+1]) {
				position++
			} else if strings.HasPrefix(words[position], "-c") || strings.HasPrefix(words[position], "--config-env") {
				// A setting can name hooks and other programs.
				return false
			}
		}
		_, known := steadyGitCommands()[words[index]]
		return known
	}
	if _, known := steadyPrograms()[name]; !known {
		return false
	}
	return len(words) == 1 || words[1] != computed && !slices.Contains(unsteadySubcommands[name], words[1])
}

func harmlessGitSetting(setting string) bool {
	section, _, _ := strings.Cut(strings.ToLower(setting), ".")
	return section == "user" || section == "color" || section == "advice" || section == "commit" || section == "push"
}

// unsteadyRedirect reports a redirect that may write a file of a repository.
func unsteadyRedirect(redirect *syntax.Redirect) bool {
	switch redirect.Op {
	case syntax.DplIn, syntax.RdrIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		return false
	}
	target, static := staticWordParts(redirect.Word.Parts)
	if redirect.Op == syntax.DplOut && static && strings.Trim(target, "0123456789-") == "" {
		return false
	}
	return !static || target != "/dev/null" && path.Dir(target) != "/tmp"
}
