package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/shellcommand"
	"reconc.dev/reconc/internal/testresult"
)

func matchingPathsWithMatchers(matchers *runtimePathMatchers, paths, patterns []string) ([]string, error) {
	if len(patterns) == 0 || len(paths) == 0 {
		return nil, nil
	}
	out := []string{}
	for _, p := range paths {
		_, ok, err := matchAnyPaths(matchers, patterns, p)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func matchingPathsWithExclusions(matchers *runtimePathMatchers, paths, patterns, exclusions []string) ([]string, error) {
	matched, err := matchingPathsWithMatchers(matchers, paths, patterns)
	if err != nil || len(matched) == 0 || len(exclusions) == 0 {
		return matched, err
	}
	out := make([]string, 0, len(matched))
	for _, path := range matched {
		_, excluded, err := matchAnyPaths(matchers, exclusions, path)
		if err != nil {
			return nil, err
		}
		if !excluded {
			out = append(out, path)
		}
	}
	return out, nil
}

func matchingCommandsWithEvidence(evidence *commandEvidenceIndex, cache *commandInvocationCache, commands, expected []string, repoRoot string, match policy.CommandMatch) []string {
	if len(expected) == 0 {
		return nil
	}
	// Normalise both sides of the comparison so whitespace variation
	// can't defeat require_command / forbid_command, and so the literal
	// rule form matches commands that were transparently wrapped by a
	// CLI proxy (e.g. `rtk go test ...`) or anchored to an absolute
	// repo path by the agent runtime (e.g.
	// `cd /workspace/repo/sub && ...`). normalizeCommandSemantics
	// applies both transformations to expected and recorded sides.
	normalizedExpected := cache.normalizedExpectedCommands(expected, repoRoot)
	out := []string{}
	if evidence == nil {
		evidence = newCommandEvidenceIndex(ExecutionInputs{Commands: commands}, repoRoot)
	}
	for _, command := range evidence.commands {
		if commandMatchesExpected(command.normalized, normalizedExpected, match) {
			out = append(out, command.raw)
		}
	}
	return out
}

func matchingForbiddenCommandsWithCache(cache *commandInvocationCache, commands, expected []string, repoRoot string, match policy.CommandMatch) []string {
	hits, _ := analyzeForbiddenCommands(cache, commands, expected, repoRoot, match)
	return hits
}

func analyzeForbiddenCommands(cache *commandInvocationCache, commands, expected []string, repoRoot string, match policy.CommandMatch) (hits []string, complete bool) {
	found, complete := findForbiddenCommands(cache, commands, expected, repoRoot, match)
	hits = make([]string, len(found))
	for index, hit := range found {
		hits[index] = hit.command
	}
	return hits, complete
}

// forbiddenHit is one command that a rule forbids.
type forbiddenHit struct {
	command string
	// part is the forbidden invocation in it and expected the command of the
	// rule. They are empty when the command could not be analyzed.
	part, expected string
	// uncertain means that part only may be the forbidden command.
	uncertain bool
}

// advice says what to do about the hit, or "" for the general text.
func (hit forbiddenHit) advice(where string) string {
	switch {
	case hit.part == "":
		return ""
	case hit.uncertain:
		part := hit.part
		if len(part) > maxNamedInvocationBytes {
			part = truncateViolationUTF8(part, maxNamedInvocationBytes) + "..."
		}
		return fmt.Sprintf("%s may be %s, which is forbidden%s: an expansion in it is known only when it runs. Write the value, or quote a variable that holds one argument.",
			quote(part), quote(hit.expected), where)
	}
	return fmt.Sprintf("Do not run %s%s; revert or replace the invocation with an allowed alternative.", quote(hit.expected), where)
}

// maxNamedInvocationBytes bounds the invocation that an advice repeats.
const maxNamedInvocationBytes = 160

func findForbiddenCommands(cache *commandInvocationCache, commands, expected []string, repoRoot string, match policy.CommandMatch) (hits []forbiddenHit, complete bool) {
	complete = true
	normalizedExpected := cache.normalizedExpectedCommands(expected, repoRoot)
	if len(normalizedExpected) == 0 {
		return nil, observedCommandsComplete(cache, commands)
	}
	compiledExpected := make([]shellcommand.CompiledExpectation, 0, len(normalizedExpected))
	for _, expectedCommand := range normalizedExpected {
		compiledExpected = append(compiledExpected, cache.expectedMatcher(expectedCommand))
	}
	for _, command := range commands {
		observed := cache.observedInvocations(command)
		if !observed.complete {
			complete = false
			hits = append(hits, forbiddenHit{command: command})
			continue
		}
		hit := forbiddenHit{command: command, uncertain: true}
		for index, compiled := range compiledExpected {
			// Only a lockfile of an earlier release can hold a command that no
			// invocation can be. Its text still counts.
			if text := strings.Join(strings.Fields(command), " "); compiled.ForbidProblem() != "" &&
				(text == normalizedExpected[index] || match == policy.CommandMatchPrefix && strings.HasPrefix(text, normalizedExpected[index]+" ")) {
				hit.part, hit.expected, hit.uncertain = command, normalizedExpected[index], false
			}
		}
		for _, invocation := range observed.segments {
			for index, compiled := range compiledExpected {
				if compiled.ForbidProblem() != "" {
					continue
				}
				// Deny direction: fold the program name so a forbidden command
				// cannot be smuggled past the gate by changing its case on a
				// case-insensitive filesystem.
				// A certain match says more than one that is only possible.
				matched, uncertain := compiled.Match(invocation, match == policy.CommandMatchPrefix, true)
				if matched && hit.uncertain || uncertain && hit.part == "" {
					hit.part, hit.expected, hit.uncertain = strings.Join(slices.Concat(invocation.Wrappers, invocation.Words), " "), normalizedExpected[index], !matched
				}
			}
			if !hit.uncertain {
				break
			}
		}
		if hit.part != "" {
			hits = append(hits, hit)
		}
	}
	return hits, complete
}

func observedCommandsComplete(cache *commandInvocationCache, commands []string) bool {
	for _, command := range commands {
		if !cache.observedInvocations(command).complete {
			return false
		}
	}
	return true
}

const maxCommandSubstitutionDepth = 16

// executableCommandSegments returns every directly executable shell segment,
// including command substitutions inside double quotes and backticks. Single
// quoted text remains literal. The bounded recursion prevents adversarial hook
// payloads from turning policy evaluation into unbounded work.
func executableCommandSegments(command string, depth int) ([]shellcommand.Invocation, bool) {
	if depth > maxCommandSubstitutionDepth {
		return nil, false
	}
	return shellcommand.Invocations(command, maxCommandSubstitutionDepth-depth)
}

func matchingCommandResultsSinceWithEvidence(evidence *commandEvidenceIndex, cache *commandInvocationCache, results []CommandResult, expected []string, outcome string, repoRoot string, minimumEpoch uint64, scope contentScope, match policy.CommandMatch) ([]string, error) {
	if len(expected) == 0 {
		return nil, nil
	}
	// Normalise both sides of the comparison (whitespace + RTK prefix +
	// absolute repoRoot in cd). See matchingCommands for the rationale.
	normalizedExpected := cache.normalizedExpectedCommands(expected, repoRoot)
	if evidence == nil {
		evidence = newCommandEvidenceIndex(ExecutionInputs{CommandResults: results}, repoRoot)
	}
	// Results are in order of completion. For one command, the latest run on
	// content that is still current decides, so a failure ends an earlier
	// success until the command passes again or the content changes.
	matched := map[string][]*normalizedCommandEvidence{}
	order := []string{}
	for index := range evidence.results {
		result := &evidence.results[index]
		if result.content == nil {
			if result.epoch < minimumEpoch {
				continue
			}
		} else if current, err := scope.current(result.content); err != nil {
			return nil, err
		} else if !current {
			continue
		}
		// Tolerate trailing output REDIRECTIONS only (e.g. a rule
		// `cd x && go test ./...` is satisfied by a recorded
		// `cd x && go test ./... 2>&1` or `... > out.log`). Redirections
		// keep the command's own exit status, so a recorded success is
		// genuine. Pipes are deliberately NOT stripped: a pipeline's exit
		// status is the last stage's, so `go test ./... | tail` could
		// record success even when the test failed - tolerating it would
		// weaken require_command_success.
		if !result.strippedReady {
			result.stripped = stripTrailingRedirects(result.normalized)
			result.strippedReady = true
		}
		proves := result.normalized
		if result.outcome != outcome && outcome == CommandOutcomeSuccess {
			// A wrapper hides a success, but not whose failure this is.
			if inner := unwrappedTest(proves); inner != proves {
				proves = inner
			}
		}
		if !successfulCommandMatchesExpected(proves, normalizedExpected, match) {
			proves = result.stripped
			if !singleCommandMatchesExpected(proves, normalizedExpected, match) {
				continue
			}
		}
		tests, attributed := provenTests(proves, result.stripped, normalizedExpected)
		switch {
		case result.outcome == outcome:
			if _, known := matched[tests]; !known {
				order = append(order, tests)
			}
			matched[tests] = append(matched[tests], result)
		case attributed:
			// The commands of one rule are spellings of one test, so a later
			// failure of any of them ends an earlier success of another.
			clear(matched)
		case len(matched[tests]) > 0:
			// A failed chain ends only an earlier success of the same chain.
			matched[tests] = slices.DeleteFunc(matched[tests], func(run *normalizedCommandEvidence) bool { return run.stripped == result.stripped })
		}
	}
	out := []string{}
	for _, tests := range order {
		for _, run := range matched[tests] {
			out = append(out, run.raw)
		}
		delete(matched, tests)
	}
	return out, nil
}

var testWrapper = lazyregexp.New(`^(?:set -[a-zA-Z]+ (?:;|&&) |time |env |[A-Za-z_]\w*=[^\s"'$]* )+|(?: \|\| exit \d+)$`)

// unwrappedTest removes what surrounds a single command without running
// anything of its own.
func unwrappedTest(command string) string {
	return testWrapper.ReplaceAllString(command, "")
}

// contentScope decides whether the content a rule cares about is still the
// content a command ran on.
type contentScope struct {
	matchers *runtimePathMatchers
	patterns []string
	// ruleScope is the scope of the rule; content outside of it does not count.
	ruleScope []string
	// submodules finds the submodules among the paths. It may be nil.
	submodules *submoduleFinder
	// unstaged are the relevant paths that a commit leaves behind. Every run saw them.
	unstaged []string
	// advice says how these paths get into the commit or out of the way.
	advice string
}

// contentScope returns what decides whether a run still counts for a rule.
func (ctx *evalContext) contentScope(rule *policy.Rule, inputs ExecutionInputs) (contentScope, error) {
	scope := contentScope{matchers: ctx.matchers, patterns: rule.WhenPaths, ruleScope: rule.ScopePaths, submodules: ctx.submoduleFinder()}
	var err error
	if scope.unstaged, err = scope.relevant(inputs.Unstaged); err != nil {
		return scope, err
	}
	scope.unstaged = append(scope.unstaged, scope.neededBehind(inputs.Unstaged, scope.unstaged)...)
	if len(scope.unstaged) > 0 {
		scope.advice = scope.leftBehindAdvice(inputs)
	}
	return scope, nil
}

// unstagedDetail says why no run counts for a commit that leaves files of the rule
// behind. It is empty if there are none.
func (scope contentScope) unstagedDetail() string {
	if len(scope.unstaged) == 0 {
		return ""
	}
	return fmt.Sprintf("A run counts for this commit only without the changes that it leaves out: %s.", boundedPathList(scope.unstaged))
}

func (scope contentScope) current(content *ContentBinding) (bool, error) {
	if content.Unknown || len(scope.unstaged) > 0 {
		return false, nil
	}
	for _, changed := range [][]string{content.ChangedSince, content.ChangedDuringRun} {
		relevant, err := scope.relevant(changed)
		if err != nil || len(relevant) > 0 {
			return false, err
		}
	}
	return true, nil
}

func (scope contentScope) relevant(paths []string) ([]string, error) {
	paths = withoutGeneratedAdapters(paths)
	if len(scope.ruleScope) > 0 {
		inside, err := matchingPathsWithMatchers(scope.matchers, paths, scope.ruleScope)
		if err != nil {
			return nil, err
		}
		paths = append(slices.Clip(inside), scope.submodules.covered(paths, inside, scope.ruleScope)...)
	}
	if len(scope.patterns) == 0 || len(paths) == 0 {
		return paths, nil
	}
	relevant, err := scope.matching(paths)
	if err != nil {
		return nil, err
	}
	return append(relevant, scope.submodules.covered(paths, relevant, scope.patterns)...), nil
}

// submoduleFinder remembers for one evaluation which changed paths are
// directories. Git reports a submodule as one path, whatever changed in it.
type submoduleFinder struct {
	root        string
	directories map[string]bool
}

func (ctx *evalContext) submoduleFinder() *submoduleFinder {
	if ctx == nil {
		return nil
	}
	if ctx.submodules == nil {
		ctx.submodules = &submoduleFinder{root: ctx.repoRoot, directories: map[string]bool{}}
	}
	return ctx.submodules
}

// covered returns the submodules among paths that are not matched themselves
// and can hold a file of the patterns.
func (finder *submoduleFinder) covered(paths, matched, patterns []string) []string {
	if finder == nil {
		return nil
	}
	bases := make([]string, len(patterns))
	for index, pattern := range patterns {
		bases[index], _ = doublestar.SplitPattern(pattern)
	}
	var submodules []string
	for _, path := range paths {
		if !strings.HasSuffix(path, "/") && slices.ContainsFunc(bases, func(base string) bool {
			return base == "." || strings.HasPrefix(base+"/", path+"/") || strings.HasPrefix(path+"/", base+"/")
		}) && finder.directory(path) && !slices.Contains(matched, path) {
			submodules = append(submodules, path)
		}
	}
	return submodules
}

func (finder *submoduleFinder) directory(path string) bool {
	directory, known := finder.directories[path]
	if !known {
		info, err := os.Lstat(filepath.Join(finder.root, filepath.FromSlash(path)))
		directory = err == nil && info.IsDir()
		finder.directories[path] = directory
	}
	return directory
}

func (scope contentScope) matching(paths []string) ([]string, error) {
	if PatternHasAnyTemplateVar(scope.patterns) {
		relevant := []string{}
		for _, path := range paths {
			_, _, matched, err := MatchTemplateAny(scope.patterns, path)
			if err != nil {
				return nil, err
			}
			if matched {
				relevant = append(relevant, path)
			}
		}
		return relevant, nil
	}
	return matchingPathsWithMatchers(scope.matchers, paths, scope.patterns)
}

// proven reports whether nothing in the repository changed since the command
// ran.
func (content *ContentBinding) proven() bool {
	return !content.Unknown && len(content.ChangedSince) == 0 && len(content.ChangedDuringRun) == 0
}

// currentCommandResults drops receipts whose content changed. Consumers that
// see only command and outcome would otherwise take them for current.
func currentCommandResults(results []CommandResult) []CommandResult {
	if !slices.ContainsFunc(results, staleReceipt) {
		return results
	}
	return slices.DeleteFunc(slices.Clone(results), staleReceipt)
}

func staleReceipt(result CommandResult) bool {
	return result.Content != nil && !result.Content.proven()
}

// ranCommands finds the runs of an expected command, however they ended. A step of a
// chain counts if the chain succeeded, and a receipt answers for a session without a
// record of its own while the content is the one it ran on.
func ranCommands(ctx *evalContext, inputs ExecutionInputs, expected []string, match policy.CommandMatch) []string {
	repoRoot := ctxRepoRoot(ctx)
	if matched := matchingCommandsWithEvidence(ctx.commandEvidence, ctx.commandCache, inputs.Commands, expected, repoRoot, match); len(matched) > 0 {
		return matched
	}
	evidence := ctx.commandEvidence
	if evidence == nil {
		evidence = newCommandEvidenceIndex(inputs, repoRoot)
	}
	own := make(map[string]bool, len(inputs.Commands))
	for _, command := range inputs.Commands {
		own[command] = true
	}
	expected = ctx.commandCache.normalizedExpectedCommands(expected, repoRoot)
	var matched []string
	for index := range evidence.results {
		result := &evidence.results[index]
		if !own[result.raw] && (result.content == nil || !result.content.proven()) {
			continue
		}
		if commandMatchesExpected(result.normalized, expected, match) ||
			result.outcome == CommandOutcomeSuccess && successfulCommandMatchesExpected(result.normalized, expected, match) {
			matched = append(matched, result.raw)
		}
	}
	return matched
}

// maxStalePathsShown bounds the paths one explanation names.
const maxStalePathsShown = 8

// missingSuccessDetail explains why no recorded run of a required command
// counts. It returns "" when none is known.
func missingSuccessDetail(ctx *evalContext, inputs ExecutionInputs, expected []string, scope contentScope, minimumEpoch uint64, match policy.CommandMatch, violation *Violation) (string, error) {
	if detail := scope.unstagedDetail(); detail != "" {
		if violation != nil {
			violation.leavesChanges = scope.advice
		}
		return detail, nil
	}
	evidence := ctx.commandEvidence
	if evidence == nil {
		evidence = newCommandEvidenceIndex(inputs, ctx.repoRoot)
	}
	normalizedExpected := ctx.commandCache.normalizedExpectedCommands(expected, ctx.repoRoot)
	matches := func(command string) bool {
		return successfulCommandMatchesExpected(command, normalizedExpected, match) ||
			singleCommandMatchesExpected(stripTrailingRedirects(command), normalizedExpected, match)
	}
	for _, command := range inputs.UnfinishedCommands {
		if matches(normalizeCommandSemantics(command, ctx.repoRoot)) {
			return fmt.Sprintf("%s started, but the host hook cannot see how it ended.", quote(command)), nil
		}
	}
	for index := len(evidence.results) - 1; index >= 0; index-- {
		result := &evidence.results[index]
		if !matches(result.normalized) {
			if _, elsewhere, moved := strings.Cut(result.normalized, " && "); moved && result.outcome == CommandOutcomeSuccess &&
				strings.HasPrefix(result.normalized, "cd ") && matches(elsewhere) {
				return fmt.Sprintf("%s passed, but not in the directory the rule expects.", quote(result.raw)), nil
			}
			if result.outcome == CommandOutcomeFailure && result.epoch >= minimumEpoch && strings.Contains(result.normalized, " | ") && slices.ContainsFunc(chainParts(result.normalized), func(part chainPart) bool {
				return singleCommandMatchesExpected(part.command, normalizedExpected, match)
			}) {
				return fmt.Sprintf("%s ended with a failure, but behind a pipe that can be one of the filter. Run the tests without the pipe.", quote(result.raw)), nil
			}
			if tested, _, piped := strings.Cut(result.normalized, " | "); piped && result.epoch >= minimumEpoch && matches(tested) {
				return fmt.Sprintf("%s ran, but the pipe hides whether it passed. A shorter output that counts: `set -o pipefail; %s 2>&1 | tail -20`.", quote(result.raw), stripTrailingRedirects(tested)), nil
			}
			if result.outcome == CommandOutcomeSuccess && result.epoch >= minimumEpoch && slices.ContainsFunc(chainParts(result.normalized), func(part chainPart) bool {
				return part.enclosed && singleCommandMatchesExpected(part.command, normalizedExpected, match)
			}) {
				return fmt.Sprintf("%s passed, but the steps around the tests may have exchanged files, so nobody knows which content passed.", quote(result.raw)), nil
			}
			if result.epoch >= minimumEpoch && slices.ContainsFunc(normalizedExpected, func(one string) bool { return one != "" && strings.Contains(result.normalized, one) }) {
				return fmt.Sprintf("%s ran, but its result does not count, because it is not the required command alone.", quote(result.raw)), nil
			}
			continue
		}
		failed := result.outcome != CommandOutcomeSuccess
		if result.content == nil {
			if failed && result.epoch >= minimumEpoch {
				return fmt.Sprintf("The latest run of %s failed.", quote(result.raw)), nil
			}
			continue
		}
		if result.content.Unknown {
			continue
		}
		during, err := scope.relevant(result.content.ChangedDuringRun)
		if err != nil {
			return "", err
		}
		since, err := scope.relevant(result.content.ChangedSince)
		if err != nil {
			return "", err
		}
		switch {
		case !failed && inputs.UnboundPath != "" && (slices.Contains(during, inputs.UnboundPath) || slices.Contains(since, inputs.UnboundPath)):
			return inputs.ContentUnknown, nil
		case failed && len(during)+len(since) == 0:
			if violation != nil && result.outcome == CommandOutcomeFailure && result.content.proven() {
				violation.FailedCommand = result.raw
				violation.FailedIDs = result.content.Failures
				names := result.content.Failures
				if len(names) != 0 {
					var shown []string
					for _, name := range names[:min(len(names), 3)] {
						shown = append(shown, testresult.Display(name))
					}
					violation.FailingTests = strings.Join(shown, ", ")
					if len(names) > 3 {
						violation.FailingTests += fmt.Sprintf(" and %d more", len(names)-3)
					}
					return fmt.Sprintf("%s fails on the present content: %s. Fix the cause and run it again.", testresult.Display(result.raw), violation.FailingTests), nil
				}
			}
			return fmt.Sprintf("The latest run of %s failed on the current content.", quote(result.raw)), nil
		case failed:
			continue
		case len(during) > 0:
			return fmt.Sprintf("%s passed, but %s changed while it ran. Run it once more. If that changes again, the command writes there itself every time and another run cannot help: ignore the file in Git or write it outside of the checked paths.", quote(result.raw), boundedPathList(during)), nil
		case len(since) > 0:
			return fmt.Sprintf("%s passed earlier, but %s changed since.", quote(result.raw), boundedPathList(since)), nil
		}
	}
	return inputs.ContentUnknown, nil
}

func boundedPathList(paths []string) string {
	if len(paths) <= maxStalePathsShown {
		return joinForHumans(paths)
	}
	return fmt.Sprintf("%s and %d more", strings.Join(paths[:maxStalePathsShown], ", "), len(paths)-maxStalePathsShown)
}

// provenTests names what a run decides about: the expected command whose tests it
// runs, in any spelling and also as a part of a chain, or the run itself.
// attributed is false for a chain of several commands, whose failure does not
// tell which of them failed.
func provenTests(command, text string, expected []string) (tests string, attributed bool) {
	runs := func(command string) string {
		index := slices.IndexFunc(expected, func(candidate string) bool {
			return command == candidate || shellcommand.RunsSameTests(command, candidate)
		})
		if index < 0 {
			return ""
		}
		return expected[index]
	}
	if tests = runs(command); tests != "" {
		return tests, true
	}
	for _, part := range chainParts(command) {
		if tests = runs(part.command); tests != "" && !part.enclosed {
			return tests, part.alone
		}
	}
	return text, true
}

// severalCalls marks a command line that is more than one plain command.
var severalCalls = lazyregexp.New(`[&=;(){}]|^(?:\S*/)?g?(?:time|timeout|nice|nohup|stdbuf|env|command|caffeinate|noglob|nocorrect) `)

// chainPart is one command of a command line.
type chainPart struct {
	command string
	// alone and enclosed are what shellcommand.Call says about it.
	alone, enclosed bool
}

// chainParts returns the commands that succeeded when command did, if it is more
// than one plain command.
func chainParts(command string) []chainPart {
	if !severalCalls.MatchString(command) {
		return nil
	}
	calls := shellcommand.SuccessfulCalls(command)
	parts := make([]chainPart, len(calls))
	for index, call := range calls {
		parts[index] = chainPart{command: stripTrailingRedirects(call.CommandLine()), alone: call.Alone, enclosed: call.Enclosed}
	}
	return parts
}

// successfulCommandMatchesExpected reports whether a success of command is one
// of an expected command. A chain joined by && succeeds only when each of its
// commands did, and a variable such as CI in front of one selects no test. What
// passed between steps that may exchange files proves no content.
func successfulCommandMatchesExpected(command string, expected []string, match policy.CommandMatch) bool {
	if singleCommandMatchesExpected(command, expected, match) {
		return true
	}
	if !slices.ContainsFunc(expected, func(candidate string) bool {
		// Reading a command line costs more than looking for the name of a program.
		program, _, _ := strings.Cut(candidate, " ")
		return strings.Contains(command, program)
	}) {
		return false
	}
	return slices.ContainsFunc(chainParts(command), func(part chainPart) bool {
		return !part.enclosed && singleCommandMatchesExpected(part.command, expected, match)
	})
}

// singleCommandMatchesExpected is the same for one command. Only its text may
// come without the redirects at its end: in a chain they tell what the last
// step writes.
func singleCommandMatchesExpected(command string, expected []string, match policy.CommandMatch) bool {
	for _, candidate := range expected {
		if command == candidate || shellcommand.RunsSameTests(command, candidate) ||
			match == policy.CommandMatchPrefix && shellcommand.ExtendsSuccessArguments(command, candidate) {
			return true
		}
	}
	return false
}

func normalizeExpectedCommands(expected []string, repoRoot string) []string {
	out := make([]string, 0, len(expected))
	for _, e := range expected {
		if normalized := normalizeCommandSemantics(e, repoRoot); normalized != "" {
			out = append(out, normalized)
		}
	}
	return out
}

// commandMatchesExpected compares one normalized recorded command
// against the normalized expected commands. Exact mode requires
// equality or another spelling of the same tests, with any redirects at
// its end; prefix mode (opt-in via command_match) also accepts the
// expected command extended at a token boundary, so
// "pip install" matches "pip install requests" but never
// "pip installer".
func commandMatchesExpected(normalized string, normalizedExpected []string, match policy.CommandMatch) bool {
	for _, e := range normalizedExpected {
		if normalized == e {
			return true
		}
		if match == policy.CommandMatchPrefix && strings.HasPrefix(normalized, e+" ") {
			return true
		}
	}
	return singleCommandMatchesExpected(stripTrailingRedirects(normalized), normalizedExpected, policy.CommandMatchExact)
}

// ruleCommandMatchMode returns the compiled command_match mode; absent means
// exact.
func ruleCommandMatchMode(rule *policy.Rule) policy.CommandMatch {
	if rule == nil {
		return policy.CommandMatchExact
	}
	return rule.CommandMatch
}

func latestWriteEpoch(paths []string, epochs map[string]uint64) uint64 {
	var latest uint64
	for _, path := range paths {
		if epochs[path] > latest {
			latest = epochs[path]
		}
	}
	return latest
}

// stripTrailingRedirects removes trailing shell output-redirection clauses from
// a whitespace-normalized command, leaving the command and its arguments and
// any pipeline intact. It strips forms like ` 2>&1`, ` > file`, ` >>log`,
// ` 2> err`, ` < in`; it never strips a pipe (`| ...`) or a plain argument, so
// it cannot mask a failed pipeline or count a different command as success.
// Used only by require_command_success matching (matchingCommandResults), never
// by forbid_command, so forbid semantics stay exact.
func stripTrailingRedirects(cmd string) string {
	if !strings.ContainsAny(cmd, "<>") {
		// Without a redirection there is nothing to parse for.
		return strings.TrimSpace(cmd)
	}
	stripped, complete := shellcommand.StripTrailingRedirects(cmd)
	if !complete {
		return cmd
	}
	return stripped
}

func matchingClaimsWithEvidence(evidence *commandEvidenceIndex, claims, expected []string) []string {
	if len(expected) == 0 {
		return nil
	}
	// Normalise both sides of the comparison so claim whitespace
	// variation can't defeat require_claim.
	expectedSet := map[string]struct{}{}
	for _, e := range expected {
		expectedSet[normalizeWhitespace(e)] = struct{}{}
	}
	out := []string{}
	if evidence == nil {
		evidence = newCommandEvidenceIndex(ExecutionInputs{Claims: claims}, "")
	}
	for _, claim := range evidence.claims {
		if _, ok := expectedSet[claim.normalized]; ok {
			out = append(out, claim.raw)
		}
	}
	return out
}

// --- Violation building + explanations ---
