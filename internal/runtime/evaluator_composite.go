package runtime

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/templates"
)

// Composite rule evaluation (W26): all_of / any_of / not.
//
// A composite rule has its own when_paths to determine WHEN it
// applies, and a `checks` list that runs against the same write paths
// that triggered the parent. Each sub-check is evaluated with the
// parent's template captures substituted into the check's path / file
// / args / etc.
//
// Decision rules (per write-path context):
//   - all_of: ALL checks must pass (any check failure = composite fails)
//   - any_of: AT LEAST ONE check must pass (all-fail = composite fails)
//   - not:    the single check must FAIL (success = composite fails)
//
// Failures across multiple contexts are aggregated into ONE violation
// per rule, with the explanation listing each failing context + check.

// evalAllOf, evalAnyOf, evalNot are the per-operator dispatch entries.
// They share a common "evaluate every check in every context" workhorse
// and differ only in the fold over results.

func evalAllOf(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	contexts, checks, err := compositeSetup(ctx, rule, inputs)
	if err != nil || len(contexts) == 0 || len(checks) == 0 {
		return nil, err
	}
	failures := newViolationTextCollector(maxViolationAggregateBytes, "; ", "failures")
	memo := compositeCheckMemo{}
	missing := map[int]struct{}{}
	for _, mc := range contexts {
		for i, c := range checks {
			if ctx.preWrite && c.Kind != policy.KindDenyWrite {
				continue
			}
			ok, reason, err := memo.eval(ctx, i, c, mc, inputs)
			if err != nil {
				var evalErr *checkEvalError
				if !errors.As(err, &evalErr) {
					return nil, err
				}
				ctx.operationalFailure = true
				ok, reason = false, evalErr.reason
			}
			if !ok {
				failures.add(fmt.Sprintf("[%s][check #%d %s] %s", mc.path, i+1, c.Kind, reason))
				missing[i] = struct{}{}
			}
		}
	}
	if failures.count() == 0 {
		return nil, nil
	}
	violation := buildCompositeViolation(rule, defaultMode, contexts, "all_of", failures)
	for i, c := range checks {
		// The first missing command is a step the caller can run now.
		if _, failed := missing[i]; failed && c.Kind == policy.KindRequireCommandSuccess && len(c.Commands) > 0 {
			violation.RequiredCommands = c.Commands
			violation.RecommendedAction = missingCommandsAction(c.Commands, true)
			if len(missing) > 1 {
				// The command stands at the end, where it can be copied.
				violation.RecommendedAction = "Satisfy the listed sub-checks, first the command. " + violation.RecommendedAction
			}
			break
		}
	}
	return boundViolationText(violation), nil
}

func evalAnyOf(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	contexts, checks, err := compositeSetup(ctx, rule, inputs)
	if err != nil || len(contexts) == 0 || len(checks) == 0 {
		return nil, err
	}
	contextFailures := newViolationTextCollector(maxViolationAggregateBytes, "; ", "failures")
	memo := compositeCheckMemo{}
	for _, mc := range contexts {
		anyPassed := false
		perCheckReasons := newViolationTextCollector(maxViolationListBytes, "; ", "sub-checks")
		for i, c := range checks {
			ok, reason, err := memo.eval(ctx, i, c, mc, inputs)
			if err != nil {
				var evalErr *checkEvalError
				if !errors.As(err, &evalErr) {
					return nil, err
				}
				ctx.operationalFailure = true
				ok, reason = false, evalErr.reason
			}
			if ok {
				anyPassed = true
				break
			}
			perCheckReasons.add(fmt.Sprintf("check #%d %s: %s", i+1, c.Kind, reason))
		}
		if !anyPassed {
			contextFailures.add(fmt.Sprintf("[%s] %s", mc.path, perCheckReasons.text()))
		}
	}
	if contextFailures.count() == 0 {
		return nil, nil
	}
	// Each command of a failed check would satisfy the rule.
	var commands []string
	for _, check := range checks {
		if check.Kind == policy.KindRequireCommandSuccess {
			commands = append(commands, check.Commands...)
		}
	}
	violation := buildCompositeViolation(rule, defaultMode, contexts, "any_of", contextFailures)
	if len(commands) > 0 {
		violation.RequiredCommands = dedupePreservingOrder(commands)
	}
	return violation, nil
}

func evalNot(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	contexts, checks, err := compositeSetup(ctx, rule, inputs)
	if err != nil || len(contexts) == 0 {
		return nil, err
	}
	if len(checks) != 1 {
		return nil, &rerrors.LockfileError{
			Message: "compiled lockfile rule " + quote(ruleIDOf(rule)) + " (kind not) must have exactly one check",
		}
	}
	failures := newViolationTextCollector(maxViolationAggregateBytes, "; ", "failures")
	memo := compositeCheckMemo{}
	for _, mc := range contexts {
		ok, _, err := memo.eval(ctx, 0, checks[0], mc, inputs)
		if err != nil {
			var evalErr *checkEvalError
			if !errors.As(err, &evalErr) {
				return nil, err
			}
			ctx.operationalFailure = true
			// An inner check that could not be evaluated (missing or
			// crashing script) must fail closed: treating it as "did
			// not pass" would make `not` succeed on broken tooling.
			failures.add(fmt.Sprintf("[%s] inner check could not be evaluated (%s); not fails closed", mc.path, evalErr.reason))
			continue
		}
		if ok {
			// `not` fails when the inner check passes.
			failures.add(fmt.Sprintf("[%s] %s holds, which this rule forbids", mc.path, describeCheck(checks[0])))
		}
	}
	if failures.count() == 0 {
		return nil, nil
	}
	return buildCompositeViolation(rule, defaultMode, contexts, "not", failures), nil
}

// compositeSetup gathers the match contexts and the checks list from
// the typed rule. Returns empty slices when when_paths doesn't match,
// signalling "rule does not fire".
func compositeSetup(ctx *evalContext, rule *policy.Rule, inputs ExecutionInputs) ([]matchContext, []policy.Check, error) {
	patterns := stringListField(rule, "when_paths")
	contexts, err := ctx.collectMatchContexts(inputs.WritePaths, patterns)
	if err != nil {
		return nil, nil, err
	}
	if ctx.commandScope, err = ctx.contentScope(rule, inputs); err != nil {
		return nil, nil, err
	}
	checks := checksFromRule(rule)
	return contexts, checks, nil
}

// checksFromRule returns the typed Check list.
func checksFromRule(rule *policy.Rule) []policy.Check {
	if rule == nil || len(rule.Checks) == 0 {
		return nil
	}
	return rule.Checks
}

// checkEvalError marks a sub-check that could not be evaluated at all
// (missing or crashing script, timeout) as opposed to one that ran and
// failed. all_of/any_of fold it into a normal check failure; `not`
// fails closed on it instead of treating "could not evaluate" as "did
// not pass".
type checkEvalError struct {
	reason string
}

func (e *checkEvalError) Error() string { return e.reason }

// evalCheck evaluates one sub-check given parent template captures.
// minimumEpoch carries the triggering write path's evidence epoch so
// require_command_success sub-checks enforce the same anti-staleness
// ordering as the top-level rule kind.
// Returns (ok, reason, err):
//   - ok=true means the check passed
//   - ok=false + non-empty reason means the check failed, with detail
//   - non-nil err is a hard error (IO, malformed rule, etc.); a
//     *checkEvalError specifically means "could not be evaluated"
//
// Each check kind has its own evaluation path. Template substitution
// applies to path-shaped fields before any file IO.
func evalCheck(ctx *evalContext, c policy.Check, captures map[string]string, inputs ExecutionInputs, minimumEpoch uint64) (bool, string, error) {
	switch c.Kind {
	case policy.KindRequireFreshFile:
		return evalCheckRequireFreshFile(ctx, c, captures)
	case policy.KindRequireEvidence:
		return evalCheckRequireEvidence(ctx, c, captures)
	case policy.KindRequireClaim:
		return evalCheckRequireClaim(ctx, c, inputs)
	case policy.KindRequireCommand:
		return evalCheckRequireCommand(ctx, c, inputs, false, 0)
	case policy.KindRequireCommandSuccess:
		return evalCheckRequireCommand(ctx, c, inputs, true, minimumEpoch)
	case policy.KindForbidCommand:
		return evalCheckForbidCommand(ctx, c, inputs)
	case policy.KindDenyWrite:
		return evalCheckDenyWrite(ctx, c, captures, inputs)
	case policy.KindRequireScript:
		return evalCheckRequireScript(ctx, c, captures, inputs)
	}
	ctx.operationalFailure = true
	return false, "unsupported check kind: " + string(c.Kind), nil
}

// compositeCheckMemo shares one sub-check result between the contexts of a
// single composite rule whose inputs to that check are identical, so a rule
// over thousands of written paths does not re-run the same check per path:
// claim, command and forbid checks once per rule, command success once per
// write epoch, and path-bound checks once per capture set.
type compositeCheckMemo map[compositeCheckKey]compositeCheckOutcome

type compositeCheckKey struct {
	index         int
	discriminator string
}

type compositeCheckOutcome struct {
	ok     bool
	reason string
	err    error
}

// evalCompositeCheck is the memo's evaluator; tests count its calls.
var evalCompositeCheck = evalCheck

func (memo compositeCheckMemo) eval(ctx *evalContext, index int, c policy.Check, mc matchContext, inputs ExecutionInputs) (bool, string, error) {
	epoch := inputs.WriteEpochs[mc.path]
	key := compositeCheckKey{index: index, discriminator: compositeCheckDiscriminator(c.Kind, mc.captures, epoch)}
	if cached, ok := memo[key]; ok {
		return cached.ok, cached.reason, cached.err
	}
	ok, reason, err := evalCompositeCheck(ctx, c, mc.captures, inputs, epoch)
	var evalErr *checkEvalError
	if err == nil || errors.As(err, &evalErr) {
		memo[key] = compositeCheckOutcome{ok: ok, reason: reason, err: err}
	}
	return ok, reason, err
}

func compositeCheckDiscriminator(kind policy.Kind, captures map[string]string, epoch uint64) string {
	switch kind {
	case policy.KindRequireClaim, policy.KindRequireCommand, policy.KindForbidCommand:
		return ""
	case policy.KindRequireCommandSuccess:
		return "epoch:" + strconv.FormatUint(epoch, 10)
	default:
		digest := scriptInvocationKey(nil, captures)
		return "captures:" + string(digest[:])
	}
}

// scriptCheckResult is the classified outcome of one composite
// require_script sub-check run.
type scriptCheckResult struct {
	ok     bool
	reason string
	err    error
}

func evalCheckRequireScript(ctx *evalContext, c policy.Check, captures map[string]string, inputs ExecutionInputs) (bool, string, error) {
	if c.Script == "" {
		return false, "", &checkEvalError{reason: "missing script field in sub-check"}
	}
	args, err := SubstituteTemplateInList(c.Args, captures)
	if err != nil {
		return false, "", &rerrors.RuleValidationError{Message: "script args: " + err.Error()}
	}
	// compositeCheckMemo shares this run across contexts with the same
	// captures; a caller cancellation is a hard error it never caches.
	result, canceled := runCheckRequireScript(ctx, c, args, captures, inputs)
	if canceled {
		return false, "", result.err
	}
	return result.ok, result.reason, result.err
}

func runCheckRequireScript(ctx *evalContext, c policy.Check, args []string, captures map[string]string, inputs ExecutionInputs) (scriptCheckResult, bool) {
	input := ScriptInput{
		RuleID:         "<composite-subcheck>",
		RepoRoot:       ctx.repoRoot,
		Captures:       captures,
		WritePaths:     inputs.repositoryWrites(),
		ReadPaths:      inputs.ReadPaths,
		Commands:       inputs.Commands,
		Claims:         inputs.Claims,
		CommandResults: currentCommandResults(inputs.CommandResults),
	}
	outcome, err := RunScriptContext(ctx.lifecycleContext(), ctx.repoRoot, c.Script, args, input, c.TimeoutSec, 0)
	if outcome.Canceled {
		return scriptCheckResult{err: fmt.Errorf("script %s: %w", c.Script, err)}, true
	}
	evaluation := classifyScriptOutcome(outcome, err, c.TimeoutSec)
	switch evaluation.disposition {
	case scriptOutcomePass:
		return scriptCheckResult{ok: true}, false
	case scriptOutcomeBlock:
		return scriptCheckResult{reason: fmt.Sprintf("script %s blocked: %s", c.Script, evaluation.detail)}, false
	case scriptOutcomeError:
		ctx.operationalFailure = true
		return scriptCheckResult{err: &checkEvalError{reason: fmt.Sprintf("script %s error: %s", c.Script, evaluation.detail)}}, false
	}
	return scriptCheckResult{err: &checkEvalError{reason: fmt.Sprintf("script %s returned an unclassified outcome", c.Script)}}, false
}

func evalCheckRequireFreshFile(ctx *evalContext, c policy.Check, captures map[string]string) (bool, string, error) {
	pathSubst, err := SubstituteTemplate(c.Path, captures)
	if err != nil {
		return false, "", &rerrors.RuleValidationError{Message: "check path: " + err.Error()}
	}
	full, err := ctx.resolvePolicyFile(pathSubst)
	if err != nil {
		return false, "", err
	}
	snapshot, err := ctx.evidenceCache.snapshot(full, false)
	if err != nil {
		return false, "", &rerrors.LockfileError{Message: "stat " + pathSubst, Cause: err}
	}
	if !snapshot.exists {
		if c.Optional {
			return true, "", nil
		}
		return false, "missing file " + pathSubst, nil
	}
	info := snapshot.info
	if !info.Mode().IsRegular() {
		return false, "not a regular file: " + pathSubst, nil
	}
	if c.MaxAgeHours > 0 {
		age := time.Since(info.ModTime())
		if age > policy.AgeLimit(c.MaxAgeHours) {
			return false, fmt.Sprintf("stale: %s (age > %dh)", pathSubst, c.MaxAgeHours), nil
		}
	}
	return true, "", nil
}

func evalCheckRequireEvidence(ctx *evalContext, c policy.Check, captures map[string]string) (bool, string, error) {
	fileSubst, err := SubstituteTemplate(c.File, captures)
	if err != nil {
		return false, "", &rerrors.RuleValidationError{Message: "check file: " + err.Error()}
	}
	full, err := ctx.resolvePolicyFile(fileSubst)
	if err != nil {
		return false, "", err
	}
	needContent := len(c.MustContain) > 0 || c.MustNotContain != "" || c.MaxLineCount > 0
	snapshot, err := ctx.evidenceCache.snapshot(full, needContent)
	if err != nil {
		return false, "", &rerrors.LockfileError{Message: "read " + fileSubst, Cause: err}
	}
	match := ctx.evidenceMemo.match(full, snapshot, evidenceMatchOptions{
		file:           fileSubst,
		mustExist:      c.MustExist,
		mustContain:    c.MustContain,
		mustNotContain: c.MustNotContain,
		maxLineCount:   c.MaxLineCount,
		optional:       c.Optional,
	})
	if match.err != nil {
		return false, "", match.err
	}
	if len(match.reasons) > 0 {
		if !snapshot.exists {
			if c.MustExist {
				return false, "missing file " + fileSubst, nil
			}
			if needContent {
				return false, "missing file " + fileSubst + " (cannot check content)", nil
			}
		}
		if snapshot.info == nil || !snapshot.info.Mode().IsRegular() {
			return false, "not a regular file: " + fileSubst, nil
		}
		return false, match.reasons[0], nil
	}
	return true, "", nil
}

func evalCheckRequireClaim(ctx *evalContext, c policy.Check, inputs ExecutionInputs) (bool, string, error) {
	matched := matchingClaimsWithEvidence(ctx.commandEvidence, inputs.Claims, c.Claims)
	if len(matched) > 0 {
		return true, "", nil
	}
	return false, "no required claim asserted; expected one of: " + joinForHumans(c.Claims), nil
}

func evalCheckRequireCommand(ctx *evalContext, c policy.Check, inputs ExecutionInputs, requireSuccess bool, minimumEpoch uint64) (bool, string, error) {
	var matched []string
	repoRoot := ctxRepoRoot(ctx)
	if requireSuccess {
		scope := ctx.commandScope
		var err error
		matched, err = matchingCommandResultsSinceWithEvidence(ctx.commandEvidence, ctx.commandCache, inputs.CommandResults, c.Commands, CommandOutcomeSuccess, repoRoot, minimumEpoch, scope, c.CommandMatch)
		if err != nil {
			return false, "", err
		}
		if len(matched) == 0 {
			if stale, err := missingSuccessDetail(ctx, inputs, c.Commands, scope, minimumEpoch, c.CommandMatch, nil); err != nil {
				return false, "", err
			} else if stale != "" {
				return false, stale, nil
			}
		}
	} else {
		matched = ranCommands(ctx, inputs, c.Commands, c.CommandMatch)
	}
	if len(matched) > 0 {
		return true, "", nil
	}
	verb := "ran"
	if requireSuccess {
		verb = "completed successfully (after the triggering write)"
	}
	return false, fmt.Sprintf("no required command %s; expected one of: %s", verb, joinForHumans(c.Commands)), nil
}

func evalCheckForbidCommand(ctx *evalContext, c policy.Check, inputs ExecutionInputs) (bool, string, error) {
	observed := commandsForShellAnalysis(ctx, inputs.Commands)
	hits, complete := analyzeForbiddenCommands(ctx.commandCache, observed, c.Commands, ctxRepoRoot(ctx), c.CommandMatch)
	if !complete {
		return false, "", &checkEvalError{reason: "command analysis is incomplete"}
	}
	if len(hits) == 0 {
		return true, "", nil
	}
	return false, "forbidden command(s) ran: " + joinForHumans(hits), nil
}

func evalCheckDenyWrite(ctx *evalContext, c policy.Check, captures map[string]string, inputs ExecutionInputs) (bool, string, error) {
	patterns, substituted, err := substituteCheckPathCaptures(c.Paths, captures)
	if err != nil {
		return false, "", &checkEvalError{reason: "deny_write paths: " + err.Error()}
	}
	var matched []string
	if substituted {
		// Captured patterns are concrete per context and not part of the
		// compiled plan. There can be one for every write.
		matched, err = ctx.writeIndex(inputs.WritePaths).matching(patterns)
	} else {
		matched, err = matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, patterns)
	}
	if err != nil {
		return false, "", err
	}
	if len(matched) == 0 {
		return true, "", nil
	}
	return false, "writes to forbidden paths: " + joinForHumans(matched), nil
}

// substituteCheckPathCaptures binds the parent's captures into a sub-check's
// path globs as literal data. A variable the parent did not capture is an
// error, so the check fails closed instead of matching the literal brace text.
func substituteCheckPathCaptures(patterns []string, captures map[string]string) ([]string, bool, error) {
	out := patterns
	substituted := false
	for index, pattern := range patterns {
		variables, err := templates.Variables(pattern)
		if err != nil {
			return nil, false, err
		}
		if len(variables) == 0 {
			continue
		}
		concrete, err := substituteTemplateGlobLiteral(pattern, captures)
		if err != nil {
			return nil, false, err
		}
		if !substituted {
			out = append([]string(nil), patterns...)
			substituted = true
		}
		out[index] = concrete
	}
	return out, substituted, nil
}

// buildCompositeViolation is the violation builder for composite rules.
// Aggregates triggered paths and failure reasons across all contexts.
func buildCompositeViolation(rule *policy.Rule, defaultMode policy.Mode, contexts []matchContext, op string, failures *violationTextCollector) *Violation {
	triggered := newStableStringCollector([]string{})
	for _, mc := range contexts {
		triggered.add(mc.path)
	}
	v := buildViolation(rule, defaultMode, triggered.values(), nil, nil, nil, nil, nil)
	v.Explanation = fmt.Sprintf(
		"Composite rule %s (%s) failed on %d context(s): %s",
		quote(v.RuleID), op, len(contexts), failures.text(),
	)
	switch op {
	case "any_of":
		v.RecommendedAction = "Satisfy one of the listed sub-checks for each affected write path."
	case "not":
		v.RecommendedAction = "Take back what makes the listed check hold, or leave the affected paths alone."
	default:
		v.RecommendedAction = "Satisfy the listed sub-checks for each affected write path."
	}
	return boundViolationText(v)
}

// describeCheck names a sub-check by its kind and what it looks at.
func describeCheck(check policy.Check) string {
	subject := ""
	for _, value := range []string{check.Path, check.File, check.Script, joinedOrEmpty(check.Paths), joinedOrEmpty(check.Commands), joinedOrEmpty(check.Claims)} {
		if value != "" {
			subject = " " + value
			break
		}
	}
	return "check " + string(check.Kind) + subject
}

func joinedOrEmpty(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return joinForHumans(values)
}
