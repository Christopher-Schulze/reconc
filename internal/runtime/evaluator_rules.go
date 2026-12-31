package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"reconc.dev/reconc/internal/assurance"
	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/templates"
	"reconc.dev/reconc/internal/testresult"
)

func ruleScopeMatchesWithMatchers(matchers *runtimePathMatchers, rule *policy.Rule, inputs ExecutionInputs) (bool, error) {
	if len(rule.ScopePaths) == 0 {
		return true, nil // global rule
	}
	// Check writes + reads; any single match is enough to put the
	// evaluation "inside" the scope.  Pattern errors abort the scope
	// match and propagate up so the rule evaluator can convert them
	// into a block-severity synthetic violation.
	for _, p := range inputs.WritePaths {
		_, matched, err := matchAnyPaths(matchers, rule.ScopePaths, p)
		if err != nil {
			return false, fmt.Errorf("scope_paths pattern error on input %q: %w", p, err)
		}
		if matched {
			return true, nil
		}
	}
	for _, p := range inputs.ReadPaths {
		_, matched, err := matchAnyPaths(matchers, rule.ScopePaths, p)
		if err != nil {
			return false, fmt.Errorf("scope_paths pattern error on input %q: %w", p, err)
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

// inputsInRuleScope reports whether the scope of a rule is at work and narrows
// the writes that can trigger the rule to that scope, so a rule of one subtree
// never judges another. everyWrite keeps the complete set for companions,
// scripts and gates. A lockfile of an earlier version can hold a rule about
// files outside of its scope, which stays in force as it was.
func inputsInRuleScope(matchers *runtimePathMatchers, rule *policy.Rule, inputs ExecutionInputs) (ExecutionInputs, bool, error) {
	matched, err := ruleScopeMatchesWithMatchers(matchers, rule, inputs)
	if err != nil || !matched || len(rule.ScopePaths) == 0 || rule.OutsideItsScope() {
		return inputs, matched, err
	}
	inside, err := matchingPathsWithMatchers(matchers, inputs.WritePaths, rule.ScopePaths)
	if err != nil {
		return inputs, false, err
	}
	inputs.everyWrite, inputs.WritePaths = inputs.WritePaths, inside
	return inputs, true, nil
}

// repositoryWrites returns every write, also outside of the scope of the rule
// under evaluation.
func (inputs ExecutionInputs) repositoryWrites() []string {
	if inputs.everyWrite != nil {
		return inputs.everyWrite
	}
	return inputs.WritePaths
}

func evaluateRule(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	violation, err := evaluateRuleUnbounded(ctx, rule, defaultMode, inputs)
	return boundViolationText(violation), err
}

func evaluateRuleUnbounded(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	if !rule.Kind.Valid() {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile contains unsupported rule kind: " + string(rule.Kind)}
	}

	if rule.Kind == policy.KindRequireCommandSuccess {
		inputs = inputs.includingCommitted()
	}

	// W17 monorepo scope filter. If the rule was declared inside a
	// `scopes:` block, it carries the scope's path patterns. The rule
	// only fires when at least one input read or write path matches
	// one of those scope patterns. Global rules (no scope_paths) skip
	// this gate and apply to every input as before.
	//
	// Scope pattern errors surface as a synthetic blocking violation
	// ("scope-pattern-error") rather than silently skipping the rule.
	// A malformed scope_paths in the lockfile must NOT neutralise a rule.
	inputs, matched, err := inputsInRuleScope(ctx.matchers, rule, inputs)
	if err != nil {
		ctx.operationalFailure = true
		return &Violation{
			RuleID:            rule.ID,
			Kind:              rule.Kind,
			Mode:              policy.ModeBlock,
			Message:           "scope pattern failed to compile: " + err.Error(),
			Explanation:       "The rule's scope_paths contains a glob pattern that the matcher could not compile. reconc fails closed here to prevent a malformed scope from silently disabling a rule.",
			RecommendedAction: "Fix the scope_paths pattern in the rule source, then run `reconc refresh .`.",
		}, nil
	}
	if !matched {
		return nil, nil
	}

	switch rule.Kind {
	case policy.KindDenyWrite:
		return evalDenyWrite(ctx, rule, defaultMode, inputs)
	case policy.KindRequireRead:
		return evalRequireRead(ctx, rule, defaultMode, inputs)
	case policy.KindCoupleChange:
		return evalCoupleChange(ctx, rule, defaultMode, inputs)
	case policy.KindRequireClaim:
		return evalRequireClaim(ctx, rule, defaultMode, inputs)
	case policy.KindForbidCommand:
		return evalForbidCommand(ctx, rule, defaultMode, inputs)
	case policy.KindRequireCommand:
		return evalRequireCommand(ctx, rule, defaultMode, inputs, false)
	case policy.KindRequireCommandSuccess:
		return evalRequireCommand(ctx, rule, defaultMode, inputs, true)
	case policy.KindRequireFreshFile:
		return evalRequireFreshFile(ctx, rule, defaultMode, inputs)
	case policy.KindRequireEvidence:
		return evalRequireEvidence(ctx, rule, defaultMode, inputs)
	case policy.KindAllOf:
		return evalAllOf(ctx, rule, defaultMode, inputs)
	case policy.KindAnyOf:
		return evalAnyOf(ctx, rule, defaultMode, inputs)
	case policy.KindNot:
		return evalNot(ctx, rule, defaultMode, inputs)
	case policy.KindRequireScript:
		return evalRequireScript(ctx, rule, defaultMode, inputs)
	case policy.KindRequireAssurance:
		return evalRequireAssurance(ctx, rule, defaultMode, inputs)
	}
	return nil, nil
}

func evalRequireAssurance(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	triggered, err := matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, stringListField(rule, "when_paths"))
	if err != nil {
		return nil, err
	}
	if len(triggered) == 0 {
		return nil, nil
	}
	gates, err := ctx.commandCache.assuranceGatesFor(rule, ctx.repoRoot)
	if err != nil {
		return nil, err
	}
	reportedSuccessful := newStableStringCollector([]string{})
	evidenceIndex := ctx.commandEvidence
	if evidenceIndex == nil {
		evidenceIndex = newCommandEvidenceIndex(inputs, ctx.repoRoot)
	}
	for _, result := range evidenceIndex.results {
		if result.outcome == CommandOutcomeSuccess {
			reportedSuccessful.add(result.raw)
		}
	}
	if ctx.assuranceEvaluation == nil {
		ctx.assuranceEvaluation, err = assurance.NewEvaluation(ctx.repoRoot, assurance.Inputs{
			ChangedPaths: inputs.repositoryWrites(), WriteEpochs: inputs.WriteEpochs,
			SuccessfulCommandEvidence: successfulAssuranceEvidence(evidenceIndex),
			Now:                       time.Now().UTC(),
		})
		if err != nil {
			return nil, err
		}
	}
	findings, err := ctx.assuranceEvaluation.Evaluate(gates)
	if err != nil {
		return nil, err
	}
	if len(findings) == 0 {
		return nil, nil
	}
	requiredPaths := newStableStringCollector([]string{})
	details := newViolationTextCollector(maxViolationAggregateBytes, "; ", "failures")
	for _, finding := range findings {
		details.add(assuranceFindingDetail(finding))
		for _, path := range finding.Paths {
			requiredPaths.add(path)
		}
	}
	v := buildViolation(rule, defaultMode, triggered, reportedSuccessful.values(), nil, requiredPaths.values(), nil, nil)
	v.Explanation = "Native assurance failed: " + details.text()
	action := findings[0].Remediation
	if len(findings[0].Commands) > 0 {
		v.RequiredCommands = findings[0].Commands
		action = missingCommandsAction(findings[0].Commands, findings[0].AnyCommand)
	}
	v.RecommendedAction = truncateViolationText(action, MaxViolationTextBytes)
	if len(findings) > 1 {
		suffix := fmt.Sprintf(" Then resolve the remaining %d assurance finding(s).", len(findings)-1)
		v.RecommendedAction = truncateViolationText(action, MaxViolationTextBytes-len(suffix)) + suffix
	}
	return v, nil
}

func assuranceFindingDetail(finding assurance.Finding) string {
	prefix := "[" + finding.GateID + "]"
	if finding.ModuleRoot != "" {
		prefix += " module=" + finding.ModuleRoot
	}
	if finding.Manifest != "" {
		prefix += " manifest=" + finding.Manifest
	}
	if len(finding.EffectiveScope) > 0 {
		prefix += " scope=" + strings.Join(finding.EffectiveScope, ",")
	}
	return prefix + " " + finding.Message
}

// scriptInvocation is one distinct script execution of a require_script
// rule: the substituted arguments and captures are the only per-context
// script inputs, so every matched path that shares them is answered by the
// same process run.
type scriptInvocation struct {
	args       []string
	captures   map[string]string
	firstPath  string
	extraPaths int
}

func (invocation scriptInvocation) label() string {
	if invocation.extraPaths == 0 {
		return invocation.firstPath
	}
	return fmt.Sprintf("%s +%d more paths", invocation.firstPath, invocation.extraPaths)
}

func scriptInvocationKey(args []string, captures map[string]string) [32]byte {
	keys := make([]string, 0, len(captures))
	for key := range captures {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	// append sizes the slice; a computed capacity could overflow for
	// attacker-sized argument or capture lists.
	values := []string{strconv.Itoa(len(args))}
	values = append(values, args...)
	for _, key := range keys {
		values = append(values, key, captures[key])
	}
	return digestStrings(values)
}

// evalRequireScript runs an external script once for each distinct
// argument/capture context; matched paths that share one context reuse
// its run. Each run that produces a "block" or "error" outcome contributes
// to the violation. A "pass" exit (0) clears that context.
func evalRequireScript(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	whenPatterns := stringListField(rule, "when_paths")
	contexts, err := ctx.collectMatchContexts(inputs.WritePaths, whenPatterns)
	if err != nil {
		return nil, err
	}
	if len(contexts) == 0 {
		return nil, nil
	}

	scriptPath := rule.Script
	if scriptPath == "" {
		return nil, &rerrors.LockfileError{Message: "rule " + quote(ruleIDOf(rule)) + " missing script field in lockfile"}
	}
	args := rule.Args
	timeoutSec := rule.TimeoutSec
	killTimeoutSec := rule.KillTimeoutSec

	failures := newViolationTextCollector(maxViolationAggregateBytes, "; ", "failures")
	triggeredPaths := newStableStringCollector([]string{})
	invocations := make([]scriptInvocation, 0, 1)
	invocationIndex := make(map[[32]byte]int, 1)
	for _, mc := range contexts {
		triggeredPaths.add(mc.path)
		// Substitute captures into args.
		substArgs, err := SubstituteTemplateInList(args, mc.captures)
		if err != nil {
			return nil, &rerrors.RuleValidationError{Message: "script args: " + err.Error()}
		}
		captures := mc.captures
		if captures == nil {
			captures = map[string]string{}
		}
		key := scriptInvocationKey(substArgs, captures)
		if index, seen := invocationIndex[key]; seen {
			invocations[index].extraPaths++
			continue
		}
		invocationIndex[key] = len(invocations)
		invocations = append(invocations, scriptInvocation{args: substArgs, captures: captures, firstPath: mc.path})
	}
	for _, invocation := range invocations {
		substArgs := invocation.args
		input := ScriptInput{
			RuleID:         ruleIDOf(rule),
			RepoRoot:       ctx.repoRoot,
			Captures:       invocation.captures,
			WritePaths:     inputs.repositoryWrites(),
			ReadPaths:      inputs.ReadPaths,
			Commands:       inputs.Commands,
			Claims:         inputs.Claims,
			CommandResults: currentCommandResults(inputs.CommandResults),
		}
		outcome, err := RunScriptContext(ctx.lifecycleContext(), ctx.repoRoot, scriptPath, substArgs, input, timeoutSec, killTimeoutSec)
		if outcome.Canceled {
			return nil, fmt.Errorf("rule %s: script %s: %w", ruleIDOf(rule), scriptPath, err)
		}
		if err == nil && rule.RecipeContract != "" && !outcome.TimedOut {
			expected := "pass"
			if outcome.Status == "block" {
				expected = "block"
			}
			if evidenceErr := templates.ValidateRecipeEvidence(rule.RecipeContract, substArgs, outcome.Stdout, expected, "rule "+ruleIDOf(rule)); evidenceErr != nil {
				outcome.Status = "error"
				outcome.ExitCode = -1
				err = evidenceErr
			}
		}
		evaluation := classifyScriptOutcome(outcome, err, timeoutSec)
		switch evaluation.disposition {
		case scriptOutcomePass:
			continue
		case scriptOutcomeBlock:
			failures.add(fmt.Sprintf("[%s] script %s blocked: %s", invocation.label(), scriptPath, evaluation.detail))
		case scriptOutcomeError:
			ctx.operationalFailure = true
			failures.add(fmt.Sprintf("[%s] script %s error: %s", invocation.label(), scriptPath, evaluation.detail))
		}
	}
	if failures.count() == 0 {
		return nil, nil
	}
	v := buildViolation(rule, defaultMode, triggeredPaths.values(), nil, nil, []string{scriptPath}, nil, nil)
	v.Explanation = fmt.Sprintf(
		"Write activity %s triggered require_script rule %s. %s",
		joinForHumans(triggeredPaths.values()), quote(v.RuleID), failures.text(),
	)
	v.RecommendedAction = scriptRecommendedAction(failures.text())
	return v, nil
}

// evalRequireFreshFile fires when when_paths matches AND any required
// file is missing OR older than its max_age_hours.
//
// Template-aware: when when_paths contains {var} placeholders, each
// matched write path produces its own substitution context so a
// single rule can scale across many tasks/modules without enumerating
// every value.
func evalRequireFreshFile(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	whenPatterns := stringListField(rule, "when_paths")
	files := requiredFilesFromRule(rule)
	if len(files) == 0 {
		return nil, nil
	}

	// Collect all (write_path, captures) pairs that match the rule's
	// when_paths. For non-templated patterns captures is empty.
	contexts, err := ctx.collectMatchContexts(inputs.WritePaths, whenPatterns)
	if err != nil {
		return nil, err
	}
	if len(contexts) == 0 {
		return nil, nil
	}

	missing := newStableStringCollector([]string{})
	stale := newStableStringCollector([]string{})
	allRequired := map[string]struct{}{}
	triggeredPaths := newStableStringCollector([]string{})
	now := time.Now()
	// Required files depend only on the captures, so contexts that share a
	// capture set are checked once.
	checkedCaptures := map[[32]byte]struct{}{}

	for _, mc := range contexts {
		triggeredPaths.add(mc.path)
		capturesKey := scriptInvocationKey(nil, mc.captures)
		if _, checked := checkedCaptures[capturesKey]; checked {
			continue
		}
		checkedCaptures[capturesKey] = struct{}{}
		for _, rf := range files {
			path, err := SubstituteTemplate(rf.Path, mc.captures)
			if err != nil {
				return nil, &rerrors.RuleValidationError{
					Message: "rule " + quote(ruleIDOf(rule)) + " required_files path: " + err.Error(),
				}
			}
			fullPath, err := ctx.resolvePolicyFile(path)
			if err != nil {
				return nil, err
			}
			snapshot, err := ctx.evidenceCache.snapshot(fullPath, false)
			if err != nil {
				return nil, &rerrors.LockfileError{Message: "stat required file " + path, Cause: err}
			}
			if !snapshot.exists {
				if rf.Optional {
					continue
				}
				missing.add(path)
				allRequired[path] = struct{}{}
				continue
			}
			info := snapshot.info
			allRequired[path] = struct{}{}
			if !info.Mode().IsRegular() {
				missing.add(path)
				continue
			}
			if rf.MaxAgeHours > 0 {
				age := now.Sub(info.ModTime())
				if age > policy.AgeLimit(rf.MaxAgeHours) {
					stale.add(path)
				}
			}
		}
	}

	if len(missing.values()) == 0 && len(stale.values()) == 0 {
		return nil, nil
	}
	requiredPaths := sortedKeys(allRequired)
	v := buildViolation(rule, defaultMode, triggeredPaths.values(), nil, nil, requiredPaths, nil, nil)
	parts := []string{}
	if len(missing.values()) > 0 {
		parts = append(parts, "missing: "+joinForHumans(missing.values()))
	}
	if len(stale.values()) > 0 {
		parts = append(parts, "stale: "+joinForHumans(stale.values()))
	}
	v.Explanation = fmt.Sprintf(
		"Write activity %s triggered require_fresh_file rule %s (%s).",
		joinForHumans(triggeredPaths.values()), quote(v.RuleID), strings.Join(parts, "; "),
	)
	v.RecommendedAction = "Regenerate or refresh the listed files: " + joinForHumans(slices.Concat(missing.values(), stale.values())) + "."
	return v, nil
}

// evalRequireEvidence fires when when_paths matches AND any evidence
// check fails. Template-aware: each matched write path supplies its
// own captures for substitution into evidence file paths.
func evalRequireEvidence(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	whenPatterns := stringListField(rule, "when_paths")
	checks := evidenceChecksFromRule(rule)
	if len(checks) == 0 {
		return nil, nil
	}

	contexts, err := ctx.collectMatchContexts(inputs.WritePaths, whenPatterns)
	if err != nil {
		return nil, err
	}
	if len(contexts) == 0 {
		return nil, nil
	}

	failures := newViolationTextCollector(maxViolationAggregateBytes, "; ", "failures")
	requiredFiles := map[string]struct{}{}
	triggeredPaths := newStableStringCollector([]string{})
	// Evidence assertions depend only on the captures, so contexts that share
	// a capture set are checked once and report each failure once.
	checkedCaptures := map[[32]byte]struct{}{}

	for _, mc := range contexts {
		triggeredPaths.add(mc.path)
		capturesKey := scriptInvocationKey(nil, mc.captures)
		if _, checked := checkedCaptures[capturesKey]; checked {
			continue
		}
		checkedCaptures[capturesKey] = struct{}{}
		for _, c := range checks {
			file, err := SubstituteTemplate(c.File, mc.captures)
			if err != nil {
				return nil, &rerrors.RuleValidationError{
					Message: "rule " + quote(ruleIDOf(rule)) + " evidence file: " + err.Error(),
				}
			}
			requiredFiles[file] = struct{}{}
			fullPath, err := ctx.resolvePolicyFile(file)
			if err != nil {
				return nil, err
			}
			needContent := len(c.MustContain) > 0 || c.MustNotContain != "" || c.MaxLineCount > 0
			snapshot, err := ctx.evidenceCache.snapshot(fullPath, needContent)
			if err != nil {
				return nil, &rerrors.LockfileError{Message: "read evidence file " + file, Cause: err}
			}
			match := ctx.evidenceMemo.match(fullPath, snapshot, evidenceMatchOptions{
				file:           file,
				mustExist:      c.MustExist,
				mustContain:    c.MustContain,
				mustNotContain: c.MustNotContain,
				maxLineCount:   c.MaxLineCount,
				optional:       c.Optional,
			})
			if match.err != nil {
				return nil, match.err
			}
			for _, reason := range match.reasons {
				failures.add(reason)
			}
		}
	}

	if failures.count() == 0 {
		return nil, nil
	}
	required := sortedKeys(requiredFiles)
	v := buildViolation(rule, defaultMode, triggeredPaths.values(), nil, nil, required, nil, nil)
	v.Explanation = fmt.Sprintf(
		"Write activity %s triggered require_evidence rule %s. Failures: %s.",
		joinForHumans(triggeredPaths.values()), quote(v.RuleID), failures.text(),
	)
	v.RecommendedAction = "Update the evidence files to satisfy the listed assertions."
	return v, nil
}

// matchContext records one (write_path, captures) hit for a templated
// when_paths pattern. Used by template-aware rule evaluators to iterate
// over every substitution context produced by the evidence.
type matchContext struct {
	path     string
	pattern  string
	captures map[string]string
}

func collectMatchContextsWithMatchers(matchers *runtimeTemplateMatchers, writes, patterns []string) ([]matchContext, error) {
	out := []matchContext{}
	for _, w := range writes {
		for _, pat := range patterns {
			caps, ok, err := matchTemplateWithMatchers(matchers, pat, w)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			out = append(out, matchContext{path: w, pattern: pat, captures: caps})
			break // one match per write path is enough
		}
	}
	return out, nil
}

// stableStringCollector preserves first-seen order while keeping membership
// checks O(1). Its values are scoped to one collection build; callers retain
// their existing input/output cardinality bounds, so the index cannot outlive
// or exceed the collection it accelerates.
type stableStringCollector struct {
	items []string
	seen  map[string]struct{}
}

func newStableStringCollector(initial []string) stableStringCollector {
	items := initial
	if initial != nil {
		items = make([]string, len(initial))
		copy(items, initial)
	}
	if len(initial) == 0 {
		return stableStringCollector{items: items}
	}
	seen := make(map[string]struct{}, len(initial))
	for _, value := range initial {
		seen[value] = struct{}{}
	}
	return stableStringCollector{items: items, seen: seen}
}

func (c *stableStringCollector) add(value string) {
	if c.seen == nil {
		c.seen = make(map[string]struct{}, len(c.items))
		for _, existing := range c.items {
			c.seen[existing] = struct{}{}
		}
	}
	if _, exists := c.seen[value]; exists {
		return
	}
	c.seen[value] = struct{}{}
	c.items = append(c.items, value)
}

func (c *stableStringCollector) values() []string {
	return c.items
}

// ruleIDOf is a typed accessor for rule["id"] used in error messages.
func ruleIDOf(rule *policy.Rule) string {
	if rule == nil || rule.ID == "" {
		return "<unknown>"
	}
	return rule.ID
}

// requiredFilesFromRule returns the typed required_files list.
func requiredFilesFromRule(rule *policy.Rule) []policy.RequiredFile {
	if rule == nil || len(rule.RequiredFiles) == 0 {
		return nil
	}
	return rule.RequiredFiles
}

// evidenceChecksFromRule returns the typed evidence list.
func evidenceChecksFromRule(rule *policy.Rule) []policy.EvidenceCheck {
	if rule == nil || len(rule.Evidence) == 0 {
		return nil
	}
	return rule.Evidence
}

// quote returns one escaped diagnostic token without allowing untrusted values
// to break the surrounding delimiter or inject control characters.
func quote(s string) string {
	return strconv.Quote(s)
}

func evalDenyWrite(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	patterns := stringListField(rule, "paths")
	matched, err := matchingPathsWithExclusions(ctx.matchers, inputs.WritePaths, patterns, rule.ExcludePaths)
	if err != nil {
		return nil, err
	}
	if len(matched) == 0 {
		return nil, nil
	}
	return buildViolation(rule, defaultMode, matched, nil, nil, nil, nil, nil), nil
}

func evalRequireRead(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	triggered, err := matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, stringListField(rule, "paths"))
	if err != nil {
		return nil, err
	}
	if len(triggered) == 0 {
		return nil, nil
	}
	required := stringListField(rule, "before_paths")
	matchedReads, err := matchingPathsWithMatchers(ctx.matchers, inputs.ReadPaths, required)
	if err != nil {
		return nil, err
	}
	if len(matchedReads) > 0 {
		return nil, nil
	}
	if inputs.ReadsUnknown {
		ctx.unread = append(ctx.unread, rule.ID)
		return nil, nil
	}
	return buildViolation(rule, defaultMode, triggered, nil, nil, required, nil, nil), nil
}

func evalCoupleChange(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	if coupleChangeUsesTemplateOwners(rule) {
		return evalOwnerAwareCoupleChange(ctx, rule, defaultMode, inputs)
	}
	triggered, err := matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, stringListField(rule, "paths"))
	if err != nil {
		return nil, err
	}
	if len(triggered) == 0 {
		return nil, nil
	}
	required := stringListField(rule, "when_paths")
	coupled, err := matchingPathsWithMatchers(ctx.matchers, inputs.repositoryWrites(), required)
	if err != nil {
		return nil, err
	}
	deleted := func(path string) bool { return ctx.deleted(inputs, path) }
	if len(coupled) > 0 && (!allOf(coupled, deleted) || allOf(triggered, deleted)) {
		return nil, nil
	}
	violation := buildViolation(rule, defaultMode, triggered, nil, nil, required, nil, nil)
	if len(coupled) > 0 {
		violation.Explanation += " Deleting " + joinForHumans(coupled) + " is no update of it."
	}
	return violation, nil
}

// deleted reports a path that Git names and that is gone. A companion that the
// change deletes was not updated, unless what triggered the rule is gone as well.
func (ctx *evalContext) deleted(inputs ExecutionInputs, path string) bool {
	if _, named := inputs.GitPaths[path]; !named || inputs.OtherRevision {
		return false
	}
	_, err := os.Lstat(filepath.Join(ctx.repoRoot, filepath.FromSlash(path)))
	return os.IsNotExist(err)
}

func allOf(paths []string, holds func(string) bool) bool {
	return !slices.ContainsFunc(paths, func(path string) bool { return !holds(path) })
}

// coupleChangeUsesTemplateOwners is the opt-in owner-aware form of
// couple_change. Literal paths retain the historical any-companion semantics;
// a template variable binds each companion pattern to the source path that
// triggered it.
func coupleChangeUsesTemplateOwners(rule *policy.Rule) bool {
	if rule == nil {
		return false
	}
	patterns := append(append([]string{}, rule.Paths...), rule.WhenPaths...)
	return PatternHasAnyTemplateVar(patterns)
}

func evalOwnerAwareCoupleChange(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	contexts, err := collectCoupleSourceContexts(ctx, rule.Paths, rule.WhenPaths, inputs.WritePaths)
	if err != nil {
		return nil, err
	}
	if len(contexts) == 0 {
		return nil, nil
	}

	triggered := newStableStringCollector(nil)
	missingOwners := newStableStringCollector(nil)
	// Every source in one owner yields the same concrete companion pattern, so
	// its answer is computed once per rule instead of once per source path.
	companionPresent := map[string]bool{}
	writes := inputs.repositoryWrites()
	all := newPathIndex(writes)
	kept := newPathIndex(slices.DeleteFunc(slices.Clone(writes), func(path string) bool { return ctx.deleted(inputs, path) }))
	for _, context := range contexts {
		triggered.add(context.path)
		companions, state := kept, "kept "
		if ctx.deleted(inputs, context.path) {
			companions, state = all, "gone "
		}
		ownerMatched := false
		for _, requiredPattern := range rule.WhenPaths {
			concrete, substituteErr := substituteTemplateGlobLiteral(requiredPattern, context.captures)
			if substituteErr != nil {
				// A rule may list several source owners (for example {module}
				// and {crate}) with corresponding companion patterns. Patterns
				// that require a different capture set do not apply to this
				// source context; an owner with no applicable companion still
				// fails closed below.
				continue
			}
			present, known := companionPresent[state+concrete]
			if !known {
				var matchErr error
				present, matchErr = companions.any(concrete)
				if matchErr != nil {
					return nil, matchErr
				}
				companionPresent[state+concrete] = present
			}
			if !present {
				continue
			}
			ownerMatched = true
			break
		}
		if !ownerMatched {
			missingOwners.add(context.path)
		}
	}
	if len(missingOwners.items) == 0 {
		return nil, nil
	}
	violation := buildViolation(rule, defaultMode, triggered.items, nil, nil, rule.WhenPaths, nil, nil)
	violation.Explanation = fmt.Sprintf(
		"Write activity %s triggered owner-aware couple_change rule %s, but no companion matched the captured owner for %s.",
		joinForHumans(triggered.items), quote(ruleIDOf(rule)), joinForHumans(missingOwners.items),
	)
	violation.RecommendedAction = fmt.Sprintf(
		"Update a companion path matching %s for each changed owner.", joinForHumans(rule.WhenPaths),
	)
	return violation, nil
}

func collectCoupleSourceContexts(ctx *evalContext, patterns, companions, writes []string) ([]matchContext, error) {
	contexts := make([]matchContext, 0, len(writes))
	for _, write := range writes {
		companion, err := pathMatchesTemplateSet(ctx, companions, write)
		if err != nil {
			return nil, err
		}
		if companion {
			continue
		}
		for _, pattern := range patterns {
			captures, matched, err := matchTemplateWithMatchers(ctx.templateMatchers, pattern, write)
			if err != nil {
				return nil, err
			}
			if !matched {
				continue
			}
			contexts = append(contexts, matchContext{path: write, pattern: pattern, captures: captures})
			break
		}
	}
	return contexts, nil
}

func pathMatchesTemplateSet(ctx *evalContext, patterns []string, path string) (bool, error) {
	for _, pattern := range patterns {
		_, matched, err := matchTemplateWithMatchers(ctx.templateMatchers, pattern, path)
		if err != nil {
			return false, err
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

func evalRequireClaim(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	triggered, err := matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, stringListField(rule, "when_paths"))
	if err != nil {
		return nil, err
	}
	if len(triggered) == 0 {
		return nil, nil
	}
	required := stringListField(rule, "claims")
	matchedClaims := matchingClaimsWithEvidence(ctx.commandEvidence, inputs.Claims, required)
	if len(matchedClaims) > 0 {
		return nil, nil
	}
	return buildViolation(rule, defaultMode, triggered, nil, nil, nil, nil, required), nil
}

func evalForbidCommand(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs) (*Violation, error) {
	whenPatterns := stringListField(rule, "when_paths")
	triggered := []string{}
	if len(whenPatterns) > 0 {
		var err error
		triggered, err = matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, whenPatterns)
		if err != nil {
			return nil, err
		}
		if len(triggered) == 0 {
			return nil, nil
		}
	}
	hits, _ := findForbiddenCommands(ctx.commandCache, commandsForShellAnalysis(ctx, inputs.Commands), rule.Commands, ctxRepoRoot(ctx), ruleCommandMatchMode(rule))
	if len(hits) == 0 {
		return nil, nil
	}
	forbidden := make([]string, len(hits))
	for index, hit := range hits {
		forbidden[index] = hit.command
	}
	violation := buildViolation(rule, defaultMode, triggered, forbidden, nil, nil, nil, nil)
	where := " in this repository"
	if len(triggered) > 0 {
		where = " when touching paths matching " + joinForHumans(whenPatterns)
	}
	if advice := hits[0].advice(where); advice != "" {
		violation.RecommendedAction = advice
	}
	return boundViolationText(violation), nil
}

func commandsForShellAnalysis(ctx *evalContext, fallback []string) []string {
	if ctx != nil && ctx.preCommand {
		return ctx.currentCommands
	}
	if ctx != nil && ctx.rawCommands != nil {
		return ctx.rawCommands
	}
	return fallback
}

// compositeRuleTriggerMatches evaluates only the parent path trigger and the
// current-command prevention trigger. It deliberately does not execute or
// otherwise evaluate any composite sub-check.
//
// Positive forbid_command, all_of, and any_of keep the documented pre-command
// relation: evaluate only when a direct forbid matcher hits, so historical
// results and unrelated subchecks cannot poison a later safe command.
// `not { forbid_command }` inverts that relation: the inner check passes on the
// commands that are not forbidden, so the composite must still be reached.
func compositeRuleTriggerMatches(ctx *evalContext, rule *policy.Rule, inputs ExecutionInputs) (bool, error) {
	if runtimeRuleContainsForbidCommand(rule) && !compositeNegatesForbidCommand(rule) && !compositeForbiddenCommandMatches(ctx, rule) {
		return false, nil
	}
	contexts, err := ctx.collectMatchContexts(inputs.WritePaths, rule.WhenPaths)
	if err != nil {
		return false, err
	}
	return len(contexts) > 0, nil
}

func compositeNegatesForbidCommand(rule *policy.Rule) bool {
	return rule != nil && rule.Kind == policy.KindNot && len(rule.Checks) == 1 && rule.Checks[0].Kind == policy.KindForbidCommand
}

func compositeForbiddenCommandMatches(ctx *evalContext, rule *policy.Rule) bool {
	for _, check := range checksFromRule(rule) {
		if check.Kind != policy.KindForbidCommand {
			continue
		}
		if len(matchingForbiddenCommandsWithCache(ctx.commandCache, ctx.currentCommands, check.Commands, ctx.repoRoot, check.CommandMatch)) > 0 {
			return true
		}
	}
	return false
}

func rawCommandsPreservingSyntax(commands []string, results []CommandResult) []string {
	all := make([]string, 0, len(commands)+len(results))
	all = append(all, commands...)
	for _, result := range results {
		if result.ranInSession() {
			all = append(all, result.Command)
		}
	}
	seen := make(map[string]struct{}, len(all))
	kept := make([]string, 0, len(all))
	for _, command := range all {
		if strings.TrimSpace(command) == "" {
			continue
		}
		if _, ok := seen[command]; ok {
			continue
		}
		seen[command] = struct{}{}
		kept = append(kept, command)
	}
	return kept
}

// GeneratedAdapters are the hook adapters that Reconc writes in a language a
// test rule may cover. No test of the repository can notice them, so they ask
// for none; every other rule still judges them.
var GeneratedAdapters = []string{".kilo/plugin/reconc.js", ".omp/extensions/reconc.ts", ".opencode/plugins/reconc.js", ".pi/extensions/reconc.ts"}

// gitOnly returns the write paths that Git named.
func gitOnly(inputs ExecutionInputs) []string {
	return slices.DeleteFunc(slices.Clone(inputs.WritePaths), func(path string) bool {
		_, named := inputs.GitPaths[path]
		return !named
	})
}

func withoutGeneratedAdapters(paths []string) []string {
	if !slices.ContainsFunc(paths, func(path string) bool { return slices.Contains(GeneratedAdapters, path) }) {
		return paths
	}
	return slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return slices.Contains(GeneratedAdapters, path) })
}

func evalRequireCommand(ctx *evalContext, rule *policy.Rule, defaultMode policy.Mode, inputs ExecutionInputs, requireSuccess bool) (*Violation, error) {
	triggered, err := matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, stringListField(rule, "when_paths"))
	if err != nil {
		return nil, err
	}
	files := triggered
	if requireSuccess {
		files = withoutGeneratedAdapters(triggered)
		triggered = append(slices.Clip(files), ctx.submoduleFinder().covered(gitOnly(inputs), files, stringListField(rule, "when_paths"))...)
	}
	if len(triggered) == 0 {
		return nil, nil
	}
	required := stringListField(rule, "commands")
	var matched []string
	var scope contentScope
	repoRoot := ctxRepoRoot(ctx)
	if requireSuccess {
		minimumEpoch := latestWriteEpoch(triggered, inputs.WriteEpochs)
		if scope, err = ctx.contentScope(rule, inputs); err != nil {
			return nil, err
		}
		matched, err = matchingCommandResultsSinceWithEvidence(ctx.commandEvidence, ctx.commandCache, inputs.CommandResults, required, CommandOutcomeSuccess, repoRoot, minimumEpoch, scope, ruleCommandMatchMode(rule))
		if err != nil {
			return nil, err
		}
	} else {
		matched = ranCommands(ctx, inputs, required, ruleCommandMatchMode(rule))
	}
	var cover workspaceCover
	if requireSuccess && rule.Cover != "" {
		applies := false
		if cover, applies, err = coverDependents(ctx, rule, inputs, triggered, scope); err != nil {
			return nil, err
		}
		switch {
		case !applies || cover.note != "":
			// The rule's own command decides.
		case cover.proven:
			violation, err := evalChallenge(ctx, rule, inputs, files)
			if violation != nil || err != nil {
				return violation, err
			}
			return untestedWarning(rule, triggered, cover.untested), nil
		default:
			violation := coverViolation(rule, defaultMode, triggered, cover)
			if detail := scope.unstagedDetail(); detail != "" {
				violation.leavesChanges = scope.advice
				violation.Explanation += " " + detail
				boundViolationText(violation)
			}
			return violation, nil
		}
	}
	if len(matched) > 0 {
		if requireSuccess {
			return evalChallenge(ctx, rule, inputs, files)
		}
		return nil, nil
	}
	violation := buildViolation(rule, defaultMode, triggered, nil, nil, nil, required, nil)
	if requireSuccess {
		detail, err := missingSuccessDetail(ctx, inputs, required, scope, latestWriteEpoch(triggered, inputs.WriteEpochs), ruleCommandMatchMode(rule), violation)
		if err != nil {
			return nil, err
		}
		detail = strings.TrimSpace(cover.note + " " + detail)
		if rule.Handoff {
			if violation.HandoffDigest, err = handoffDigest(*rule); err != nil {
				return nil, err
			}
		}
		if rule.Handoff && violation.FailedCommand != "" {
			// reconc exec leaves the output to the terminal and knows no names.
			if violation.FailingTests != "" || testresult.NamesFailures(violation.FailedCommand) {
				detail += HandoffOffer
			}
		}
		if detail != "" {
			violation.Explanation += " " + detail
			violation.RecommendedAction = detail + " " + violation.RecommendedAction
			if violation.FailingTests != "" {
				violation.RecommendedAction = detail
			}
			boundViolationText(violation)
		}
	}
	return violation, nil
}

// ctxRepoRoot returns ctx.repoRoot if ctx is non-nil; otherwise the
// empty string. Lets matchers and evaluators safely access the root
// without nil-checking at every call site.
func ctxRepoRoot(ctx *evalContext) string {
	if ctx == nil {
		return ""
	}
	return ctx.repoRoot
}

// --- Match helpers (operate on already-normalized inputs) ---
