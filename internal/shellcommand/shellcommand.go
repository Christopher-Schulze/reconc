// Package shellcommand performs bounded, AST-based discovery of commands that
// a Bash-compatible shell string can execute. It covers compound commands,
// common command wrappers, nested shell -c/eval bodies, and command/process
// substitutions without executing or expanding untrusted input.
package shellcommand

import (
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
	// EnvironmentChanged reports an assignment prefix (`VAR=x cmd`) or an
	// `env` wrapper: either can redirect what an otherwise read-only program
	// executes (GIT_EXTERNAL_DIFF, LD_PRELOAD, RIPGREP_CONFIG_PATH, ...).
	EnvironmentChanged bool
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
}

// parserState owns one non-concurrent mvdan parser for one bounded analysis.
// The dependency documents that Parser.Parse may be reused after a parse has
// finished, but not concurrently. Keeping the state local instead of pooling
// it also prevents parser-internal source buffers and AST allocation batches
// from outliving the command analysis that created them; only the bounded
// recentParses trees do.
type parserState struct {
	parser *syntax.Parser
}

func newParserState() parserState {
	return parserState{parser: syntax.NewParser(syntax.Variant(syntax.LangBash))}
}

var parseShellCommand = func(state *parserState, command, name string) (*syntax.File, error) {
	return state.parser.Parse(strings.NewReader(command), name)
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
	compiled := CompiledExpectation{invocations: invocations, complete: reason == IncompleteNone}
	if len(invocations) == 1 {
		words := invocations[0].Words
		compiled.gitSubcommand = len(words) > 1 && !strings.HasPrefix(words[1], "-") && baseName(words[0]) == "git"
	}
	return compiled
}

// Match compares one observed invocation against this precompiled expected
// command. The result is identical to Match/MatchFoldingExecutable, including
// uncertainty for incomplete or dynamic syntax.
func (e CompiledExpectation) Match(invocation Invocation, prefix, foldExecutable bool) (matched, uncertain bool) {
	if !e.complete || len(e.invocations) != 1 {
		return false, true
	}
	return matchInvocation(invocation, e.invocations[0], prefix, foldExecutable, e.gitSubcommand)
}

func matchInvocation(invocation, target Invocation, prefix, foldExecutable, gitSubcommand bool) (matched, uncertain bool) {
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
	// Deny direction only: Git's global options precede the subcommand, so a
	// rule forbidding "git clean" must also see "git -C dir clean". Evidence
	// matching stays literal and never credits a command run elsewhere.
	if foldExecutable && gitSubcommand {
		var resolved bool
		invocation, resolved = gitSubcommandInvocation(invocation)
		if !resolved {
			return false, true
		}
	}
	for index := 1; index < len(target.Words); index++ {
		if index >= len(invocation.Words) {
			return false, false
		}
		if index < len(invocation.DynamicWords) && invocation.DynamicWords[index] {
			return false, true
		}
		if invocation.Words[index] != target.Words[index] {
			return false, false
		}
	}
	if prefix || len(invocation.Words) == len(target.Words) {
		return true, false
	}
	if anyDynamic(invocation.DynamicWords[len(target.Words):]) {
		return false, true
	}
	return false, false
}

// gitSubcommandInvocation drops Git's global options and their values so the
// subcommand occupies the position a policy names. It reports false when a
// global option or its value is dynamic or malformed, which callers treat as
// uncertain and therefore fail closed in the deny direction.
func gitSubcommandInvocation(invocation Invocation) (Invocation, bool) {
	index := 1
	for index < len(invocation.Words) {
		if index < len(invocation.DynamicWords) && invocation.DynamicWords[index] {
			return invocation, false
		}
		word := invocation.Words[index]
		if !strings.HasPrefix(word, "-") {
			if index == 1 {
				// No global options: the subcommand already sits in place.
				return invocation, true
			}
			words := append([]string{invocation.Words[0]}, invocation.Words[index:]...)
			dynamic := make([]bool, len(words))
			if len(invocation.DynamicWords) > 0 {
				dynamic[0] = invocation.DynamicWords[0]
			}
			if index < len(invocation.DynamicWords) {
				copy(dynamic[1:], invocation.DynamicWords[index:])
			}
			invocation.Words, invocation.DynamicWords = words, dynamic
			return invocation, true
		}
		option, _, joined := strings.Cut(word, "=")
		switch option {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env":
			if !joined {
				index++
				if index >= len(invocation.Words) || index < len(invocation.DynamicWords) && invocation.DynamicWords[index] {
					return invocation, false
				}
			}
		case "-p", "--paginate", "-P", "--no-pager", "--no-replace-objects", "--bare", "--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs", "--no-optional-locks", "--no-lazy-fetch", "--no-advice":
			if joined {
				return invocation, false
			}
		case "--exec-path":
			if !joined {
				invocation.Words, invocation.DynamicWords = invocation.Words[:1], invocation.DynamicWords[:min(1, len(invocation.DynamicWords))]
				return invocation, true
			}
		case "-v", "--version", "-h", "--help", "--html-path", "--man-path", "--info-path":
			invocation.Words, invocation.DynamicWords = invocation.Words[:1], invocation.DynamicWords[:min(1, len(invocation.DynamicWords))]
			return invocation, true
		default:
			// Joined short forms such as -Cdir or -ckey=value carry their value.
			if !strings.HasPrefix(word, "-C") && !strings.HasPrefix(word, "-c") {
				return invocation, false
			}
		}
		index++
	}
	return invocation, true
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
	return invocationsAt(state, command, maxDepth, 0)
}

// StripTrailingRedirects removes only syntactic redirections that form the
// final suffix of a valid Bash command. Quoted and escaped redirect-looking
// arguments are ordinary words in the AST and remain untouched. The boolean
// is false when parsing or bounded analysis cannot prove the transformation.
func StripTrailingRedirects(command string) (string, bool) {
	command = strings.TrimSpace(command)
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
		end = candidateStart
		for end > 0 && (command[end-1] == ' ' || command[end-1] == '\t' || command[end-1] == '\r' || command[end-1] == '\n') {
			end--
		}
		stripped = true
	}
	if !stripped {
		return command, true
	}
	result := strings.TrimSpace(command[:end])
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

func invocationsAt(state *parserState, command string, maxDepth, depth int) ([]Invocation, IncompleteReason) {
	if depth > maxDepth {
		return nil, IncompleteNestingDepth
	}
	file, err := state.parse(command, "hook-command")
	if err != nil {
		return nil, IncompleteUnparsable
	}
	known := literalVariables(file)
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
		words := commandWords(call.Args, known.at(call))
		effective, wrapped, resolved := effectiveWords(words)
		if !resolved || len(effective) == 0 || effective[0].dynamic {
			note(IncompleteDynamicCommand)
			return true
		}
		invocation := invocationFromWords(effective)
		if !wrapped {
			invocation.Source = wordsSource(words)
		}
		invocation.EnvironmentChanged = environmentChanged || len(call.Assigns) > 0 || wrapperWordsInclude(words[:len(words)-len(effective)], "env")
		result = append(result, invocation)

		nestedCommand, nestedResolved := nestedCommandString(effective)
		if !nestedResolved {
			note(IncompleteDynamicCommand)
		} else if nestedCommand != "" {
			nestedInvocations, nestedReason := invocationsAt(state, nestedCommand, maxDepth, nestingDepth+1)
			result = append(result, nestedInvocations...)
			note(nestedReason)
		} else if body := bodies[call]; body != "" && readsShellInput(effective) {
			nestedInvocations, nestedReason := invocationsAt(state, body, maxDepth, nestingDepth+1)
			result = append(result, nestedInvocations...)
			note(nestedReason)
		}
		launchedCommands, launchersResolved := launcherCommands(effective)
		if !launchersResolved {
			note(IncompleteDynamicCommand)
		}
		for _, launchedWords := range launchedCommands {
			launched, launchedWrapped, launchedResolved := effectiveWords(launchedWords)
			if !launchedResolved || len(launched) == 0 || launched[0].dynamic {
				note(IncompleteDynamicCommand)
				continue
			}
			launchedInvocation := invocationFromWords(launched)
			if !launchedWrapped {
				launchedInvocation.Source = wordsSource(launchedWords)
			}
			result = append(result, launchedInvocation)
			launchedNested, launchedNestedResolved := nestedCommandString(launched)
			if !launchedNestedResolved {
				note(IncompleteDynamicCommand)
				continue
			}
			if launchedNested == "" {
				continue
			}
			nestedInvocations, nestedReason := invocationsAt(state, launchedNested, maxDepth, nestingDepth+1)
			result = append(result, nestedInvocations...)
			note(nestedReason)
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
	// For a dynamic word: single is true if it cannot split, path if it is a
	// path, and program is the certain name at the end of that path.
	single, path bool
	program      string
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
					resolved.single, resolved.path, resolved.program = pathShape(word, scope.directories)
				}
			}
			result = append(result, resolved)
		}
	}
	return result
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
	return expand.Braces(split), true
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
func staticWordPartsIn(parts []syntax.WordPart, insideDoubleQuotes bool, values map[string]string) (string, bool) {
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

func renderedWord(word *syntax.Word) string {
	var rendered strings.Builder
	if err := syntax.NewPrinter().Print(&rendered, word); err != nil {
		return "<dynamic>"
	}
	return rendered.String()
}

func wrapperWordsInclude(wrappers []commandWord, name string) bool {
	for _, word := range wrappers {
		if baseName(word.value) == name {
			return true
		}
	}
	return false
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
	for _, word := range words {
		if word.dynamic {
			return "", false
		}
	}
	return wordsSource(words), true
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
// command they launch. A chain that ends in `env` without a command launches no
// other program: env then only prints the environment, so it is the complete
// invocation of that env with its options. Every other wrapper without a
// command stays unresolved, because several of them start a shell (unshare,
// chroot, nsenter, pkexec, sudo -i) whose commands could arrive on stdin.
func effectiveWords(words []commandWord) ([]commandWord, bool, bool) {
	index := 0
	wrapped := false
	last := -1
	for index < len(words) {
		if words[index].dynamic && words[index].program != "" {
			words = slices.Clone(words)
			words[index] = commandWord{value: unknownDirectory + words[index].program}
		}
		if words[index].dynamic || words[index].glob {
			return nil, wrapped, false
		}
		last = index
		switch baseName(words[index].value) {
		case "command":
			index++
			wrapped = true
			if index < len(words) && (words[index].value == "-v" || words[index].value == "-V") {
				return words[index-1:], false, true
			}
			for index < len(words) && (words[index].value == "-p" || words[index].value == "--") {
				index++
			}
		case "builtin":
			index++
			wrapped = true
		case "exec":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipExecOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "env":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipEnvOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "sudo", "doas":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipPrivilegeOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "nohup":
			index++
			wrapped = true
			if index < len(words) && words[index].value == "--" {
				index++
			} else if index < len(words) && strings.HasPrefix(words[index].value, "-") {
				return nil, wrapped, false
			}
		case "rtk":
			index++
			wrapped = true
		case "nice", "gnice":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipNiceOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "timeout", "gtimeout":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipTimeoutOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "setsid":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipNoArgumentOptions(words, index, "-c", "--ctty", "-f", "--fork", "-w", "--wait")
			if !resolved {
				return nil, wrapped, false
			}
		case "stdbuf", "gstdbuf":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipStdbufOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "time":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipTimeOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "caffeinate", "ionice", "arch":
			classify := map[string]func(string) (int, bool){"caffeinate": classifyCaffeinateOption, "ionice": classifyIoniceOption, "arch": classifyArchOption}[baseName(words[index].value)]
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipDispatcherOptions(words, index, classify)
			if !resolved {
				return nil, wrapped, false
			}
		case "chroot":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipChrootOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "taskset":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipTasksetOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "bwrap":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipBwrapOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "unshare":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipUnshareOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "nsenter":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipNsenterOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "pkexec":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipPkexecOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "busybox":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipBusyboxApplet(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		case "systemd-run":
			index++
			wrapped = true
			var resolved bool
			index, resolved = skipSystemdRunOptions(words, index)
			if !resolved {
				return nil, wrapped, false
			}
		default:
			return words[index:], wrapped, true
		}
	}
	if last >= 0 && (baseName(words[last].value) == "env" || last == len(words)-1 && slices.Contains([]string{"exec", "arch", "caffeinate"}, words[last].value)) {
		// `exec >log` only moves the output of the shell itself, and `arch`
		// prints the architecture.
		return words[last:], last > 0, true
	}
	return nil, wrapped, true
}

func skipEnvOptions(words []commandWord, index int) (int, bool) {
	for index < len(words) {
		if words[index].dynamic && !dynamicAssignment(words[index]) {
			return index, false
		}
		word := words[index].value
		if isAssignment(word) {
			index++
			continue
		}
		if word == "--" {
			return index + 1, true
		}
		if word == "-S" || word == "--split-string" || strings.HasPrefix(word, "--split-string=") {
			return index, false
		}
		if word == "-u" || word == "--unset" || word == "-C" || word == "--chdir" {
			if index+1 >= len(words) || words[index+1].dynamic {
				return index, false
			}
			index += 2
			continue
		}
		if strings.HasPrefix(word, "--unset=") || strings.HasPrefix(word, "--chdir=") || word == "-i" || word == "--ignore-environment" || word == "-0" || word == "--null" || word == "-v" || word == "--debug" {
			index++
			continue
		}
		if strings.HasPrefix(word, "-") {
			return index, false
		}
		break
	}
	return index, true
}

func dynamicAssignment(word commandWord) bool {
	if !word.dynamic {
		return isAssignment(word.value)
	}
	separator := strings.IndexByte(word.value, '=')
	return separator > 0 && isAssignment(word.value[:separator]+"=x")
}

func skipPrivilegeOptions(words []commandWord, index int) (int, bool) {
	for index < len(words) {
		if words[index].dynamic {
			return index, false
		}
		word := words[index].value
		if isAssignment(word) {
			index++
			continue
		}
		if word == "--" {
			return index + 1, true
		}
		if word == "-u" || word == "-g" || word == "-h" || word == "-p" || word == "-r" || word == "-t" || word == "-C" || word == "-D" || word == "--user" || word == "--group" || word == "--host" || word == "--prompt" || word == "--role" || word == "--type" || word == "--chdir" {
			if index+1 >= len(words) || words[index+1].dynamic {
				return index, false
			}
			index += 2
			continue
		}
		if strings.HasPrefix(word, "--user=") || strings.HasPrefix(word, "--group=") || strings.HasPrefix(word, "--host=") || strings.HasPrefix(word, "--prompt=") || strings.HasPrefix(word, "--role=") || strings.HasPrefix(word, "--type=") || strings.HasPrefix(word, "--chdir=") || word == "-A" || word == "--askpass" || word == "-E" || word == "--preserve-env" || word == "-H" || word == "--set-home" || word == "-n" || word == "--non-interactive" || word == "-S" || word == "--stdin" || word == "-i" || word == "--login" {
			index++
			continue
		}
		if strings.HasPrefix(word, "-") {
			return index, false
		}
		break
	}
	return index, true
}

func skipExecOptions(words []commandWord, index int) (int, bool) {
	for index < len(words) {
		if words[index].dynamic {
			return index, false
		}
		word := words[index].value
		switch {
		case word == "--":
			return index + 1, true
		case word == "-a" || word == "--argv0":
			if index+1 >= len(words) || words[index+1].dynamic {
				return index, false
			}
			index += 2
		case strings.HasPrefix(word, "--argv0=") || word == "-c" || word == "-l" || word == "-cl" || word == "-lc":
			index++
		case strings.HasPrefix(word, "-"):
			return index, false
		default:
			return index, true
		}
	}
	return index, true
}

func skipNiceOptions(words []commandWord, index int) (int, bool) {
	for index < len(words) {
		if words[index].dynamic {
			return index, false
		}
		word := words[index].value
		switch {
		case word == "--":
			return index + 1, true
		case word == "-n" || word == "--adjustment":
			if index+1 >= len(words) || words[index+1].dynamic {
				return index, false
			}
			index += 2
		case strings.HasPrefix(word, "--adjustment=") || negativeDecimal(word):
			index++
		case strings.HasPrefix(word, "-"):
			return index, false
		default:
			return index, true
		}
	}
	return index, true
}

func negativeDecimal(word string) bool {
	if len(word) < 2 || word[0] != '-' {
		return false
	}
	for _, character := range word[1:] {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

func skipTimeoutOptions(words []commandWord, index int) (int, bool) {
	afterOptions := false
	for index < len(words) {
		if words[index].dynamic {
			return index, false
		}
		word := words[index].value
		if afterOptions || !strings.HasPrefix(word, "-") || word == "-" {
			if index+1 >= len(words) {
				return index, false
			}
			return index + 1, true
		}
		switch {
		case word == "--":
			afterOptions = true
			index++
		case word == "-k" || word == "--kill-after" || word == "-s" || word == "--signal":
			if index+1 >= len(words) || words[index+1].dynamic {
				return index, false
			}
			index += 2
		case strings.HasPrefix(word, "--kill-after=") || strings.HasPrefix(word, "--signal=") || word == "--foreground" || word == "--preserve-status" || word == "--verbose":
			index++
		default:
			return index, false
		}
	}
	return index, false
}

func skipNoArgumentOptions(words []commandWord, index int, allowed ...string) (int, bool) {
	for index < len(words) {
		if words[index].dynamic {
			return index, false
		}
		word := words[index].value
		if word == "--" {
			return index + 1, true
		}
		if !strings.HasPrefix(word, "-") {
			return index, true
		}
		recognized := false
		for _, option := range allowed {
			if word == option {
				recognized = true
				break
			}
		}
		if !recognized {
			return index, false
		}
		index++
	}
	return index, true
}

func skipStdbufOptions(words []commandWord, index int) (int, bool) {
	for index < len(words) {
		if words[index].dynamic {
			return index, false
		}
		word := words[index].value
		if word == "--" {
			return index + 1, true
		}
		if word == "-i" || word == "-o" || word == "-e" || word == "--input" || word == "--output" || word == "--error" {
			if index+1 >= len(words) || words[index+1].dynamic {
				return index, false
			}
			index += 2
			continue
		}
		if strings.HasPrefix(word, "-i") || strings.HasPrefix(word, "-o") || strings.HasPrefix(word, "-e") || strings.HasPrefix(word, "--input=") || strings.HasPrefix(word, "--output=") || strings.HasPrefix(word, "--error=") {
			index++
			continue
		}
		if strings.HasPrefix(word, "-") {
			return index, false
		}
		return index, true
	}
	return index, true
}

func skipTimeOptions(words []commandWord, index int) (int, bool) {
	for index < len(words) {
		if words[index].dynamic {
			return index, false
		}
		word := words[index].value
		if word == "--" {
			return index + 1, true
		}
		if word == "-o" || word == "--output" || word == "-f" || word == "--format" {
			if index+1 >= len(words) || words[index+1].dynamic {
				return index, false
			}
			index += 2
			continue
		}
		if strings.HasPrefix(word, "--output=") || strings.HasPrefix(word, "--format=") || word == "-a" || word == "--append" || word == "-p" || word == "--portability" || word == "-l" || word == "-h" || word == "-lp" || word == "-v" || word == "--verbose" || word == "-q" || word == "--quiet" {
			index++
			continue
		}
		if strings.HasPrefix(word, "-") {
			return index, false
		}
		return index, true
	}
	return index, true
}

func skipChrootOptions(words []commandWord, index int) (int, bool) {
	for index < len(words) {
		if words[index].dynamic {
			return index, false
		}
		word := words[index].value
		if word == "--" {
			index++
			break
		}
		if word == "--userspec" || word == "--groups" || word == "--skip-chdir" {
			if word == "--skip-chdir" {
				index++
				continue
			}
			if index+1 >= len(words) || words[index+1].dynamic {
				return index, false
			}
			index += 2
			continue
		}
		if strings.HasPrefix(word, "--userspec=") || strings.HasPrefix(word, "--groups=") {
			index++
			continue
		}
		if strings.HasPrefix(word, "-") {
			return index, false
		}
		break
	}
	if index >= len(words) || words[index].dynamic || index+1 >= len(words) {
		return index, false
	}
	return index + 1, true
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
		return "", false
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
			return index, isCommand, isCommand || word.path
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
var findOperandTests = []string{"-name", "-iname", "-path", "-ipath", "-wholename", "-regex", "-iregex", "-newer", "-anewer", "-cnewer", "-samefile",
	"-maxdepth", "-mindepth", "-mtime", "-mmin", "-size", "-type", "-user", "-group", "-perm"}

func launcherCommands(words []commandWord) ([][]commandWord, bool) {
	if len(words) == 0 {
		return nil, true
	}
	switch baseName(words[0].value) {
	case "find":
		var commands [][]commandWord
		complete := true
		expression := false
		for index := 1; index < len(words); index++ {
			if words[index].dynamic {
				// A dynamic find argument can become a path, predicate,
				// expression operator, or launcher at runtime. Only a path in
				// front of the expression and the one operand of a test cannot.
				operand := slices.Contains(findOperandTests, words[index-1].value) && words[index].single
				complete = complete && (operand || !expression && words[index].path)
				continue
			}
			expression = expression || strings.HasPrefix(words[index].value, "-") || words[index].value == "(" || words[index].value == "!"
			if words[index].value != "-exec" && words[index].value != "-execdir" && words[index].value != "-ok" && words[index].value != "-okdir" {
				continue
			}
			start := index + 1
			end := start
			for end < len(words) && (words[end].dynamic || words[end].value != ";" && words[end].value != `\;` && words[end].value != "+") {
				end++
			}
			if start < end {
				commands = append(commands, words[start:end])
				for _, word := range words[start:end] {
					complete = complete && !word.dynamic
				}
			} else {
				complete = false
			}
			index = end
		}
		return commands, complete
	case "xargs":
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
	}
	return nil, true
}

func flockCommand(words []commandWord) ([]commandWord, bool) {
	index := 0
	for index < len(words) {
		if words[index].dynamic {
			return nil, false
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
	if index >= len(words) || words[index].dynamic {
		return nil, false
	}
	index++ // lock file, directory, or descriptor
	if index >= len(words) {
		return nil, true
	}
	if words[index].dynamic {
		return nil, false
	}
	if words[index].value == "-c" || words[index].value == "--command" {
		if index+1 >= len(words) || words[index+1].dynamic {
			return nil, false
		}
		return []commandWord{{value: "sh"}, {value: "-c"}, words[index+1]}, true
	}
	return words[index:], allStatic(words[index:])
}

func watchCommand(words []commandWord) ([]commandWord, bool) {
	for index := 0; index < len(words); index++ {
		if words[index].dynamic {
			return nil, false
		}
		word := words[index].value
		if word == "--" {
			return words[index+1:], allStatic(words[index+1:])
		}
		if word == "-n" || word == "--interval" || word == "-q" || word == "--equexit" || word == "--shotsdir" {
			if index+1 >= len(words) || words[index+1].dynamic {
				return nil, false
			}
			index++
			continue
		}
		if strings.HasPrefix(word, "--interval=") || strings.HasPrefix(word, "--equexit=") || strings.HasPrefix(word, "--shotsdir=") || strings.HasPrefix(word, "-n") && len(word) > 2 || strings.HasPrefix(word, "-q") && len(word) > 2 {
			continue
		}
		if word == "-b" || word == "--beep" || word == "-c" || word == "--color" || word == "-d" || word == "--differences" || word == "-e" || word == "--errexit" || word == "-g" || word == "--chgexit" || word == "-p" || word == "--precise" || word == "-t" || word == "--no-title" || word == "-w" || word == "--no-wrap" || word == "-x" || word == "--exec" {
			continue
		}
		if strings.HasPrefix(word, "-") {
			return nil, false
		}
		return words[index:], allStatic(words[index:])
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
			return words[index+1:], allStatic(words[index+1:])
		case strings.HasPrefix(word, "--"):
			name, _, joined := strings.Cut(word, "=")
			takesValue, known := xargsLongOptions[name]
			if !known || joined && !takesValue {
				return nil, false
			}
			if takesValue && !joined {
				index++
				if index >= len(words) || words[index].dynamic {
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
				if index >= len(words) || words[index].dynamic {
					return nil, false
				}
			}
		default:
			return words[index:], allStatic(words[index:])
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
		key := strconv.FormatBool(invocation.EnvironmentChanged) + invocation.Source + "\x00" + strings.Join(invocation.Words, "\x00") + "\x00" + dynamicKey.String()
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, invocation)
	}
	return result
}
