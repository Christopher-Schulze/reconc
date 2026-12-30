package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"

	"reconc.dev/reconc/internal/assurance"
	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/shellcommand"
	"reconc.dev/reconc/internal/templates"
)

// evalContext owns the root-bound path state and evaluation-local matcher,
// command, and evidence caches shared across one policy evaluation.
type evalContext struct {
	lifecycle           context.Context
	repoRoot            string
	paths               *evaluationPathState
	rawCommands         []string
	currentCommands     []string
	preCommand          bool
	preWrite            bool
	matchers            *runtimePathMatchers
	templateMatchers    *runtimeTemplateMatchers
	commandCache        *commandInvocationCache
	commandEvidence     *commandEvidenceIndex
	evidenceCache       *evidenceSnapshotCache
	evidenceMemo        *evidenceMatchMemo
	contextMemo         *matchContextMemo
	writePaths          *pathIndex
	assuranceEvaluation *assurance.Evaluation
	operationalFailure  bool
	challenges          []ChallengeOutcome
	// unread names the rules about reading that nobody can judge.
	unread     []string
	workspaces map[workspaceKey]loadedWorkspace
	submodules *submoduleFinder
	// commandScope is the content scope of the composite rule being evaluated.
	commandScope contentScope
}

func (ctx *evalContext) lifecycleContext() context.Context {
	if ctx != nil && ctx.lifecycle != nil {
		return ctx.lifecycle
	}
	return context.Background()
}

func (ctx *evalContext) resolvePolicyFile(relative string) (string, error) {
	if ctx != nil && ctx.paths != nil {
		return ctx.paths.resolvePolicyFile(relative)
	}
	return resolvePolicyFile(ctxRepoRoot(ctx), relative)
}

func (ctx *evalContext) collectMatchContexts(writes, patterns []string) ([]matchContext, error) {
	if ctx.contextMemo == nil || !ctx.contextMemo.ownsWrites(writes) {
		ctx.contextMemo = newMatchContextMemo(writes)
	}
	return ctx.contextMemo.collect(ctx.templateMatchers, patterns)
}

func (ctx *evalContext) writeIndex(writes []string) *pathIndex {
	if ctx.writePaths == nil || !slices.Equal(ctx.writePaths.paths, writes) {
		ctx.writePaths = newPathIndex(writes)
	}
	return ctx.writePaths
}

type observedCommandInvocations struct {
	segments []shellcommand.Invocation
	complete bool
}

type commandExpectationPlan struct {
	expected           map[string]shellcommand.CompiledExpectation
	normalizedExpected map[string]string
	// assuranceGates owns immutable, root-normalized gate copies keyed by
	// the corresponding immutable runtime-plan rule.
	assuranceGates map[*policy.Rule][]policy.AssuranceGate
	repoRoot       string
}

type commandInvocationCache struct {
	*commandExpectationPlan
	observed map[string]observedCommandInvocations
}

type normalizedCommandEvidence struct {
	raw           string
	normalized    string
	stripped      string
	strippedReady bool
	outcome       string
	epoch         uint64
	content       *ContentBinding
}

type commandEvidenceIndex struct {
	commands []normalizedCommandEvidence
	results  []normalizedCommandEvidence
	claims   []normalizedCommandEvidence
}

func newCommandEvidenceIndex(inputs ExecutionInputs, repoRoot string) *commandEvidenceIndex {
	index := &commandEvidenceIndex{
		commands: make([]normalizedCommandEvidence, 0, len(inputs.Commands)),
		results:  make([]normalizedCommandEvidence, 0, len(inputs.CommandResults)),
		claims:   make([]normalizedCommandEvidence, 0, len(inputs.Claims)),
	}
	for _, command := range inputs.Commands {
		index.commands = append(index.commands, normalizedCommandEvidence{
			raw: command, normalized: normalizeCommandSemantics(command, repoRoot),
		})
	}
	for _, result := range inputs.CommandResults {
		normalized := normalizeCommandSemantics(result.Command, repoRoot)
		index.results = append(index.results, normalizedCommandEvidence{
			raw: result.Command, normalized: normalized,
			outcome: result.Outcome, epoch: result.EvidenceEpoch, content: result.Content,
		})
	}
	for _, claim := range inputs.Claims {
		index.claims = append(index.claims, normalizedCommandEvidence{raw: claim, normalized: normalizeWhitespace(claim)})
	}
	return index
}

func compileCommandExpectationPlan(rules []policy.Rule, repoRoot string) *commandExpectationPlan {
	commands := map[string]struct{}{}
	normalizedExpected := map[string]string{}
	add := func(values []string) {
		for _, value := range values {
			if normalized := normalizeCommandSemantics(value, repoRoot); normalized != "" {
				commands[normalized] = struct{}{}
				normalizedExpected[value] = normalized
			}
		}
	}
	for index := range rules {
		add(rules[index].Commands)
		for assuranceIndex := range rules[index].Assurance {
			add(rules[index].Assurance[assuranceIndex].Commands)
		}
		for checkIndex := range rules[index].Checks {
			add(rules[index].Checks[checkIndex].Commands)
		}
	}
	ordered := make([]string, 0, len(commands))
	for command := range commands {
		ordered = append(ordered, command)
	}
	sort.Strings(ordered)
	expected := make(map[string]shellcommand.CompiledExpectation, len(ordered))
	for _, command := range ordered {
		expected[command] = shellcommand.CompileExpectation(command, 8)
	}
	plan := &commandExpectationPlan{
		expected:           expected,
		normalizedExpected: normalizedExpected,
		repoRoot:           repoRoot,
	}
	for index := range rules {
		rule := &rules[index]
		if len(rule.Assurance) == 0 {
			continue
		}
		gates := append([]policy.AssuranceGate(nil), rule.Assurance...)
		for gateIndex := range gates {
			gates[gateIndex].Commands = normalizedExpectedCommandsFromPlan(plan, gates[gateIndex].Commands, repoRoot)
		}
		if plan.assuranceGates == nil {
			plan.assuranceGates = make(map[*policy.Rule][]policy.AssuranceGate)
		}
		plan.assuranceGates[rule] = gates
	}
	return plan
}

func newCommandInvocationCache(expectations *commandExpectationPlan) *commandInvocationCache {
	return &commandInvocationCache{
		commandExpectationPlan: expectations,
		observed:               make(map[string]observedCommandInvocations),
	}
}

func (c *commandInvocationCache) normalizedExpectedCommands(expected []string, repoRoot string) []string {
	if c == nil || c.commandExpectationPlan == nil {
		return normalizeExpectedCommands(expected, repoRoot)
	}
	return normalizedExpectedCommandsFromPlan(c.commandExpectationPlan, expected, repoRoot)
}

func normalizedExpectedCommandsFromPlan(plan *commandExpectationPlan, expected []string, repoRoot string) []string {
	out := make([]string, 0, len(expected))
	for _, value := range expected {
		normalized, ok := plan.normalizedExpected[value]
		if !ok {
			normalized = normalizeCommandSemantics(value, repoRoot)
		}
		if normalized != "" {
			out = append(out, normalized)
		}
	}
	return out
}

func (c *commandInvocationCache) assuranceGatesFor(rule *policy.Rule, repoRoot string) ([]policy.AssuranceGate, error) {
	if rule == nil || len(rule.Assurance) == 0 {
		return nil, &rerrors.LockfileError{Message: "rule " + quote(ruleIDOf(rule)) + " missing assurance field in lockfile"}
	}
	if c != nil && c.commandExpectationPlan != nil {
		if gates, ok := c.assuranceGates[rule]; ok {
			return gates, nil
		}
	}
	gates := append([]policy.AssuranceGate(nil), rule.Assurance...)
	for index := range gates {
		gates[index].Commands = c.normalizedExpectedCommands(gates[index].Commands, repoRoot)
	}
	return gates, nil
}

func (c *commandInvocationCache) expectedMatcher(command string) shellcommand.CompiledExpectation {
	if c == nil || c.commandExpectationPlan == nil {
		return shellcommand.CompileExpectation(command, 8)
	}
	if matcher, ok := c.expected[command]; ok {
		return matcher
	}
	// This path is only for a caller that supplies a command outside the
	// immutable plan. It still validates once before use and never calls an
	// unchecked matcher with unparsed policy text.
	return shellcommand.CompileExpectation(command, 8)
}

func (c *commandInvocationCache) observedInvocations(command string) observedCommandInvocations {
	if c == nil {
		segments, complete := executableCommandSegments(command, 0)
		return observedCommandInvocations{segments: segments, complete: complete}
	}
	if cached, ok := c.observed[command]; ok {
		return cached
	}
	segments, complete := executableCommandSegments(command, 0)
	cached := observedCommandInvocations{segments: segments, complete: complete}
	c.observed[command] = cached
	return cached
}

// AssertRuleByID evaluates a SINGLE rule (selected by id) against the
// provided inputs, augmented by template-variable bindings from `vars`.
//
// Behavior:
//   - Loads the lockfile and validates freshness as usual
//   - Finds the rule with the given id (else *LockfileError "rule not found")
//   - Synthesizes write_paths from rule.when_paths with `vars` substituted,
//     so a rule whose when_paths is `docs/todo/{task_id}.md` and vars
//     contains task_id=TODO-001 will trigger as if that exact write
//     happened
//   - Merges synthesized writes with any explicit inputs.WritePaths
//   - Evaluates ONLY that rule (other rules in the lockfile are skipped)
//   - Returns a CheckReport whose decision is solely based on this one rule
//
// This is the primitive behind `reconc assert` (W27), replacing
// repo-specific assertion subcommands with one generic path.
func AssertRuleByID(startPath, ruleID string, vars map[string]string, inputs ExecutionInputs) (*CheckReport, error) {
	return AssertRuleByIDContext(context.Background(), startPath, ruleID, vars, inputs)
}

// AssertRuleByIDContext evaluates one rule under the caller lifecycle.
func AssertRuleByIDContext(ctx context.Context, startPath, ruleID string, vars map[string]string, inputs ExecutionInputs) (*CheckReport, error) {
	return NewEvaluator().AssertRuleByIDContext(ctx, startPath, ruleID, vars, inputs)
}

// AssertRuleByID evaluates one indexed rule through this evaluator's plan.
func (e *Evaluator) AssertRuleByID(startPath, ruleID string, vars map[string]string, inputs ExecutionInputs) (*CheckReport, error) {
	return e.AssertRuleByIDContext(context.Background(), startPath, ruleID, vars, inputs)
}

// AssertRuleByIDContext evaluates one indexed rule under the caller lifecycle.
func (e *Evaluator) AssertRuleByIDContext(lifecycle context.Context, startPath, ruleID string, vars map[string]string, inputs ExecutionInputs) (*CheckReport, error) {
	if lifecycle == nil {
		return nil, errors.New("runtime evaluation context is required")
	}
	if err := lifecycle.Err(); err != nil {
		return nil, err
	}
	discovery, err := ingest.DiscoverPolicyRepoWithContext(lifecycle, startPath)
	if err != nil {
		return nil, err
	}
	if !discovery.Discovered {
		warning := "no policy markers discovered"
		if len(discovery.Warnings) > 0 {
			warning = discovery.Warnings[0]
		}
		return nil, fmt.Errorf("%s", warning)
	}
	root := discovery.RepoRoot

	plan, err := e.loadFreshRuntimePlanWithDiscovery(lifecycle, root, &discovery)
	if err != nil {
		return nil, err
	}
	targetIndex, ok := plan.ruleByID[ruleID]
	if !ok {
		return nil, &rerrors.LockfileError{Message: "rule '" + ruleID + "' not found in compiled lockfile"}
	}
	target := &plan.rules[targetIndex]

	// Synthesize writes that trigger the rule, with vars substituted.
	synthesized := []string{}
	for _, pat := range triggerPatterns(target) {
		if HasTemplateVars(pat) {
			concrete, err := templates.Substitute(pat, vars)
			if err != nil {
				return nil, &rerrors.RuleValidationError{
					Message: "rule '" + ruleID + "' path substitution: " + err.Error() + " (provide via --var)",
				}
			}
			pat = concrete
		}
		if sample := samplePath(pat); sample != "" {
			synthesized = append(synthesized, sample)
		}
	}

	// Merge: explicit inputs first, then synthesized (preserves
	// caller-provided evidence and adds our trigger paths).
	mergedWrites := newStableStringCollector(inputs.WritePaths)
	for _, p := range synthesized {
		mergedWrites.add(p)
	}
	merged := inputs
	merged.WritePaths = mergedWrites.values()

	normalized, err := normalizeEvaluationInput(root, merged)
	if err != nil {
		return nil, err
	}

	report := NewEmptyReport(root, ingest.LockfilePath, plan.defaultMode, normalized.inputs)
	ctx := &evalContext{
		lifecycle:        lifecycle,
		repoRoot:         root,
		paths:            normalized.paths,
		rawCommands:      normalized.rawCommands,
		currentCommands:  normalized.currentCommands,
		matchers:         plan.pathMatchers,
		templateMatchers: plan.templateMatchers,
		commandCache:     newCommandInvocationCache(plan.commandExpectations),
		commandEvidence:  newCommandEvidenceIndex(normalized.inputs, root),
		evidenceCache:    newEvidenceSnapshotCache(),
		evidenceMemo:     newEvidenceMatchMemo(),
		contextMemo:      newMatchContextMemo(normalized.inputs.WritePaths),
	}

	v, err := evaluateRule(ctx, target, plan.defaultMode, normalized.inputs)
	if err != nil {
		return nil, err
	}
	if err := normalized.paths.revalidateRoot(); err != nil {
		return nil, err
	}
	if v != nil {
		report.Violations = append(report.Violations, *v)
	} else if len(triggerPatterns(target)) > 0 {
		// A rule that nothing triggered has not passed.
		triggered, err := ruleTriggerMatches(ctx, target, normalized.inputs)
		if err != nil {
			return nil, err
		}
		if !triggered && !forbidsAlone(target) {
			return nil, fmt.Errorf("rule '%s' was not triggered, so it has no answer; name a path that it concerns with --write", ruleID)
		}
	}
	report.Finalize()
	report.NextAction = nextActionForViolations(report.Violations)
	report.cacheableDecision = !ctx.operationalFailure
	report.challenges = ctx.challenges
	report.noteUnread(ctx.unread)
	return &report, nil
}

// forbidsAlone reports a rule that passes as long as nobody does what it forbids.
func forbidsAlone(rule *policy.Rule) bool {
	return rule.Kind == policy.KindDenyWrite || rule.Kind == policy.KindForbidCommand || runtimeRuleContainsForbidCommand(rule)
}

// CheckRepoPolicy is the pure-function judge.
//
// It loads the compiled lockfile, validates its freshness against the
// live policy sources, normalizes evidence to repo-relative POSIX
// paths, and evaluates each rule. The result is a CheckReport carrying
// a structured decision (pass/warn/block), a list of Violations with
// prescriptive next-step text, and metadata about the inputs.
//
// Deliberately offline, deterministic, side-effect-free: no network
// calls, no model inference, no implicit fallbacks. A malformed
// lockfile or unsupported rule kind raises *LockfileError instead of
// degrading to a silent pass; an evidence path that escapes the
// discovered repo root raises *RepoBoundaryError.
//
// startPath is any path inside the repo (or the repo root itself).
// inputs carry the runtime evidence (typically merged from CLI flags
// + events file + stdin payload before this call).
func CheckRepoPolicy(startPath string, inputs ExecutionInputs) (*CheckReport, error) {
	return CheckRepoPolicyContext(context.Background(), startPath, inputs)
}

// CheckRepoPolicyContext evaluates policy under the caller lifecycle.
func CheckRepoPolicyContext(ctx context.Context, startPath string, inputs ExecutionInputs) (*CheckReport, error) {
	return NewEvaluator().CheckRepoPolicyContext(ctx, startPath, inputs)
}

// CheckRepoPolicy evaluates every rule through this evaluator's plan.
func (e *Evaluator) CheckRepoPolicy(startPath string, inputs ExecutionInputs) (*CheckReport, error) {
	return e.CheckRepoPolicyContext(context.Background(), startPath, inputs)
}

// CheckRepoPolicyContext evaluates every rule under the caller lifecycle.
func (e *Evaluator) CheckRepoPolicyContext(ctx context.Context, startPath string, inputs ExecutionInputs) (*CheckReport, error) {
	return e.checkRepoPolicy(ctx, startPath, inputs, nil, evaluationComplete)
}

// CheckRepoPolicyForKinds evaluates an indexed subset of top-level kinds.
func (e *Evaluator) CheckRepoPolicyForKinds(startPath string, inputs ExecutionInputs, allowedKinds map[policy.Kind]struct{}) (*CheckReport, error) {
	return e.CheckRepoPolicyForKindsContext(context.Background(), startPath, inputs, allowedKinds)
}

// CheckRepoPolicyForKindsContext evaluates indexed kinds under the caller lifecycle.
func (e *Evaluator) CheckRepoPolicyForKindsContext(ctx context.Context, startPath string, inputs ExecutionInputs, allowedKinds map[policy.Kind]struct{}) (*CheckReport, error) {
	return e.checkRepoPolicy(ctx, startPath, inputs, allowedKinds, evaluationComplete)
}

// CheckRepoPolicyForPreCommand evaluates the precomputed prevention subset.
func (e *Evaluator) CheckRepoPolicyForPreCommand(startPath string, inputs ExecutionInputs) (*CheckReport, error) {
	return e.CheckRepoPolicyForPreCommandContext(context.Background(), startPath, inputs)
}

// CheckRepoPolicyForPreCommandContext evaluates the prevention subset under the caller lifecycle.
func (e *Evaluator) CheckRepoPolicyForPreCommandContext(ctx context.Context, startPath string, inputs ExecutionInputs) (*CheckReport, error) {
	return e.checkRepoPolicy(ctx, startPath, inputs, nil, evaluationPreCommand)
}

func (e *Evaluator) checkRepoPolicy(ctx context.Context, startPath string, inputs ExecutionInputs, allowedKinds map[policy.Kind]struct{}, phase evaluationPhase) (*CheckReport, error) {
	if ctx == nil {
		return nil, errors.New("runtime evaluation context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	discovery, err := ingest.DiscoverPolicyRepoWithContext(ctx, startPath)
	if err != nil {
		return nil, err
	}
	if !discovery.Discovered {
		warning := "no policy markers discovered"
		if len(discovery.Warnings) > 0 {
			warning = discovery.Warnings[0]
		}
		return nil, fmt.Errorf("%s", warning)
	}
	root := discovery.RepoRoot

	plan, err := e.loadFreshRuntimePlanWithDiscovery(ctx, root, &discovery)
	if err != nil {
		return nil, err
	}
	return evaluateRuntimePlanContext(ctx, root, plan, inputs, allowedKinds, phase)
}

func evaluateRuntimePlan(root string, plan *runtimePlan, inputs ExecutionInputs, allowedKinds map[policy.Kind]struct{}, phase evaluationPhase) (*CheckReport, error) {
	return evaluateRuntimePlanContext(context.Background(), root, plan, inputs, allowedKinds, phase)
}

func evaluateRuntimePlanContext(ctx context.Context, root string, plan *runtimePlan, inputs ExecutionInputs, allowedKinds map[policy.Kind]struct{}, phase evaluationPhase) (*CheckReport, error) {
	return evaluateRuntimePlanWithRootResolverContext(ctx, root, plan, inputs, allowedKinds, phase, pathidentity.ResolveExisting)
}

func evaluateRuntimePlanWithRootResolverContext(lifecycle context.Context, root string, plan *runtimePlan, inputs ExecutionInputs, allowedKinds map[policy.Kind]struct{}, phase evaluationPhase, resolveRoot func(string) (string, error)) (*CheckReport, error) {
	if lifecycle == nil {
		return nil, errors.New("runtime evaluation context is required")
	}
	if err := lifecycle.Err(); err != nil {
		return nil, err
	}
	ruleIndexes := plan.indexesFor(allowedKinds, phase)
	normalize := func(inputs ExecutionInputs) (normalizedEvaluationInputSet, error) {
		return normalizeEvaluationInputWithRootResolver(
			root, inputs, resolveRoot, prospectiveResolverFrom(lifecycle), foreignReadPathsDropped(lifecycle), recordedWritePath(lifecycle),
		)
	}
	if readsOnDemand(lifecycle, phase) && len(ruleIndexes) == 0 {
		// No rule judges this call, so only its write boundaries count.
		inputs = ExecutionInputs{WritePaths: inputs.WritePaths, WriteEpochs: inputs.WriteEpochs}
	}
	recorded := inputs
	deferReads := readsOnDemand(lifecycle, phase) && len(recorded.ReadPaths) > 0
	if deferReads {
		inputs.ReadPaths = nil
	}
	normalized, err := normalize(inputs)
	if err != nil {
		return nil, err
	}
	var unjudged map[int]struct{}
	if deferReads {
		var needed bool
		if needed, unjudged = plan.readConsumers(ruleIndexes, normalized.inputs.WritePaths); needed {
			if normalized, err = normalize(recorded); err != nil {
				return nil, err
			}
		}
	}
	report := NewEmptyReport(root, ingest.LockfilePath, plan.defaultMode, normalized.inputs)
	ctx := &evalContext{
		lifecycle:        lifecycle,
		repoRoot:         root,
		paths:            normalized.paths,
		rawCommands:      normalized.rawCommands,
		currentCommands:  normalized.currentCommands,
		preCommand:       phase == evaluationPreCommand,
		preWrite:         phase == evaluationPreWrite,
		matchers:         plan.pathMatchers,
		templateMatchers: plan.templateMatchers,
		commandCache:     newCommandInvocationCache(plan.commandExpectations),
		commandEvidence:  newCommandEvidenceIndex(normalized.inputs, root),
		evidenceCache:    newEvidenceSnapshotCache(),
		evidenceMemo:     newEvidenceMatchMemo(),
		contextMemo:      newMatchContextMemo(normalized.inputs.WritePaths),
	}
	ruleCount := len(ruleIndexes)
	if ruleIndexes == nil {
		ruleCount = len(plan.rules)
	}

	batchedScripts, err := evaluateBatchedRequireScripts(ctx, plan.rules, ruleIndexes, plan.defaultMode, normalized.inputs)
	if err != nil {
		return nil, err
	}
	for index := range ruleCount {
		ruleIndex := index
		if ruleIndexes != nil {
			ruleIndex = ruleIndexes[index]
		}
		if _, skip := unjudged[ruleIndex]; skip {
			continue
		}
		rule := &plan.rules[ruleIndex]
		if err := ctx.lifecycleContext().Err(); err != nil {
			return nil, err
		}
		if phase == evaluationPreCommand && rule.Kind.IsComposite() {
			matched, err := compositeRuleTriggerMatches(ctx, rule, normalized.inputs)
			if err != nil {
				return nil, err
			}
			if !matched {
				continue
			}
		}
		if batchedScripts.handled[index] {
			if v := batchedScripts.violations[index]; v != nil {
				report.Violations = append(report.Violations, *v)
			}
			continue
		}
		v, err := evaluateRule(ctx, rule, plan.defaultMode, normalized.inputs)
		if err != nil {
			return nil, err
		}
		if v != nil {
			report.Violations = append(report.Violations, *v)
		}
	}
	if err := normalized.paths.revalidateRoot(); err != nil {
		return nil, err
	}

	report.Finalize()
	report.NextAction = nextActionForViolations(report.Violations)
	// A rule that was left out cannot turn a block into a pass.
	report.cacheableDecision = !ctx.operationalFailure && (len(unjudged) == 0 || report.Decision == DecisionBlock)
	report.challenges = ctx.challenges
	report.noteUnread(ctx.unread)
	return &report, nil
}

func (plan *runtimePlan) indexesFor(allowedKinds map[policy.Kind]struct{}, phase evaluationPhase) []int {
	if phase == evaluationPreCommand {
		return plan.preCommandRules
	}
	if phase == evaluationPreWrite {
		return plan.preWriteRules
	}
	if allowedKinds == nil {
		return nil
	}
	if len(allowedKinds) == 0 {
		return []int{}
	}
	if len(allowedKinds) == 1 {
		for kind := range allowedKinds {
			indexes := plan.rulesByKind[kind]
			if indexes == nil {
				return []int{}
			}
			return indexes
		}
	}
	selectedCount := 0
	for kind := range allowedKinds {
		selectedCount += len(plan.rulesByKind[kind])
	}
	if selectedCount == len(plan.rules) {
		return nil
	}
	indexes := make([]int, 0, selectedCount)
	for index := range plan.rules {
		if _, include := allowedKinds[plan.rules[index].Kind]; include {
			indexes = append(indexes, index)
		}
	}
	return indexes
}
