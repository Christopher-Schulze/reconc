// Package shellcommand performs bounded, AST-based discovery of commands that
// a Bash-compatible shell string can execute. It covers compound commands,
// common command wrappers, nested shell -c/eval bodies, and command/process
// substitutions without executing or expanding untrusted input.
package shellcommand

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

const maxCommandBytes = 256 << 10

// IncompleteReason names why bounded analysis could not enumerate every
// command a shell string may execute. Enforcement callers fail closed on any
// reason other than IncompleteNone; the specific value lets them emit
// actionable remediation instead of a generic refusal.
type IncompleteReason string

const (
	// IncompleteNone means every executable position was resolved.
	IncompleteNone IncompleteReason = ""
	// IncompleteTooLarge means the command exceeded the analysis byte ceiling.
	IncompleteTooLarge IncompleteReason = "too_large"
	// IncompleteUnparsable means the string is not valid Bash syntax.
	IncompleteUnparsable IncompleteReason = "unparsable"
	// IncompleteHiddenText means that a shell can run a part of valid Bash syntax
	// that reads like text, or that shells disagree about its first word.
	IncompleteHiddenText IncompleteReason = "hidden_text"
	// IncompleteDynamicCommand means an executable position is produced by
	// expansion or substitution, so the binary that would run is unknown
	// without executing untrusted input.
	IncompleteDynamicCommand IncompleteReason = "dynamic_command"
	// IncompleteNestingDepth means nested shell bodies or substitutions
	// exceeded the caller's depth budget.
	IncompleteNestingDepth IncompleteReason = "nesting_depth"
	// IncompleteAnalysisState means analysis was called with a negative depth
	// budget or the AST walk reached an inconsistent internal state, so its
	// result cannot be trusted.
	IncompleteAnalysisState IncompleteReason = "analysis_state"
)

// Invocation is one executable command position. Source retains the command
// text used for policy matching; Words starts with the effective executable
// after supported wrappers such as env, sudo, command, exec, taskset,
// bwrap, unshare, nsenter, pkexec, busybox, and systemd-run.
type Invocation struct {
	Source       string
	Words        []string
	DynamicWords []bool
	// KnownParts says what is certain of the dynamic words. It is nil without
	// a dynamic word and otherwise has one entry per word.
	KnownParts []KnownPart
	// Forwarded marks a command that `reconc exec` or a package runner starts.
	// The invocation of that program in front of it stands for the same run.
	Forwarded bool
	// Wrappers are the programs in front of this one that only start it, such as
	// sudo, from the outermost on.
	Wrappers []string
	// EnvironmentChanged reports an assignment prefix (`VAR=x cmd`) or an
	// `env` wrapper: either can redirect what an otherwise read-only program
	// executes (GIT_EXTERNAL_DIFF, LD_PRELOAD, RIPGREP_CONFIG_PATH, ...).
	EnvironmentChanged bool
}

// KnownPart is what is certain of a dynamic word before the shell expands it.
type KnownPart struct {
	// Prefix starts the word, or its first field if it splits.
	Prefix string
	// Unsplit is true for a word that never becomes several arguments, but
	// perhaps none. Single is true if it is exactly one. Only an unsplit word
	// ends with Suffix.
	Unsplit, Single bool
	Suffix          string
	// Path is true for a path or a file name, which is never an option.
	Path bool
}

func (known KnownPart) couldBe(word string) bool {
	switch {
	case !strings.HasPrefix(word, known.Prefix) || known.Path && strings.HasPrefix(word, "-"):
		return false
	case known.Unsplit:
		return strings.HasSuffix(word, known.Suffix) && len(word) >= len(known.Prefix)+len(known.Suffix)
	}
	return true
}

// Dynamic reports a word that only the shell knows.
func (invocation Invocation) Dynamic(index int) bool {
	return index >= 0 && index < len(invocation.DynamicWords) && invocation.DynamicWords[index]
}

func (invocation Invocation) known(index int) KnownPart {
	if index < len(invocation.KnownParts) {
		return invocation.KnownParts[index]
	}
	return KnownPart{}
}

// CouldBe reports whether the word at index can be word when the command runs.
func (invocation Invocation) CouldBe(index int, word string) bool {
	if !invocation.Dynamic(index) {
		return invocation.Words[index] == word
	}
	return invocation.known(index).couldBe(word)
}

// CompiledExpectation is an immutable parse of one expected command. The
// runtime evaluator retains these values for one evaluation so nested
// invocation loops do not rebuild the same expected syntax tree.
type CompiledExpectation struct {
	invocations []Invocation
	complete    bool
	// gitSubcommand marks a `git <subcommand> ...` target, whose Git global
	// options the deny direction skips; it is decided once at compile time.
	gitSubcommand bool
	// operands and options are the words of a rule with options, whose place the
	// deny direction leaves open: `git push origin main --force`.
	operands Invocation
	options  []string
	// wrapper is the name of a command that only starts others, such as sudo.
	wrapper string
	// problem says why no rule can forbid the command as it is written.
	problem string
}

// parserState owns one non-concurrent mvdan parser for one bounded analysis.
// The dependency documents that Parser.Parse may be reused after a parse has
// finished, but not concurrently. Keeping the state local instead of pooling
// it also prevents parser-internal source buffers and AST allocation batches
// from outliving the command analysis that created them; only the bounded
// recentParses trees do.
type parserState struct {
	parser *syntax.Parser
	// turns counts the additional turns of loops analyzed so far. Nested texts
	// share it, so loops inside of them cannot multiply without bound.
	turns int
}

func newParserState() parserState {
	return parserState{}
}

var parseShellCommand = func(state *parserState, command, name string) (*syntax.File, error) {
	if state.parser == nil {
		// Most analyses find their text in recentParses.
		state.parser = syntax.NewParser(syntax.Variant(syntax.LangBash))
	}
	file, err := state.parser.Parse(strings.NewReader(command), name)
	// Bash allows a negated pipeline after time. Only reorder the keywords
	// where the parser stops at a bare !, never inside words or quotations.
	// Keep all operand offsets and bound the cost of parsing malformed input.
	source := command
	for attempts := 0; err != nil && attempts < 4; attempts++ {
		fault, ok := err.(syntax.ParseError)
		at := int(fault.Pos.Offset())
		if !ok || at >= len(source) || source[at] != '!' {
			break
		}
		before := strings.TrimRight(source[:at], " \t")
		start, timed := strings.CutSuffix(before, "time")
		if !timed || len(before) == at || len(start) > 0 && !strings.ContainsRune(" \t\n;|&(", rune(start[len(start)-1])) {
			break
		}
		source = start + "!" + source[len(before):at] + "time" + source[at+1:]
		file, err = state.parser.Parse(strings.NewReader(source), name)
	}
	if err == nil {
		err = hiddenText(file, command)
	}
	return file, err
}

// parse shares one parse of a command across the analyses a hook request runs
// on it, which otherwise each parse the same text. A shared tree is read-only:
// every analysis only walks or prints it.
func (state *parserState) parse(command, name string) (*syntax.File, error) {
	if len(command) > recentParseMaxBytes {
		return parseShellCommand(state, command, name)
	}
	if parsed, ok := recentParses.lookup(command); ok {
		return parsed.file, parsed.err
	}
	file, err := parseShellCommand(state, command, name)
	recentParses.store(parsedCommand{command: command, file: file, err: err})
	return file, err
}

// recentParseMaxBytes and recentParseEntries bound the syntax trees that
// outlive their analysis in recentParses.
const (
	recentParseMaxBytes = 64 << 10
	recentParseEntries  = 4
)

var recentParses parseCache

type parsedCommand struct {
	command string
	file    *syntax.File
	err     error
}

// parseCache keeps the most recently used parses, newest first.
type parseCache struct {
	mu      sync.Mutex
	entries []parsedCommand
}

func (cache *parseCache) lookup(command string) (parsedCommand, bool) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for index, entry := range cache.entries {
		if entry.command == command {
			copy(cache.entries[1:index+1], cache.entries[:index])
			cache.entries[0] = entry
			return entry, true
		}
	}
	return parsedCommand{}, false
}

func (cache *parseCache) store(parsed parsedCommand) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for _, entry := range cache.entries {
		if entry.command == parsed.command {
			return
		}
	}
	if len(cache.entries) < recentParseEntries {
		cache.entries = append(cache.entries, parsedCommand{})
	}
	copy(cache.entries[1:], cache.entries[:len(cache.entries)-1])
	cache.entries[0] = parsed
}

// CompileExpectation parses one expected command once using the supplied
// nesting budget. A malformed, dynamic, oversized, or otherwise incomplete
// command is retained as incomplete so Match preserves the existing
// fail-closed result without reparsing it.
func CompileExpectation(command string, maxDepth int) CompiledExpectation {
	invocations, reason := InvocationsWithReason(command, maxDepth)
	invocations = DirectInvocations(invocations)
	compiled := CompiledExpectation{complete: reason == IncompleteNone, problem: expectationProblem(command)}
	switch {
	case compiled.problem != "":
	case len(invocations) == 0 && StartsOthers(command):
		compiled.wrapper = strings.ToLower(baseName(strings.TrimSpace(command)))
	case len(invocations) == 0:
		compiled.problem = "names no program"
	default:
		// A rule that names a runner or a shell means that program, which stands in
		// front of what it starts.
		invocations, compiled.complete = invocations[:1], true
	}
	compiled.invocations = invocations
	if len(invocations) == 1 {
		words := invocations[0].Words
		compiled.gitSubcommand = len(words) > 1 && !strings.HasPrefix(words[1], "-") && baseName(words[0]) == "git"
		compiled.operands, compiled.options = splitOptions(invocations[0])
	}
	return compiled
}

// StartsOthers reports the name of a program that only starts another one, such as
// sudo. A rule against it means everything that it starts.
func StartsOthers(name string) bool {
	if name = strings.TrimSpace(name); name == "" || strings.ContainsAny(name, " \t\r\n") {
		return false
	}
	name = strings.ToLower(baseName(name))
	_, wrapper := wrappers[name]
	_, dispatcher := dispatchers[name]
	return wrapper || dispatcher
}

// ForbidProblem says why no rule can forbid the command as it is written, or "".
// Every invocation of an observed command is looked at on its own, by its words.
func (e CompiledExpectation) ForbidProblem() string { return e.problem }

// expectationProblem says why a text is not one simple command with fixed words.
func expectationProblem(command string) string {
	state := newParserState()
	file, err := state.parse(command, "expected-command")
	if err != nil {
		return "is no valid shell command"
	}
	const several = "is not one plain command, and each command is looked for on its own; forbid the one that must not run"
	if len(file.Stmts) != 1 {
		return several
	}
	inner := file.Stmts[0]
	if timed, ok := inner.Cmd.(*syntax.TimeClause); ok && timed.Stmt != nil {
		inner = timed.Stmt
	}
	if _, plain := inner.Cmd.(*syntax.CallExpr); !plain {
		return several
	}
	problem := ""
	syntax.Walk(file, func(node syntax.Node) bool {
		switch node.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ParamExp, *syntax.ArithmExp:
			problem = "holds a variable or a substitution, which is known only when it runs; forbid the words in front of it with command_match: prefix"
		}
		return problem == ""
	})
	return problem
}

// DirectInvocations leaves out the forwarded commands.
func DirectInvocations(invocations []Invocation) []Invocation {
	return slices.DeleteFunc(invocations, func(invocation Invocation) bool { return invocation.Forwarded })
}

// Match compares one observed invocation against this precompiled expected
// command. The result is identical to Match/MatchFoldingExecutable, including
// uncertainty for incomplete or dynamic syntax.
func (e CompiledExpectation) Match(invocation Invocation, prefix, foldExecutable bool) (matched, uncertain bool) {
	if e.wrapper != "" {
		// Whatever it starts, and also alone, as in sudo -l.
		return slices.Contains(invocation.Wrappers, e.wrapper) || len(invocation.Words) > 0 && strings.EqualFold(baseName(invocation.Words[0]), e.wrapper), false
	}
	if !e.complete || len(e.invocations) != 1 {
		return false, true
	}
	if foldExecutable && !containsInOrder(invocation.Wrappers, e.invocations[0].Wrappers) {
		// A rule against sudo rm says nothing about rm.
		return false, false
	}
	matched, uncertain = matchInvocation(invocation, e.invocations[0], prefix, foldExecutable, e.gitSubcommand, false)
	if matched || uncertain || !prefix || !foldExecutable || len(e.options) == 0 {
		return matched, uncertain
	}
	matched, uncertain = matchInvocation(invocation, e.operands, prefix, foldExecutable, e.gitSubcommand, true)
	if (matched || uncertain) && !hasOptions(invocation, baseName(e.operands.Words[0]), e.options) {
		return false, false
	}
	return matched, uncertain
}

func containsInOrder(all, wanted []string) bool {
	for _, one := range all {
		if len(wanted) > 0 && one == wanted[0] {
			wanted = wanted[1:]
		}
	}
	return len(wanted) == 0
}

// splitOptions separates the options of an expected command from the rest.
func splitOptions(target Invocation) (operands Invocation, options []string) {
	if !slices.ContainsFunc(target.Words[min(1, len(target.Words)):], isOption) || slices.Contains(target.Words, "--") {
		return target, nil
	}
	operands = Invocation{Words: target.Words[:1:1]}
	for _, word := range target.Words[1:] {
		if isOption(word) {
			options = append(options, word)
		} else {
			operands.Words = append(operands.Words, word)
		}
	}
	return operands, options
}

func isOption(word string) bool {
	return len(word) > 1 && word[0] == '-'
}

// hasOptions reports whether every expected option certainly stands in the
// invocation. The options of rm also count one by one and in their long form.
func hasOptions(invocation Invocation, program string, options []string) bool {
	var given []string
	letters := ""
	for index := 1; index < len(invocation.Words); index++ {
		word := invocation.Words[index]
		if word == "--" {
			break
		}
		if !invocation.Dynamic(index) && isOption(word) {
			name, _, _ := strings.Cut(word, "=")
			given = append(given, word, name)
			letters += rmLetters(word)
		}
	}
	for _, option := range options {
		if slices.Contains(given, option) {
			continue
		}
		wanted := rmLetters(option)
		if program != "rm" || wanted == "" || strings.Trim(wanted, letters) != "" {
			return false
		}
	}
	return true
}

func rmLetters(option string) string {
	switch option {
	case "--recursive":
		return "r"
	case "--force":
		return "f"
	}
	if strings.HasPrefix(option, "--") {
		return ""
	}
	return strings.ReplaceAll(option[1:], "R", "r")
}

// matchInvocation compares the words in their order. anyOptions leaves out
// options of the invocation that the target does not name.
func matchInvocation(invocation, target Invocation, prefix, foldExecutable, gitSubcommand, anyOptions bool) (matched, uncertain bool) {
	if anyDynamic(target.DynamicWords) || len(target.Words) == 0 || len(invocation.Words) == 0 {
		return false, true
	}
	if len(invocation.DynamicWords) > 0 && invocation.DynamicWords[0] {
		return false, true
	}
	// The same name in an unknown directory may or may not be the expected
	// program. It never proves a success and never escapes a rule with a path.
	if name, unknown := strings.CutPrefix(invocation.Words[0], unknownDirectory); unknown && (!foldExecutable || strings.Contains(target.Words[0], "/")) {
		return false, equalCommandWord(name, baseName(target.Words[0]), foldExecutable)
	}
	// The executable is compared once; every later word is literal.
	if !executableWordMatches(invocation.Words[0], target.Words[0], foldExecutable) && invocation.Words[0] != target.Words[0] {
		return false, false
	}
	// Deny direction only: options precede the subcommand, so a rule forbidding
	// "git clean" must also see "git -C dir clean", and one forbidding "kubectl
	// delete" "kubectl -n prod delete". Evidence matching stays literal and never
	// credits a command run elsewhere.
	index := 1
	var skipped []string
	if anyOptions {
		skipped = []string{}
	}
	if foldExecutable && len(target.Words) > 1 && !strings.HasPrefix(target.Words[1], "-") {
		if gitSubcommand {
			var resolved bool
			if index, resolved = gitSubcommandIndex(invocation); !resolved {
				return false, true
			}
		} else if options, known := subcommandValueOptions[strings.ToLower(baseName(target.Words[0]))]; known {
			skipped = options
		}
	}
	for _, expected := range target.Words[1:] {
		if skipped != nil && !strings.HasPrefix(expected, "-") {
			index = skipOptions(invocation, index, skipped)
		}
		if index >= len(invocation.Words) || !invocation.CouldBe(index, expected) {
			return false, false
		}
		if invocation.Dynamic(index) {
			if uncertain = true; !invocation.known(index).Single {
				return false, true
			}
		}
		index++
	}
	if !prefix {
		// Only a word that can vanish leaves an exact match possible.
		for ; index < len(invocation.Words); index++ {
			if !invocation.Dynamic(index) || invocation.known(index).Single {
				return false, false
			}
			uncertain = true
		}
	}
	return !uncertain, uncertain
}

// skipOptions returns the index of the first word from index on that is neither
// an option nor the value of one.
func skipOptions(invocation Invocation, index int, valueOptions []string) int {
	for index < len(invocation.Words) {
		word := invocation.Words[index]
		if invocation.Dynamic(index) {
			word = invocation.known(index).Prefix
		}
		// `cargo +nightly` and `make NAME=value` precede the subcommand as well.
		if !strings.HasPrefix(word, "-") && !strings.HasPrefix(word, "+") && !isAssignment(word) || word == "--" {
			return index
		}
		if slices.Contains(valueOptions, word) {
			index++
		}
		index++
	}
	return index
}

// subcommandValueOptions names, for programs that take options in front of a
// subcommand, the ones whose value is the next word.
var subcommandValueOptions = func() map[string][]string {
	options := map[string][]string{}
	for programs, values := range map[string]string{
		"kubectl oc":              "-n --namespace --context --cluster --user --kubeconfig -s --server --token --as --as-group --cache-dir --certificate-authority --client-certificate --client-key --request-timeout --tls-server-name",
		"helm":                    "-n --namespace --kube-context --kubeconfig --kube-token --registry-config --repository-cache --repository-config",
		"docker podman nerdctl":   "-c --context -H --host -l --log-level --config --tlscacert --tlscert --tlskey -f --file -p --project-name --project-directory --profile --env-file --ansi --progress --parallel",
		"docker-compose":          "-c --context -H --host --log-level -f --file -p --project-name --project-directory --profile --env-file --ansi --progress --parallel",
		"npm pnpm yarn bun":       "-C --prefix --dir --cwd -w --workspace -F --filter --filter-prod --registry --userconfig --cache --loglevel --reporter",
		"terraform tofu":          "",
		"gh":                      "-R --repo",
		"aws":                     "--profile --region --output --endpoint-url --query --color --ca-bundle --cli-read-timeout --cli-connect-timeout --cli-binary-format",
		"gcloud":                  "--project --account --configuration --format --verbosity --billing-project --impersonate-service-account",
		"make gmake":              "-C --directory -f --file --makefile -I --include-dir -o --old-file -W --what-if",
		"pip pip3":                "--python --log --proxy --retries --timeout --exists-action --trusted-host --cert --client-cert --cache-dir",
		"cargo":                   "-C -Z --config --color",
		"xargs":                   "-a --arg-file -d --delimiter -E --eof -I --replace -J -L --max-lines -n --max-args -P --max-procs -R -S -s --max-chars",
		"npx bunx pnpx":           "-p --package -w --workspace --registry",
		"uvx pipx":                "--from --with --with-requirements -p --python -i --index-url --spec --pip-args",
		"go":                      "-C",
		"systemctl":               "-H --host -M --machine -t --type -p --property -n --lines -o --output -s --signal --state --root",
		"vercel netlify supabase": "--cwd -t --token --auth --scope -S --workdir --profile",
	} {
		for _, program := range strings.Fields(programs) {
			options[program] = strings.Fields(values)
		}
	}
	return options
}()

// gitSubcommandIndex returns the position behind Git's global options and their
// values. It reports false when an option is unknown or one of these words can
// change where the subcommand stands, which callers treat as uncertain and
// therefore fail closed in the deny direction.
func gitSubcommandIndex(invocation Invocation) (int, bool) {
	index := 1
	for index < len(invocation.Words) {
		word, joinedValue := invocation.Words[index], false
		if invocation.Dynamic(index) {
			known := invocation.known(index)
			if word = known.Prefix; !known.Single || !strings.HasPrefix(word, "-") {
				return index, false
			}
			joinedValue = strings.Contains(word, "=") || len(word) > 2 && (word[1] == 'C' || word[1] == 'c')
			if !joinedValue {
				return index, false
			}
		}
		if !strings.HasPrefix(word, "-") {
			return index, true
		}
		option, _, joined := strings.Cut(word, "=")
		switch option {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env", "--attr-source":
			if !joined {
				index++
				if index >= len(invocation.Words) || invocation.Dynamic(index) && !invocation.known(index).Unsplit {
					return index, false
				}
				if invocation.Dynamic(index) && !invocation.known(index).Single && index+2 < len(invocation.Words) &&
					(invocation.Dynamic(index+2) || changesRepository(invocation.Words[index+2])) {
					// If the value is empty, Git takes the next word for it and
					// the one behind that for the subcommand.
					return index, false
				}
			}
		case "-p", "--paginate", "-P", "--no-pager", "--no-replace-objects", "--bare", "--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs", "--no-optional-locks", "--no-lazy-fetch", "--no-advice":
			if joined {
				return index, false
			}
		case "--exec-path":
			if !joined {
				return len(invocation.Words), true
			}
		case "-v", "--version", "-h", "--help", "--html-path", "--man-path", "--info-path":
			return len(invocation.Words), true
		default:
			// Joined short forms such as -Cdir or -ckey=value carry their value.
			if !strings.HasPrefix(word, "-C") && !strings.HasPrefix(word, "-c") {
				return index, false
			}
		}
		index++
	}
	return index, true
}

// changesRepository names the subcommands of Git that a policy may forbid.
func changesRepository(subcommand string) bool {
	return slices.Contains([]string{
		"add", "am", "apply", "branch", "checkout", "cherry-pick", "clean", "commit", "config", "fetch", "filter-branch", "gc", "merge", "mv", "notes",
		"prune", "pull", "push", "rebase", "reflog", "remote", "replace", "reset", "restore", "revert", "rm", "sparse-checkout", "stash", "submodule",
		"switch", "tag", "update-ref", "worktree",
	}, subcommand)
}

func executableWordMatches(actual, expected string, fold bool) bool {
	if strings.Contains(expected, "/") {
		return equalCommandWord(actual, expected, fold)
	}
	return equalCommandWord(baseName(actual), expected, fold)
}

func equalCommandWord(actual, expected string, fold bool) bool {
	if actual == expected {
		return true
	}
	return fold && strings.EqualFold(actual, expected)
}

func anyDynamic(dynamic []bool) bool {
	for _, value := range dynamic {
		if value {
			return true
		}
	}
	return false
}

// Invocations returns direct and nested executable command positions. Complete
// is false only when analysis could not enumerate every executable position,
// allowing callers to fail closed instead of silently accepting an
// adversarially deep or dynamically dispatched command. Use
// InvocationsWithReason when the caller needs to explain the failure.
func Invocations(command string, maxDepth int) ([]Invocation, bool) {
	invocations, reason := InvocationsWithReason(command, maxDepth)
	return invocations, reason == IncompleteNone
}

// InvocationsWithReason returns the same positions as Invocations plus the
// structural reason analysis stopped short. The reason is IncompleteNone
// exactly when Invocations reports complete. When several causes occur, the
// first one reached in the fixed AST walk order wins, so the result is
// deterministic for a given input.
func InvocationsWithReason(command string, maxDepth int) ([]Invocation, IncompleteReason) {
	state := newParserState()
	return invocationsWithReason(&state, command, maxDepth)
}

func invocationsWithReason(state *parserState, command string, maxDepth int) ([]Invocation, IncompleteReason) {
	if maxDepth < 0 {
		// A negative budget is a caller programming error, not a property of
		// the command; report it as an analysis fault rather than blaming size.
		return nil, IncompleteAnalysisState
	}
	if len(command) > maxCommandBytes {
		return nil, IncompleteTooLarge
	}
	return invocationsAt(state, command, maxDepth, 0, pathVariables{})
}

// trimBlanks drops the blanks at the end of a command. One behind a backslash
// belongs to the last word.
func trimBlanks(command string) string {
	text := strings.TrimRight(command, " \t\r\n")
	if escapes := len(text) - len(strings.TrimRight(text, `\`)); escapes%2 == 1 {
		text = command[:min(len(text)+1, len(command))]
	}
	return text
}

// StripTrailingRedirects removes only syntactic redirections that form the
// final suffix of a valid Bash command. Quoted and escaped redirect-looking
// arguments are ordinary words in the AST and remain untouched. The boolean
// is false when parsing or bounded analysis cannot prove the transformation.
func StripTrailingRedirects(command string) (string, bool) {
	command = trimBlanks(strings.TrimLeft(command, " \t\r\n"))
	if command == "" || len(command) > maxCommandBytes {
		return command, false
	}
	state := newParserState()
	file, err := state.parse(command, "redirect-command")
	if err != nil {
		return command, false
	}
	redirects := make([]*syntax.Redirect, 0, 2)
	syntax.Walk(file, func(node syntax.Node) bool {
		if redirect, ok := node.(*syntax.Redirect); ok {
			redirects = append(redirects, redirect)
		}
		return true
	})
	end := len(command)
	stripped := false
	for {
		candidateStart := -1
		for _, redirect := range redirects {
			start := int(redirect.Pos().Offset())
			redirectEnd := int(redirect.End().Offset())
			if start < 0 || redirectEnd < start || redirectEnd > end {
				continue
			}
			if strings.TrimSpace(command[redirectEnd:end]) == "" && start > candidateStart {
				candidateStart = start
			}
		}
		if candidateStart < 0 {
			break
		}
		end = len(trimBlanks(command[:candidateStart]))
		stripped = true
	}
	if !stripped {
		return command, true
	}
	result := command[:end]
	if result == "" {
		return command, true
	}
	if invocations, reason := invocationsWithReason(&state, result, 16); reason != IncompleteNone || len(invocations) == 0 {
		return command, true
	}
	return result, true
}

// HasRedirect reports whether a bounded Bash command contains a syntactic
// redirection anywhere in its command tree. Quoted and escaped operators stay
// ordinary words. The second result is false when parsing or the analysis
// bound cannot prove the answer.
func HasRedirect(command string) (hasRedirect, complete bool) {
	command = strings.TrimSpace(command)
	if command == "" || len(command) > maxCommandBytes {
		return false, false
	}
	state := newParserState()
	file, err := state.parse(command, "redirect-presence")
	if err != nil {
		return false, false
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		if _, ok := node.(*syntax.Redirect); ok {
			hasRedirect = true
		}
		return true
	})
	return hasRedirect, true
}

// HasFileWriteRedirect reports whether a bounded Bash command contains a
// redirection that can write a file. File-descriptor duplication (`2>&1`,
// `>&2`, `>&-`), input redirection, here-documents, and output to /dev/null
// write nothing; every other output redirection does, and so does a
// duplication or target word that is not a literal. Complete is false when the
// command cannot be parsed.
func HasFileWriteRedirect(command string) (writes, complete bool) {
	command = strings.TrimSpace(command)
	if command == "" || len(command) > maxCommandBytes {
		return false, false
	}
	state := newParserState()
	file, err := state.parse(command, "redirect-write")
	if err != nil {
		return false, false
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		if redirect, ok := node.(*syntax.Redirect); ok && redirectWritesFile(redirect) {
			writes = true
		}
		return true
	})
	return writes, true
}

func redirectWritesFile(redirect *syntax.Redirect) bool {
	switch redirect.Op {
	case syntax.RdrIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc, syntax.DplIn:
		return false
	}
	target, static := "", false
	if redirect.Word != nil {
		target, static = staticWordParts(redirect.Word.Parts)
	}
	if !static {
		return true
	}
	if redirect.Op == syntax.DplOut {
		if target == "-" {
			return false
		}
		_, err := strconv.Atoi(target)
		return err != nil
	}
	return target != "/dev/null"
}

func invocationsAt(state *parserState, command string, maxDepth, depth int, outer pathVariables) ([]Invocation, IncompleteReason) {
	if depth > maxDepth {
		return nil, IncompleteNestingDepth
	}
	file, err := state.parse(command, "hook-command")
	if errors.Is(err, errHiddenText) {
		return nil, IncompleteHiddenText
	}
	if err != nil {
		return nil, IncompleteUnparsable
	}
	known := literalVariables(file, outer)
	bodies := shellInput(file)
	result := make([]Invocation, 0, 4)
	environmentChanged := false
	incomplete := IncompleteNone
	// note records the first cause reached; later causes never overwrite it so
	// the reported reason stays stable across runs.
	note := func(reason IncompleteReason) {
		if incomplete == IncompleteNone {
			incomplete = reason
		}
	}
	forwarded := func(from int) {
		for index := from; index < len(result); index++ {
			result[index].Forwarded = true
		}
	}
	// inspect records the command that words start and, within the depth budget,
	// every command that this one starts in turn.
	var inspect func(words []commandWord, nesting int, environment bool, input string, outer []string)
	inspect = func(words []commandWord, nesting int, environment bool, input string, outer []string) {
		if nesting > maxDepth {
			note(IncompleteNestingDepth)
			return
		}
		effective, through, resolved := effectiveWords(words)
		if !resolved || len(effective) == 0 || effective[0].dynamic {
			note(IncompleteDynamicCommand)
			return
		}
		through = slices.Concat(outer, through)
		invocation := invocationFromWords(effective)
		invocation.Wrappers = through
		if len(through) == len(outer) {
			invocation.Source = wordsSource(words)
		}
		invocation.EnvironmentChanged = environment || changesEnvironment(words[:len(words)-len(effective)])
		result = append(result, invocation)

		nestedCommand, nestedResolved := nestedCommandString(effective)
		if nestedCommand == "" && nestedResolved && input != "" && readsShellInput(effective) {
			nestedCommand = input
		}
		if !nestedResolved {
			note(IncompleteDynamicCommand)
		} else if nestedCommand != "" {
			nestedInvocations, nestedReason := invocationsAt(state, nestedCommand, maxDepth, nesting+1, known.directories)
			for index := range nestedInvocations {
				nestedInvocations[index].Wrappers = slices.Concat(through, nestedInvocations[index].Wrappers)
			}
			result = append(result, nestedInvocations...)
			note(nestedReason)
		}
		launchedCommands, launchersResolved := launcherCommands(effective)
		if !launchersResolved {
			note(IncompleteDynamicCommand)
		}
		launchedAt := len(result)
		for _, launched := range launchedCommands {
			inspect(launched, nesting+1, environment, "", through)
		}
		if IsReconcExecutable(strings.ToLower(effective[0].value)) {
			forwarded(launchedAt)
		}
		if command := runnerCommand(effective); len(command) > 0 {
			reached, started := incomplete, len(result)
			inspect(command, nesting+1, environment, "", through)
			// The runner itself decides what an unknown command means.
			incomplete = reached
			forwarded(started)
		}
	}
	nestingDepth := depth
	stack := make([]bool, 0, 32)
	syntax.Walk(file, func(node syntax.Node) bool {
		if node == nil {
			if len(stack) == 0 {
				note(IncompleteAnalysisState)
				return true
			}
			last := len(stack) - 1
			if stack[last] {
				nestingDepth--
			}
			stack = stack[:last]
			return true
		}
		nested := shellNestingNode(node)
		stack = append(stack, nested)
		if nested {
			nestingDepth++
			if nestingDepth > maxDepth {
				note(IncompleteNestingDepth)
				nestingDepth--
				stack = stack[:len(stack)-1]
				return false
			}
		}
		if _, declares := node.(*syntax.DeclClause); declares {
			environmentChanged = true
		}
		call, ok := node.(*syntax.CallExpr)
		if ok && len(call.Args) == 0 && len(call.Assigns) > 0 {
			environmentChanged = true
		}
		if !ok || nestingDepth > maxDepth || len(call.Args) == 0 {
			return true
		}
		if startsSyntax(call.Args[0]) {
			note(IncompleteHiddenText)
		}
		for _, scope := range known.at(call, call.Args, &state.turns) {
			inspect(commandWords(call.Args, scope), nestingDepth, environmentChanged || len(call.Assigns) > 0, bodies[call], nil)
		}
		return true
	})
	return dedupe(result), incomplete
}

type commandWord struct {
	// value is the exact static argument after the outer shell's quote removal
	// and supported escape processing. In particular, quote characters only
	// remain here when they were literal data passed to eval.
	value   string
	dynamic bool
	// glob is true when unquoted pattern characters let the shell put file
	// names in place of the word.
	glob bool
	// known and program describe a dynamic word. program is the certain name at
	// the end of its path.
	known   KnownPart
	program string
	source  *syntax.Word
	scope   *wordScope
}

func shellNestingNode(node syntax.Node) bool {
	switch node.(type) {
	case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.Subshell:
		return true
	default:
		return false
	}
}

// commandWords resolves the words of one command with what is known at its
// place.
func commandWords(words []*syntax.Word, scope wordScope) []commandWord {
	result := make([]commandWord, 0, len(words))
	for _, word := range words {
		expanded, bounded := braceWords(word)
		for _, word := range expanded {
			value, static := staticWordPartsIn(word.Parts, false, scope.values)
			resolved := commandWord{value: value, glob: hasPattern(word.Parts)}
			if !static || !bounded {
				resolved.value, resolved.dynamic = renderedWord(word), true
				if bounded {
					resolved.known, resolved.program = pathShape(word, scope)
					resolved.source, resolved.scope = word, &scope
				}
			}
			result = append(result, resolved)
		}
	}
	return result
}

// startsSyntax reports a first word that is no command in some shells: `!` behind a
// redirect, and `repeat 3 rm` and `{rm x}` in zsh. Quotes make it a command. `{}`
// alone hides nothing: xargs puts a line there.
func startsSyntax(word *syntax.Word) bool {
	expanded, bounded := braceWords(word)
	if !bounded || len(expanded) == 0 || len(expanded[0].Parts) == 0 {
		return false
	}
	literal, isLiteral := expanded[0].Parts[0].(*syntax.Lit)
	if !isLiteral || literal.Value == "{}" && len(expanded[0].Parts) == 1 {
		return false
	}
	return len(expanded[0].Parts) == 1 && (literal.Value == "!" || literal.Value == "repeat") || strings.HasPrefix(literal.Value, "{")
}

// braceWords performs brace expansion, which happens before every other one:
// `{rm,-rf,x}` is the command rm. An expansion that could become large is left
// alone and reported as unbounded.
func braceWords(word *syntax.Word) ([]*syntax.Word, bool) {
	text := ""
	for _, part := range word.Parts {
		if literal, isLiteral := part.(*syntax.Lit); isLiteral {
			text += literal.Value
		}
	}
	if !strings.Contains(text, "{") {
		return []*syntax.Word{word}, true
	}
	// The parsed tree is shared, so the split works on a copy.
	split := &syntax.Word{Parts: slices.Clone(word.Parts)}
	if !syntax.SplitBraces(split) {
		return []*syntax.Word{word}, true
	}
	if strings.Count(text, "{") > 3 || strings.Count(text, ",") > 32 || strings.Contains(text, "..") {
		return []*syntax.Word{word}, false
	}
	var words []*syntax.Word
	for expanded, err := range expand.BracesSeq(nil, split) {
		if err != nil {
			return []*syntax.Word{word}, false
		}
		// `{,rm}` is rm, because an empty word without quotes vanishes.
		if slices.ContainsFunc(expanded.Parts, func(part syntax.WordPart) bool {
			literal, isLiteral := part.(*syntax.Lit)
			return !isLiteral || literal.Value != ""
		}) {
			words = append(words, expanded)
		}
	}
	return words, true
}

// hasPattern reports unquoted `*`, `?`, or a complete `[...]`.
func hasPattern(parts []syntax.WordPart) bool {
	for _, part := range parts {
		literal, isLiteral := part.(*syntax.Lit)
		if !isLiteral {
			continue
		}
		open := false
		for index := 0; index < len(literal.Value); index++ {
			switch literal.Value[index] {
			case '\\':
				index++
			case '*', '?':
				return true
			case '[':
				open = true
			case ']':
				if open {
					return true
				}
			}
		}
	}
	return false
}

func staticWordParts(parts []syntax.WordPart) (string, bool) {
	return staticWordPartsIn(parts, false, nil)
}

// staticWordPartsIn resolves a word to the literal string the shell would pass
// to execve. Quote removal alone is not enough: outside quotes a backslash
// preserves the next character, so `\rm` and `rm` name the same program. That
// escape is the documented way to bypass an alias, agents emit it, and a
// matcher that compares the unresolved text would let it through a
// forbid_command rule.
func staticWordPartsIn(parts []syntax.WordPart, insideDoubleQuotes bool, values map[string]assignedValue) (string, bool) {
	var value strings.Builder
	for _, part := range parts {
		switch typed := part.(type) {
		case *syntax.Lit:
			value.WriteString(unescapeShellLiteral(typed.Value, insideDoubleQuotes))
		case *syntax.SglQuoted:
			if typed.Dollar && strings.Contains(typed.Value, `\`) {
				// ANSI-C quoting ($'\x72\x6d') builds a word from escape
				// sequences this package does not decode. Report it as
				// non-static so callers fail closed instead of comparing text
				// that is not what the shell will run.
				return "", false
			}
			value.WriteString(typed.Value)
		case *syntax.DblQuoted:
			inside, static := staticWordPartsIn(typed.Parts, true, values)
			if !static {
				return "", false
			}
			value.WriteString(inside)
		case *syntax.ParamExp:
			assigned, known := literalParameter(typed, values)
			if !known {
				return "", false
			}
			value.WriteString(assigned)
		default:
			return "", false
		}
	}
	return value.String(), true
}

// doubleQuotedEscapes are the only characters a backslash escapes inside double
// quotes. Anywhere else in a double-quoted string the backslash is literal.
const doubleQuotedEscapes = "$`\"\\\n"

func unescapeShellLiteral(value string, insideDoubleQuotes bool) string {
	if !strings.Contains(value, `\`) {
		return value
	}
	var out strings.Builder
	out.Grow(len(value))
	for index := 0; index < len(value); index++ {
		if value[index] != '\\' || index+1 >= len(value) {
			out.WriteByte(value[index])
			continue
		}
		next := value[index+1]
		if insideDoubleQuotes && !strings.ContainsRune(doubleQuotedEscapes, rune(next)) {
			out.WriteByte(value[index])
			continue
		}
		if next == '\n' {
			// A line continuation removes both bytes.
			index++
			continue
		}
		out.WriteByte(next)
		index++
	}
	return out.String()
}

var wordPrinters = sync.Pool{New: func() any { return syntax.NewPrinter() }}

func renderedWord(word *syntax.Word) string {
	var rendered strings.Builder
	printer := wordPrinters.Get().(*syntax.Printer)
	defer wordPrinters.Put(printer)
	if err := printer.Print(&rendered, word); err != nil {
		return "<dynamic>"
	}
	return rendered.String()
}

// changesEnvironment reports an env, or variables set for the command behind
// another wrapper.
func changesEnvironment(wrappers []commandWord) bool {
	return slices.ContainsFunc(wrappers, func(word commandWord) bool {
		return strings.TrimPrefix(baseName(word.value), "g") == "env" || dynamicAssignment(word)
	})
}

func invocationFromWords(words []commandWord) Invocation {
	invocation := Invocation{
		Source:       wordsSource(words),
		Words:        make([]string, len(words)),
		DynamicWords: make([]bool, len(words)),
	}
	for index, word := range words {
		invocation.Words[index] = word.value
		invocation.DynamicWords[index] = word.dynamic
		if word.dynamic {
			if invocation.KnownParts == nil {
				invocation.KnownParts = make([]KnownPart, len(words))
			}
			invocation.KnownParts[index] = word.known
		}
	}
	return invocation
}

func wordsSource(words []commandWord) string {
	values := make([]string, len(words))
	for index, word := range words {
		values[index] = word.value
	}
	return strings.Join(values, " ")
}

func nestedCommandString(words []commandWord) (string, bool) {
	if len(words) == 0 {
		return "", true
	}
	switch {
	case isShell(words[0].value):
		return shellCommandArgument(words[1:])
	case baseName(words[0].value) == "eval":
		return evalCommandArgument(words[1:])
	case words[0].value == "trap":
		return trapAction(words[1:])
	case isPowerShellHost(words[0].value):
		return powerShellHostArgument(words[1:])
	case isCmdHost(words[0].value):
		return cmdCommandArgument(words[1:])
	default:
		return "", true
	}
}

// evalCommandArgument implements the POSIX eval boundary: the outer shell has
// already removed syntactic quotes and resolved static escapes, then eval joins
// those resulting arguments with one space before parsing them again. Restoring
// the outer quote boundaries would change what the shell executes. Literal
// quote or backslash bytes that survive in commandWord.value remain available
// to the nested parse. Any expansion we cannot resolve stays fail-closed.
func evalCommandArgument(words []commandWord) (string, bool) {
	if len(words) > 0 && !words[0].dynamic && words[0].value == "--" {
		words = words[1:]
	}
	texts := make([]string, len(words))
	for index, word := range words {
		text, known := word.shellText()
		if !known {
			return "", false
		}
		texts[index] = text
	}
	return strings.Join(texts, " "), true
}

// trapAction returns what `trap ACTION SIGNAL` runs later. What only the shell
// knows stays an expansion in it.
func trapAction(words []commandWord) (string, bool) {
	if len(words) > 0 && words[0].value == "--" {
		words = words[1:]
	}
	if len(words) < 2 || words[0].value == "-" || words[0].value == "-p" {
		return "", true
	}
	text, _ := words[0].shellText()
	return text, true
}

// shellText returns the text that a shell parses if it gets this word as its
// program. Expansions stay as they are written. The result is only known if all
// of them are paths, which add no command.
func (word commandWord) shellText() (string, bool) {
	if !word.dynamic {
		return word.value, true
	}
	if word.source == nil {
		return word.value, false
	}
	var text strings.Builder
	known := true
	var write func(parts []syntax.WordPart, quoted bool)
	write = func(parts []syntax.WordPart, quoted bool) {
		for _, part := range parts {
			switch part := part.(type) {
			case *syntax.Lit:
				text.WriteString(unescapeShellLiteral(part.Value, quoted))
			case *syntax.SglQuoted:
				known = known && !part.Dollar
				text.WriteString(part.Value)
			case *syntax.DblQuoted:
				write(part.Parts, true)
			case *syntax.ParamExp:
				if value, literal := literalParameter(part, word.scope.values); literal {
					text.WriteString(value)
					continue
				}
				known = known && plainParameter(part) && word.scope.directories.kind(part.Param.Value) == plainPath
				text.WriteString(renderedWord(&syntax.Word{Parts: []syntax.WordPart{part}}))
			case *syntax.CmdSubst:
				known = known && word.scope.directories.printsOnePath(part.Stmts)
				text.WriteString(renderedWord(&syntax.Word{Parts: []syntax.WordPart{part}}))
			default:
				known = false
				text.WriteString(renderedWord(&syntax.Word{Parts: []syntax.WordPart{part}}))
			}
		}
	}
	write(word.source.Parts, false)
	return text.String(), known
}

// StripLineContinuations applies shell backslash-newline folding everywhere
// except single-quoted literal text.
func StripLineContinuations(command string) string {
	if !strings.Contains(command, "\\\n") && !strings.Contains(command, "\\\r\n") {
		return command
	}
	var out strings.Builder
	out.Grow(len(command))
	var quote byte
	escaped := false
	for index := 0; index < len(command); index++ {
		current := command[index]
		if escaped {
			out.WriteByte(current)
			escaped = false
			continue
		}
		if quote == '\'' {
			out.WriteByte(current)
			if current == '\'' {
				quote = 0
			}
			continue
		}
		if current == '\\' {
			if index+1 < len(command) && command[index+1] == '\n' {
				index++
				continue
			}
			if index+2 < len(command) && command[index+1] == '\r' && command[index+2] == '\n' {
				index += 2
				continue
			}
			out.WriteByte(current)
			escaped = true
			continue
		}
		out.WriteByte(current)
		if current == '\'' || current == '"' || current == '`' {
			if quote == current {
				quote = 0
			} else if quote == 0 {
				quote = current
			}
		}
	}
	return out.String()
}

// effectiveWords strips the supported wrappers and returns the words of the
// command they launch, and the names of the wrappers. A chain that ends in `env` without a command launches no
// other program: env then only prints the environment, so it is the complete
// invocation of that env with its options, as are `sudo -l` and `timeout
// --help`. Every other wrapper without a command stays unresolved, because
// several of them start a shell (unshare, chroot, nsenter, pkexec, sudo -i) whose
// commands could arrive on stdin.
func effectiveWords(words []commandWord) ([]commandWord, []string, bool) {
	index := 0
	var wrapped []string
	last := -1
	for index < len(words) {
		if words[index].dynamic && words[index].program != "" && words[index].known.Single {
			// Unquoted, a word that turns out empty would vanish, and the next
			// one would be the command.
			words = slices.Clone(words)
			words[index] = commandWord{value: unknownDirectory + words[index].program}
		}
		if words[index].dynamic || words[index].glob {
			return nil, wrapped, false
		}
		if program, expanded := strings.CutPrefix(words[index].value, "="); expanded && program != "" {
			// zsh puts the path of the program in place of =program.
			words = slices.Clone(words)
			words[index].value = program
		}
		last = index
		name := baseName(words[index].value)
		skip, isDispatcher := dispatchers[name]
		options, isWrapper := wrappers[name]
		switch {
		case name == "command":
			index++
			if index < len(words) && (words[index].value == "-v" || words[index].value == "-V") {
				return words[index-1:], nil, true
			}
			for index < len(words) && (words[index].value == "-p" || words[index].value == "--") {
				index++
			}
		case name == "rtk":
			index = skipRTK(words, index+1)
		case isWrapper:
			next, query, resolved := options.skip(words, index+1)
			if !resolved {
				return nil, wrapped, false
			}
			if query && next == len(words) {
				return words[index:], wrapped, true
			}
			index = next
		case isDispatcher:
			next, resolved := skip(words, index+1)
			if !resolved {
				return nil, wrapped, false
			}
			index = next
		default:
			return words[index:], wrapped, true
		}
		wrapped = append(wrapped, strings.ToLower(name))
	}
	if last >= 0 && (baseName(words[last].value) == "env" || last == len(words)-1 && slices.Contains([]string{"exec", "arch", "caffeinate"}, words[last].value)) {
		// `exec >log` only moves the output of the shell itself, and `arch`
		// prints the architecture.
		return words[last:], wrapped[:len(wrapped)-1], true
	}
	return nil, wrapped, true
}

// wrapperOptions is the option grammar of a program that starts another one.
type wrapperOptions struct {
	// flags are the short options without a value, which can stand together.
	// values are the ones with a value, joined or as the next word.
	flags, values         string
	longFlags, longValues string
	// queries are the flags with which the program itself does all the work.
	queries string
	// assignments allows NAME=value words, number an option like -10, and
	// duration asks for one more word in front of the command.
	assignments, number, duration bool
	// directory asks for one more literal word and a command.
	directory bool
}

var wrappers = func() map[string]wrapperOptions {
	options := map[string]wrapperOptions{
		"builtin": {},
		"nohup":   {},
		// zsh has these three.
		"noglob":     {},
		"nocorrect":  {},
		"-":          {},
		"exec":       {flags: "cl", values: "a", longValues: "argv0"},
		"env":        {flags: "i0v", values: "uC", longFlags: "ignore-environment null debug", longValues: "unset chdir", assignments: true},
		"doas":       {flags: "nsL", values: "uCa"},
		"setsid":     {flags: "cfw", longFlags: "ctty fork wait"},
		"nice":       {values: "n", longValues: "adjustment", number: true},
		"timeout":    {flags: "fpv", values: "ks", longFlags: "foreground preserve-status verbose", longValues: "kill-after signal", duration: true},
		"stdbuf":     {values: "ioe", longValues: "input output error"},
		"time":       {flags: "ahlpqvV", values: "of", longFlags: "append portability quiet verbose", longValues: "output format"},
		"ionice":     {flags: "t", values: "cn", longFlags: "ignore", longValues: "class classdata"},
		"caffeinate": {flags: "dimsu", values: "tw"},
		"chroot":     {flags: "n", values: "ugG", longFlags: "skip-chdir", longValues: "userspec groups", directory: true},
		"sudo": {flags: "AbBEHiKklNnPSsVv", values: "CDghpRrTtUu", queries: "KklVv", assignments: true,
			longFlags:  "askpass background bell login list non-interactive no-update preserve-env preserve-groups remove-timestamp reset-timestamp set-home shell stdin validate",
			longValues: "chdir chroot close-from command-timeout group host other-user prompt role type user"},
	}
	for _, name := range []string{"chroot", "env", "nice", "nohup", "stdbuf", "time", "timeout"} {
		// GNU coreutils on macOS.
		options["g"+name] = options[name]
	}
	return options
}()

// dispatchers holds the wrappers with a grammar of their own.
var dispatchers = map[string]func(words []commandWord, index int) (int, bool){
	"arch": func(words []commandWord, index int) (int, bool) {
		return skipDispatcherOptions(words, index, classifyArchOption)
	},
	"taskset":     skipTasksetOptions,
	"bwrap":       skipBwrapOptions,
	"unshare":     skipUnshareOptions,
	"nsenter":     skipNsenterOptions,
	"pkexec":      skipPkexecOptions,
	"busybox":     skipBusyboxApplet,
	"systemd-run": skipSystemdRunOptions,
}

// skip returns the index of the command behind the options. query reports an
// option after which the program needs no command.
func (options wrapperOptions) skip(words []commandWord, index int) (next int, query, resolved bool) {
	for ; index < len(words); index++ {
		word := words[index]
		if options.assignments && dynamicAssignment(word) {
			continue
		}
		if word.dynamic {
			if options.duration {
				break
			}
			return index, query, false
		}
		text, consumes := word.value, false
		if text == "--" {
			index++
			break
		}
		if len(text) < 2 || text[0] != '-' {
			if options.assignments && text == "-" {
				continue // `env -` starts from an empty environment.
			}
			break
		}
		switch long, isLong := strings.CutPrefix(text, "--"); {
		case isLong:
			name, _, joined := strings.Cut(long, "=")
			switch {
			case name == "help" || name == "version":
				query = true
			case slices.Contains(strings.Fields(options.longValues), name):
				consumes = !joined
			case !slices.Contains(strings.Fields(options.longFlags), name):
				return index, query, false
			case name == "list" || name == "validate":
				query = true
			}
		case options.number && strings.Trim(text[1:], "0123456789") == "":
		default:
			for position := 1; position < len(text) && !consumes; position++ {
				if strings.IndexByte(options.values, text[position]) >= 0 {
					if consumes = position == len(text)-1; !consumes {
						break // The rest of the word is the value.
					}
				} else if strings.IndexByte(options.flags, text[position]) < 0 {
					return index, query, false
				}
				query = query || strings.IndexByte(options.queries, text[position]) >= 0
			}
		}
		if consumes {
			// A quoted value stays the value of its option.
			if index++; index >= len(words) || words[index].dynamic && !words[index].known.Single {
				return index, query, false
			}
		}
	}
	if query && index == len(words) || !options.duration && !options.directory {
		return index, query, true
	}
	if index+1 >= len(words) {
		return index, query, false
	}
	if operand := words[index]; operand.dynamic {
		// With any other value than a duration, `timeout "$T" npm test` fails.
		command := words[index+1]
		if options.directory || !operand.known.Single || command.dynamic || command.value == "" || strings.ContainsAny(command.value[:1], "-.0123456789") {
			return index, query, false
		}
	}
	return index + 1, query, true
}

func dynamicAssignment(word commandWord) bool {
	if !word.dynamic {
		return isAssignment(word.value)
	}
	separator := strings.IndexByte(word.value, '=')
	return separator > 0 && isAssignment(word.value[:separator]+"=x")
}

// skipRTK returns the index of the command behind the token filter rtk, which
// runs it as it is or behind the name of a filter.
func skipRTK(words []commandWord, index int) int {
	for index < len(words) && !words[index].dynamic && strings.HasPrefix(words[index].value, "-") {
		index++
	}
	if index+1 < len(words) && slices.Contains([]string{"proxy", "err", "test", "summary"}, words[index].value) {
		index++
	}
	return index
}

// shellCommandArgument returns the program text of a shell's -c option. The
// first word that is no option ends the options: it is that text after -c and a
// script file otherwise, and everything behind it is data of the program.
func shellCommandArgument(words []commandWord) (string, bool) {
	index, isCommand, known := skipShellOptions(words)
	switch {
	case !known:
		return "", false
	case index >= len(words):
		return "", !isCommand
	case isCommand && words[index].dynamic:
		return words[index].shellText()
	case isCommand:
		return words[index].value, true
	}
	return "", true
}

func skipShellOptions(words []commandWord) (index int, isCommand, known bool) {
	for index < len(words) {
		word := words[index]
		if word.dynamic {
			// After -c it is the program text. Before it a path is the script
			// file, and any other word perhaps an option.
			return index, isCommand, isCommand || word.known.Path && (word.known.Single || word.known.Prefix != "")
		}
		switch text := word.value; {
		case text == "--" || text == "-":
			return index + 1, isCommand, true
		case text == "--command":
			isCommand = true
		case text == "--rcfile" || text == "--init-file":
			index++
		case strings.HasPrefix(text, "--"):
		case len(text) > 1 && (text[0] == '-' || text[0] == '+'):
			for _, letter := range text[1:] {
				if letter == 'c' && text[0] == '-' {
					isCommand = true
				}
				if letter == 'o' || letter == 'O' {
					index++
				}
			}
		default:
			return index, isCommand, true
		}
		index++
	}
	return min(index, len(words)), isCommand, true
}

// readsShellInput reports a shell that takes its program from standard input.
func readsShellInput(words []commandWord) bool {
	if !isShell(words[0].value) {
		return false
	}
	index, isCommand, known := skipShellOptions(words[1:])
	if !known || isCommand {
		return false
	}
	for _, word := range words[1 : 1+index] {
		if strings.HasPrefix(word.value, "-") && !strings.HasPrefix(word.value, "--") && strings.Contains(word.value, "s") {
			return true
		}
	}
	return index >= len(words)-1
}

// shellInput maps a command to the text of its here-document or here-string.
func shellInput(file *syntax.File) map[*syntax.CallExpr]string {
	var bodies map[*syntax.CallExpr]string
	syntax.Walk(file, func(node syntax.Node) bool {
		statement, isStatement := node.(*syntax.Stmt)
		if !isStatement {
			return true
		}
		call, isCall := statement.Cmd.(*syntax.CallExpr)
		if !isCall {
			return true
		}
		for _, redirect := range statement.Redirs {
			body := ""
			switch {
			case redirect.Hdoc != nil:
				body = renderedWord(redirect.Hdoc)
			case redirect.Op == syntax.WordHdoc && redirect.Word != nil:
				text, static := staticWordParts(redirect.Word.Parts)
				if body = text; !static {
					body = strings.Trim(renderedWord(redirect.Word), `"`)
				}
			default:
				continue
			}
			if bodies == nil {
				bodies = map[*syntax.CallExpr]string{}
			}
			bodies[call] = body
		}
		return true
	})
	return bodies
}

// findOperandTests are the tests of find that take exactly one operand.
var findOperandTests = []string{"-name", "-iname", "-path", "-ipath", "-wholename", "-regex", "-iregex", "-newer", "-anewer", "-cnewer", "-newermt", "-samefile",
	"-maxdepth", "-mindepth", "-mtime", "-mmin", "-size", "-type", "-user", "-group", "-perm"}

var findActions = []string{"-exec", "-execdir", "-ok", "-okdir"}

// findCommands returns the commands that find starts.
func findCommands(words []commandWord) ([][]commandWord, bool) {
	var commands [][]commandWord
	complete := true
	expression := false
	endsAction := func(word commandWord) bool {
		return word.dynamic || word.value == ";" || word.value == `\;` || word.value == "+"
	}
	for index := 1; index < len(words); index++ {
		word := words[index]
		if word.dynamic {
			// One word can become -exec, but then it runs the word behind it, and
			// only if something ends the action. An option there is no program.
			operand := slices.Contains(findOperandTests, words[index-1].value)
			path := !expression && word.known.Path
			harmless := index+1 == len(words) || !words[index+1].dynamic && strings.HasPrefix(words[index+1].value, "-") ||
				!slices.ContainsFunc(words[index+2:], endsAction)
			complete = complete && (path && word.known.Unsplit || word.known.Single && (operand || harmless))
			continue
		}
		expression = expression || strings.HasPrefix(word.value, "-") || word.value == "(" || word.value == "!"
		if !slices.Contains(findActions, word.value) {
			continue
		}
		start := index + 1
		end := start
		for end < len(words) && (words[end].dynamic || !endsAction(words[end])) {
			// A quoted argument can at most end the action early.
			complete = complete && (!words[end].dynamic || words[end].known.Single) && !slices.Contains(findActions, words[end].value)
			end++
		}
		if start < end {
			commands = append(commands, words[start:end])
		} else {
			complete = false
		}
		index = end
	}
	return commands, complete
}

func launcherCommands(words []commandWord) ([][]commandWord, bool) {
	if len(words) == 0 {
		return nil, true
	}
	switch baseName(words[0].value) {
	case "find", "gfind":
		return findCommands(words)
	case "xargs", "gxargs":
		command, complete := xargsCommand(words[1:])
		if len(command) > 0 {
			if !xargsReplaces(words[1 : len(words)-len(command)]) {
				// What arrives on standard input becomes further arguments.
				command = append(slices.Clone(command), commandWord{value: `"$@"`, dynamic: true})
			}
			return [][]commandWord{command}, complete
		}
		return nil, complete
	case "script":
		return scriptCommand(words[1:])
	case "git", "git.exe":
		return gitLaunchedCommands(words)
	case "flock":
		command, complete := flockCommand(words[1:])
		if len(command) > 0 {
			return [][]commandWord{command}, complete
		}
		return nil, complete
	case "watch":
		command, complete := watchCommand(words[1:])
		if len(command) > 0 {
			return [][]commandWord{command}, complete
		}
		return nil, complete
	case "parallel":
		command, complete := parallelCommand(words[1:])
		if len(command) > 0 {
			return [][]commandWord{command}, complete
		}
		return nil, complete
	default:
		if IsReconcExecutable(strings.ToLower(words[0].value)) {
			return reconcLaunchedCommand(words[1:])
		}
	}
	return nil, true
}

func flockCommand(words []commandWord) ([]commandWord, bool) {
	index := 0
	for index < len(words) {
		if words[index].dynamic {
			goto lockTarget
		}
		word := words[index].value
		switch {
		case word == "--":
			index++
			goto lockTarget
		case word == "-w" || word == "--wait" || word == "-E" || word == "--conflict-exit-code":
			if index+1 >= len(words) || words[index+1].dynamic {
				return nil, false
			}
			index += 2
		case strings.HasPrefix(word, "--wait=") || strings.HasPrefix(word, "--conflict-exit-code=") || strings.HasPrefix(word, "-w") && len(word) > 2 || strings.HasPrefix(word, "-E") && len(word) > 2:
			index++
		case word == "-s" || word == "--shared" || word == "-x" || word == "--exclusive" || word == "-u" || word == "--unlock" || word == "-n" || word == "--nb" || word == "--nonblock" || word == "-o" || word == "--close" || word == "-F" || word == "--no-fork" || word == "--verbose":
			index++
		case strings.HasPrefix(word, "-"):
			return nil, false
		default:
			goto lockTarget
		}
	}

lockTarget:
	if index >= len(words) || words[index].dynamic && !(words[index].known.Single && words[index].known.Path) {
		return nil, false
	}
	index++ // lock file, directory, or descriptor
	if index >= len(words) {
		return nil, true
	}
	if words[index].value == "-c" || words[index].value == "--command" {
		if index+1 >= len(words) || words[index+1].dynamic {
			return nil, false
		}
		return []commandWord{{value: "sh"}, {value: "-c"}, words[index+1]}, true
	}
	return words[index:], true
}

func watchCommand(words []commandWord) ([]commandWord, bool) {
	direct := false
	launched := func(command []commandWord) ([]commandWord, bool) {
		if direct || !slices.ContainsFunc(command, func(word commandWord) bool { return strings.ContainsAny(word.value, splittingCharacters) }) {
			return command, true
		}
		// Without --exec the words are one text for a shell.
		return []commandWord{{value: "sh"}, {value: "-c"}, {value: wordsSource(command)}}, allStatic(command)
	}
	for index := 0; index < len(words); index++ {
		if words[index].dynamic {
			return nil, false
		}
		word := words[index].value
		if word == "--" {
			return launched(words[index+1:])
		}
		if word == "-n" || word == "--interval" || word == "-q" || word == "--equexit" || word == "--shotsdir" {
			if index+1 >= len(words) || words[index+1].dynamic && !words[index+1].known.Single {
				return nil, false
			}
			index++
			continue
		}
		if strings.HasPrefix(word, "--interval=") || strings.HasPrefix(word, "--equexit=") || strings.HasPrefix(word, "--shotsdir=") || strings.HasPrefix(word, "-n") && len(word) > 2 || strings.HasPrefix(word, "-q") && len(word) > 2 {
			continue
		}
		direct = direct || word == "-x" || word == "--exec"
		if word == "-b" || word == "--beep" || word == "-c" || word == "--color" || word == "-d" || word == "--differences" || word == "-e" || word == "--errexit" || word == "-g" || word == "--chgexit" || word == "-p" || word == "--precise" || word == "-t" || word == "--no-title" || word == "-w" || word == "--no-wrap" || word == "-x" || word == "--exec" {
			continue
		}
		if strings.HasPrefix(word, "-") {
			return nil, false
		}
		return launched(words[index:])
	}
	return nil, true
}

// xargsCommand returns the utility xargs runs. GNU and BSD options are
// accepted separate, joined (`-n1`, `-I{}`), clustered (`-0rn1`), and in
// their long forms; an unknown option fails closed.
func xargsCommand(words []commandWord) ([]commandWord, bool) {
	for index := 0; index < len(words); index++ {
		if words[index].dynamic {
			return nil, false
		}
		word := words[index].value
		switch {
		case word == "--":
			return words[index+1:], true
		case strings.HasPrefix(word, "--"):
			name, _, joined := strings.Cut(word, "=")
			takesValue, known := xargsLongOptions[name]
			if !known || joined && !takesValue {
				return nil, false
			}
			if takesValue && !joined {
				index++
				if index >= len(words) || words[index].dynamic && !words[index].known.Single {
					return nil, false
				}
			}
		case len(word) > 1 && word[0] == '-':
			consumed, ok := xargsShortCluster(word[1:])
			if !ok {
				return nil, false
			}
			if consumed {
				index++
				if index >= len(words) || words[index].dynamic && !words[index].known.Single {
					return nil, false
				}
			}
		default:
			return words[index:], true
		}
	}
	return nil, true
}

// xargsReplaces reports an option that puts the input in place of a token
// instead of behind the last argument.
func xargsReplaces(options []commandWord) bool {
	return slices.ContainsFunc(options, func(word commandWord) bool {
		return strings.HasPrefix(word.value, "--replace") || len(word.value) > 1 && word.value[0] == '-' && word.value[1] != '-' && strings.ContainsAny(word.value, "IJi")
	})
}

// xargsLongOptions maps each GNU long option to whether it takes a value.
var xargsLongOptions = map[string]bool{
	"--arg-file": true, "--delimiter": true, "--eof": true, "--max-args": true,
	"--max-chars": true, "--max-lines": true, "--max-procs": true, "--process-slot-var": true,
	"--replace": true, "--exit": false, "--interactive": false, "--no-run-if-empty": false,
	"--null": false, "--open-tty": false, "--show-limits": false, "--verbose": false,
}

// xargsShortCluster parses one cluster of short options and reports whether
// its last option takes the next word as its value.
func xargsShortCluster(cluster string) (bool, bool) {
	for index := 0; index < len(cluster); index++ {
		switch option := cluster[index]; {
		case strings.IndexByte("0oprtx", option) >= 0:
		case strings.IndexByte("eil", option) >= 0:
			// GNU's optional value is joined only.
			return false, true
		case strings.IndexByte("EIJLPRSadns", option) >= 0:
			return index == len(cluster)-1, true
		default:
			return false, false
		}
	}
	return false, true
}

func allStatic(words []commandWord) bool {
	for _, word := range words {
		if word.dynamic {
			return false
		}
	}
	return true
}

func isAssignment(word string) bool {
	separator := strings.IndexByte(word, '=')
	if separator <= 0 {
		return false
	}
	for index, current := range word[:separator] {
		if (current >= 'a' && current <= 'z') || (current >= 'A' && current <= 'Z') || current == '_' || (index > 0 && current >= '0' && current <= '9') {
			continue
		}
		return false
	}
	return true
}

func isShell(word string) bool {
	switch baseName(word) {
	case "sh", "bash", "zsh", "dash", "ksh", "fish":
		return true
	default:
		return false
	}
}

func baseName(word string) string {
	word = strings.TrimSpace(word)
	if index := strings.LastIndexByte(word, '/'); index >= 0 {
		return word[index+1:]
	}
	return word
}

func dedupe(invocations []Invocation) []Invocation {
	if len(invocations) < 2 {
		return invocations
	}
	seen := make(map[string]struct{}, len(invocations))
	result := make([]Invocation, 0, len(invocations))
	for _, invocation := range invocations {
		var dynamicKey strings.Builder
		for _, dynamic := range invocation.DynamicWords {
			if dynamic {
				dynamicKey.WriteByte('1')
			} else {
				dynamicKey.WriteByte('0')
			}
		}
		key := strconv.FormatBool(invocation.EnvironmentChanged) + strconv.FormatBool(invocation.Forwarded) + invocation.Source + "\x00" + strings.Join(invocation.Words, "\x00") + "\x00" + strings.Join(invocation.Wrappers, "\x00") + "\x00" + dynamicKey.String()
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, invocation)
	}
	return result
}
