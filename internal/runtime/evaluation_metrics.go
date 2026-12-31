package runtime

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/stackdetect"
)

// EvaluationMetrics is a deterministic structural cost model. It reports
// matcher work units rather than wall-clock time so repeated offline replays
// remain byte-stable and comparable across machines.
type EvaluationMetrics struct {
	RuleCount              int   `json:"rule_count"`
	EvidenceItemCount      int   `json:"evidence_item_count"`
	PatternComparisonUnits int64 `json:"pattern_comparison_units"`
	ExternalRuleCount      int   `json:"external_rule_count"`
	EstimatedUnits         int64 `json:"estimated_units"`
}

// BoundApprovalRuleIDs returns the blocking legacy rules that use the reserved
// authority-change approval claim and match at least one proposed write. The
// matching is performed against the same fresh runtime plan as policy
// evaluation, so callers cannot authorize an action from a stale lockfile or
// from a claim-only cache result.
func (e *CompiledPolicyEvaluator) BoundApprovalRuleIDs(repoRoot string, writePaths []string) ([]string, error) {
	if e == nil || e.plan == nil {
		return nil, fmt.Errorf("compiled policy evaluator is nil")
	}
	plan := e.planForRoot(repoRoot)
	ids := make([]string, 0)
	for _, rule := range plan.rules {
		if !rule.Mode.IsBlocking() || !hasBoundApprovalClaimRule(rule) {
			continue
		}
		matched, err := matchingPathsWithMatchers(plan.pathMatchers, writePaths, rule.WhenPaths)
		if err != nil {
			return nil, fmt.Errorf("match bound approval rule %q: %w", rule.ID, err)
		}
		if len(matched) > 0 {
			ids = append(ids, rule.ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// HasBoundApprovalRules reports whether the current plan contains any blocking
// authority-change approval rule. Command hooks use this when the host cannot
// infer exact repository write paths from an arbitrary shell string.
func (e *CompiledPolicyEvaluator) HasBoundApprovalRules() bool {
	if e == nil || e.plan == nil {
		return false
	}
	for _, rule := range e.plan.rules {
		if rule.Mode.IsBlocking() && hasBoundApprovalClaimRule(rule) {
			return true
		}
	}
	return false
}

// ExpectsCommandSuccess reports whether a success of command can prove a rule
// of the current plan. Assurance gates accept several spellings of one command,
// so they match by its words.
func (e *CompiledPolicyEvaluator) ExpectsCommandSuccess(repoRoot, command string) bool {
	if e == nil || e.plan == nil {
		return false
	}
	normalized := normalizeCommandSemantics(command, repoRoot)
	if normalized == "" {
		return false
	}
	stripped := stripTrailingRedirects(normalized)
	expects := func(commands []string, match policy.CommandMatch) bool {
		if len(commands) == 0 {
			return false
		}
		expected := normalizeExpectedCommands(commands, repoRoot)
		return successfulCommandMatchesExpected(normalized, expected, match) ||
			singleCommandMatchesExpected(stripped, expected, match)
	}
	for _, rule := range e.plan.rules {
		if rule.Kind == policy.KindRequireCommandSuccess && (expects(rule.Commands, rule.CommandMatch) ||
			rule.Cover != "" && stackdetect.RunsPackageTests(normalized)) {
			return true
		}
		for index := range rule.Checks {
			check := &rule.Checks[index]
			if check.Kind == policy.KindRequireCommandSuccess && expects(check.Commands, check.CommandMatch) {
				return true
			}
		}
		for index := range rule.Assurance {
			for _, expected := range rule.Assurance[index].Commands {
				if containsCommandWords(stripped, normalizeCommandSemantics(expected, repoRoot)) {
					return true
				}
			}
		}
	}
	return false
}

func containsCommandWords(command, expected string) bool {
	words := map[string]struct{}{}
	for _, word := range strings.Fields(command) {
		words[word] = struct{}{}
	}
	required := strings.Fields(expected)
	for _, word := range required {
		if _, present := words[word]; !present && word != "run" {
			return false
		}
	}
	return len(required) > 0
}

// PolicyDigests returns the source and lock identities from one validated
// compiled plan. It is used by receipt consumers that must bind an approval
// to the exact policy generation used for the pre-write decision.
func (e *CompiledPolicyEvaluator) PolicyDigests() (sourceDigest, lockDigest string, err error) {
	if e == nil || e.plan == nil {
		return "", "", fmt.Errorf("compiled policy evaluator is nil")
	}
	return e.plan.sourceDigest, e.plan.lockDigest, nil
}

// BoundApprovalClaim is reserved for the built-in authority-change approval
// template. A matching claim remains useful as completion evidence, but never
// authorizes a native pre-write without a verified operator receipt.
const BoundApprovalClaim = "authority-change-approved"

func hasBoundApprovalClaim(claims []string) bool {
	for _, claim := range claims {
		if claim == BoundApprovalClaim {
			return true
		}
	}
	return false
}

func hasBoundApprovalClaimRule(rule policy.Rule) bool {
	if rule.Kind == policy.KindRequireClaim && hasBoundApprovalClaim(rule.Claims) {
		return true
	}
	for _, check := range rule.Checks {
		if check.Kind == policy.KindRequireClaim && hasBoundApprovalClaim(check.Claims) {
			return true
		}
	}
	return false
}

// CompiledPolicyEvaluator owns one validated in-memory runtime plan.
type CompiledPolicyEvaluator struct {
	plan       *runtimePlan
	rootMu     sync.Mutex
	root       string
	rootedPlan *runtimePlan
}

// CompiledActionRuntime is the production action evaluator and the exact
// immutable policy identities from the same decoded lock snapshot.
type CompiledActionRuntime struct {
	Evaluator       *action.Evaluator
	Plan            *action.CompiledPlan
	SourceDigest    string
	LockDigest      string
	ToolCount       int
	ActionRuleCount int
}

// EvaluationTrace records which rules were actually triggered by the replay
// inputs, including satisfied rules that therefore emitted no violation.
type EvaluationTrace struct {
	MatchedRuleIDs []string
}

// NewCompiledPolicyEvaluator strictly decodes current compiler output without
// reading or publishing a repository lockfile.
func NewCompiledPolicyEvaluator(lockfile []byte) (*CompiledPolicyEvaluator, error) {
	if int64(len(lockfile)) > maxLockfileBytes {
		return nil, fmt.Errorf("compiled policy exceeds %d bytes", maxLockfileBytes)
	}
	decoded, err := decodeLockfile(lockfile)
	if err != nil {
		return nil, err
	}
	plan, err := compileRuntimePlanFromLock(decoded)
	if err != nil {
		return nil, err
	}
	return &CompiledPolicyEvaluator{plan: plan}, nil
}

// Check evaluates inputs through the same typed plan and matcher used by the
// repository evaluator, while keeping the candidate lockfile in memory.
func (e *CompiledPolicyEvaluator) Check(repoRoot string, inputs ExecutionInputs) (*CheckReport, EvaluationMetrics, error) {
	return e.CheckContext(context.Background(), repoRoot, inputs)
}

// CheckContext evaluates an immutable plan under the caller lifecycle.
func (e *CompiledPolicyEvaluator) CheckContext(ctx context.Context, repoRoot string, inputs ExecutionInputs) (*CheckReport, EvaluationMetrics, error) {
	report, metrics, _, err := e.CheckWithTraceContext(ctx, repoRoot, inputs)
	return report, metrics, err
}

// CheckWithTrace evaluates one immutable plan and returns exact trigger
// evidence in addition to the production report.
func (e *CompiledPolicyEvaluator) CheckWithTrace(repoRoot string, inputs ExecutionInputs) (*CheckReport, EvaluationMetrics, EvaluationTrace, error) {
	return e.CheckWithTraceContext(context.Background(), repoRoot, inputs)
}

// CheckWithTraceContext evaluates an immutable plan under the caller lifecycle.
func (e *CompiledPolicyEvaluator) CheckWithTraceContext(ctx context.Context, repoRoot string, inputs ExecutionInputs) (*CheckReport, EvaluationMetrics, EvaluationTrace, error) {
	if e == nil || e.plan == nil {
		return nil, EvaluationMetrics{}, EvaluationTrace{}, fmt.Errorf("compiled policy evaluator is nil")
	}
	plan := e.planForRoot(repoRoot)
	report, err := evaluateRuntimePlanContext(ctx, repoRoot, plan, inputs, nil, evaluationComplete)
	if err != nil {
		return nil, EvaluationMetrics{}, EvaluationTrace{}, err
	}
	matched, err := matchedRuleIDs(repoRoot, plan, report.Inputs, inputs)
	if err != nil {
		return nil, EvaluationMetrics{}, EvaluationTrace{}, err
	}
	return report, evaluationMetrics(plan.rules, report.Inputs), EvaluationTrace{MatchedRuleIDs: matched}, nil
}

func (e *CompiledPolicyEvaluator) planForRoot(repoRoot string) *runtimePlan {
	e.rootMu.Lock()
	defer e.rootMu.Unlock()
	if e.rootedPlan != nil && e.root == repoRoot {
		return e.rootedPlan
	}
	e.root = repoRoot
	e.rootedPlan = e.plan.withCommandExpectationRoot(repoRoot)
	return e.rootedPlan
}

// TriggeredRuleIDs returns the rules that the normalized inputs of a report
// triggered, satisfied or not, without evaluating them again.
func (e *CompiledPolicyEvaluator) TriggeredRuleIDs(repoRoot string, inputs ExecutionInputs) ([]string, error) {
	if e == nil || e.plan == nil {
		return nil, fmt.Errorf("compiled policy evaluator is nil")
	}
	return matchedRuleIDs(repoRoot, e.planForRoot(repoRoot), inputs, inputs)
}

// NeedWorktree returns those of the rules that can stop a commit and need a worktree that
// holds what is committed, because they read files there themselves, as a script does. If a
// file of the commit is staged in part, that includes the rules that look whether a
// companion is still there, and those whose claim speaks for the file. All others judge
// paths and recorded evidence. A composite needs what its checks need.
func (e *CompiledPolicyEvaluator) NeedWorktree(ids []string, stagedInPart bool) []string {
	needs := func(kind policy.Kind) bool {
		switch kind {
		case policy.KindRequireFreshFile, policy.KindRequireEvidence, policy.KindRequireScript, policy.KindRequireAssurance:
			return true
		case policy.KindCoupleChange, policy.KindRequireClaim:
			return stagedInPart
		}
		return false
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		return !slices.ContainsFunc(e.plan.rules, func(rule policy.Rule) bool {
			mode := rule.Mode
			if mode == "" {
				mode = e.plan.defaultMode
			}
			return rule.ID == id && mode.IsBlocking() &&
				(needs(rule.Kind) || slices.ContainsFunc(rule.Checks, func(check policy.Check) bool { return needs(check.Kind) }))
		})
	})
}

// MetRuleIDs returns the rules that the inputs of a report triggered and that it
// does not reject.
func (e *CompiledPolicyEvaluator) MetRuleIDs(report *CheckReport) ([]string, error) {
	triggered, err := e.TriggeredRuleIDs(report.RepoRoot, report.Inputs)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(triggered, func(id string) bool {
		return slices.ContainsFunc(report.Violations, func(violation Violation) bool { return violation.RuleID == id })
	}), nil
}

// RuleIDs returns every compiled candidate rule in stable lexical order.
func (e *CompiledPolicyEvaluator) RuleIDs() []string {
	if e == nil || e.plan == nil {
		return []string{}
	}
	ids := make([]string, 0, len(e.plan.rules))
	for _, rule := range e.plan.rules {
		ids = append(ids, rule.ID)
	}
	sort.Strings(ids)
	return ids
}

// RequireScriptRuleIDs returns every external-script rule before evaluation so
// callers that promise side-effect-free inspection can fail closed.
func (e *CompiledPolicyEvaluator) RequireScriptRuleIDs() []string {
	if e == nil || e.plan == nil {
		return []string{}
	}
	return requireScriptRuleIDs(e.plan.rules)
}

// ActionRuntime returns a fresh pure evaluator over the canonical action plan
// already validated by the production lock decoder. The returned source and
// lock digests belong to that exact plan snapshot.
func (e *CompiledPolicyEvaluator) ActionRuntime() (CompiledActionRuntime, error) {
	if e == nil || e.plan == nil || e.plan.actions == nil {
		return CompiledActionRuntime{}, fmt.Errorf("compiled policy evaluator is nil")
	}
	evaluator, err := action.NewEvaluator(e.plan.actions)
	if err != nil {
		return CompiledActionRuntime{}, fmt.Errorf("prepare compiled action evaluator: %w", err)
	}
	plan := e.plan.actions.Plan()
	return CompiledActionRuntime{
		Evaluator: evaluator, Plan: e.plan.actions, SourceDigest: e.plan.sourceDigest,
		LockDigest: e.plan.lockDigest, ToolCount: len(plan.Tools),
		ActionRuleCount: len(plan.Rules),
	}, nil
}

// CustomRuntimeManifestDigest returns the compiled identity for one
// repository-owned runtime so bridge callers can bind the bytes they execute
// to the already validated immutable plan.
func (e *CompiledPolicyEvaluator) CustomRuntimeManifestDigest(runtime string) (string, bool) {
	if e == nil || e.plan == nil {
		return "", false
	}
	digest, ok := e.plan.customRuntimeDigests[runtime]
	return digest, ok
}

// CheckRepoPolicyWithMetrics validates the current repository lock and returns
// the same report plus deterministic structural cost evidence.
func (e *Evaluator) CheckRepoPolicyWithMetrics(startPath string, inputs ExecutionInputs) (*CheckReport, EvaluationMetrics, error) {
	discovery, err := ingest.DiscoverPolicyRepo(startPath)
	if err != nil {
		return nil, EvaluationMetrics{}, err
	}
	if !discovery.Discovered {
		return nil, EvaluationMetrics{}, fmt.Errorf("no policy markers discovered")
	}
	plan, err := e.loadFreshRuntimePlanWithDiscovery(context.Background(), discovery.RepoRoot, &discovery)
	if err != nil {
		return nil, EvaluationMetrics{}, err
	}
	report, err := evaluateRuntimePlan(discovery.RepoRoot, plan, inputs, nil, evaluationComplete)
	if err != nil {
		return nil, EvaluationMetrics{}, err
	}
	return report, evaluationMetrics(plan.rules, report.Inputs), nil
}

// CurrentCompiledPolicyEvaluator validates and snapshots the current immutable
// plan without evaluating it. The source digest lets comparison callers prove
// that separately compiled candidates used the same source snapshot.
func (e *Evaluator) CurrentCompiledPolicyEvaluator(startPath string) (*CompiledPolicyEvaluator, string, error) {
	discovery, err := ingest.DiscoverPolicyRepo(startPath)
	if err != nil {
		return nil, "", err
	}
	if !discovery.Discovered {
		return nil, "", fmt.Errorf("no policy markers discovered")
	}
	plan, err := e.loadFreshRuntimePlanWithDiscovery(context.Background(), discovery.RepoRoot, &discovery)
	if err != nil {
		return nil, "", err
	}
	return &CompiledPolicyEvaluator{plan: plan}, plan.sourceDigest, nil
}

// LoadedCompiledPolicyEvaluator returns the plan this evaluator last validated
// for root without validating it again, for the rest of the request whose
// evaluation loaded it. It reports false when no plan of root is loaded.
func (e *Evaluator) LoadedCompiledPolicyEvaluator(root string) (*CompiledPolicyEvaluator, bool) {
	if e == nil {
		return nil, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	entry, loaded := e.plans[root]
	if !loaded || !entry.freshnessValid {
		return nil, false
	}
	return &CompiledPolicyEvaluator{plan: entry.plan}, true
}

// NormalizeReplayInputs applies production path, command, result, and claim
// normalization without evaluating a policy.
func NormalizeReplayInputs(repoRoot string, inputs ExecutionInputs) (ExecutionInputs, error) {
	normalized, err := normalizeEvaluationInput(repoRoot, inputs)
	if err != nil {
		return Empty(), err
	}
	return normalized.inputs, nil
}

type normalizedEvaluationInputSet struct {
	inputs          ExecutionInputs
	rawCommands     []string
	currentCommands []string
	paths           *evaluationPathState
}

func normalizeEvaluationInput(root string, inputs ExecutionInputs) (normalizedEvaluationInputSet, error) {
	return normalizeEvaluationInputWithRootResolver(root, inputs, pathidentity.ResolveExisting, nil, false, nil)
}

// normalizeEvaluationInputWithRootResolver normalizes one evaluation's
// inputs. recordedWrite names the write paths that are recorded evidence; nil
// treats every write path as pending.
func normalizeEvaluationInputWithRootResolver(root string, inputs ExecutionInputs, resolveRoot func(string) (string, error), prospective *pathidentity.ProspectiveResolver, dropForeignReads bool, recordedWrite func(string) bool) (normalizedEvaluationInputSet, error) {
	paths, err := newEvaluationPathStateWithRootResolver(root, resolveRoot, prospective)
	if err != nil {
		return normalizedEvaluationInputSet{}, err
	}
	normalizeReads := normalizePathsWithResolver
	if dropForeignReads {
		normalizeReads = normalizeRepoReadPathsWithResolver
	}
	// Recorded reads and writes are evidence, not write targets, so their
	// directories are inspected once for the whole set rather than once per
	// path. Pending writes are observed on every use.
	var reads []string
	writePaths := newWritePathNormalization(inputs.WritePaths, inputs.GitPaths)
	if err := paths.prospective.WithListedParents(func() error {
		var normalizeErr error
		reads, normalizeErr = normalizeReads(inputs.ReadPaths, paths.resolvedRoot, paths.prospective)
		if normalizeErr != nil || recordedWrite == nil {
			return normalizeErr
		}
		return writePaths.normalize(paths.resolvedRoot, paths.prospective, recordedWrite, true)
	}); err != nil {
		return normalizedEvaluationInputSet{}, err
	}
	if err := paths.prospective.WithConfirmedSpellings(func() error {
		return writePaths.normalize(paths.resolvedRoot, paths.prospective, func(path string) bool {
			return recordedWrite == nil || !recordedWrite(path)
		}, false)
	}); err != nil {
		return normalizedEvaluationInputSet{}, err
	}
	writes, epochs := writePaths.pathsAndEpochs(inputs.WriteEpochs)
	normalized := finishInputNormalization(inputs, reads, writes, epochs)
	normalized.paths = paths
	return normalized, nil
}

func finishInputNormalization(inputs ExecutionInputs, reads, writes []string, epochs map[string]uint64) normalizedEvaluationInputSet {
	results := normalizeCommandResults(inputs.CommandResults)
	// Different spellings of one path (absolute and repo-relative) collapse to
	// one normalized entry, so rule evaluation never repeats work for it.
	reads = dedupePreservingOrder(reads)
	writes = dedupePreservingOrder(writes)
	commands := append([]string{}, inputs.Commands...)
	for _, result := range results {
		if result.ranInSession() {
			commands = append(commands, result.Command)
		}
	}
	return normalizedEvaluationInputSet{
		inputs: ExecutionInputs{
			ReadPaths: reads, WritePaths: writes, WriteEpochs: epochs,
			Commands: dedupePreservingOrder(normalizeCommands(commands)),
			Claims:   normalizeCommands(inputs.Claims), CommandResults: results,
			UnfinishedCommands: inputs.UnfinishedCommands, ContentUnknown: inputs.ContentUnknown, UnboundPath: inputs.UnboundPath, CommittedWrites: inputs.CommittedWrites, GitPaths: inputs.GitPaths, OtherRevision: inputs.OtherRevision, Unstaged: inputs.Unstaged, NamedOnly: inputs.NamedOnly, StagedOutside: inputs.StagedOutside, ReadsUnknown: inputs.ReadsUnknown, Challenges: inputs.Challenges,
		},
		rawCommands:     rawCommandsPreservingSyntax(inputs.Commands, inputs.CommandResults),
		currentCommands: rawCommandsPreservingSyntax(inputs.Commands, nil),
	}
}

func evaluationMetrics(rules []policy.Rule, inputs ExecutionInputs) EvaluationMetrics {
	metrics := EvaluationMetrics{RuleCount: len(rules), EvidenceItemCount: evidenceItemCount(inputs)}
	for index := range rules {
		metrics.PatternComparisonUnits += ruleComparisonUnits(&rules[index], inputs)
		metrics.ExternalRuleCount += requireScriptBoundaryCount(&rules[index])
	}
	metrics.EstimatedUnits = int64(metrics.RuleCount+metrics.EvidenceItemCount+metrics.ExternalRuleCount) + metrics.PatternComparisonUnits
	return metrics
}

func requireScriptRuleIDs(rules []policy.Rule) []string {
	ids := []string{}
	for index := range rules {
		if requireScriptBoundaryCount(&rules[index]) > 0 {
			ids = append(ids, rules[index].ID)
		}
	}
	sort.Strings(ids)
	return ids
}

func requireScriptBoundaryCount(rule *policy.Rule) int {
	count := 0
	if rule.Kind == policy.KindRequireScript {
		count++
	}
	for _, check := range rule.Checks {
		if check.Kind == policy.KindRequireScript {
			count++
		}
	}
	return count
}

func matchedRuleIDs(repoRoot string, plan *runtimePlan, normalized, original ExecutionInputs) ([]string, error) {
	ctx := &evalContext{
		repoRoot:         repoRoot,
		rawCommands:      rawCommandsPreservingSyntax(original.Commands, original.CommandResults),
		currentCommands:  rawCommandsPreservingSyntax(original.Commands, nil),
		matchers:         plan.pathMatchers,
		templateMatchers: plan.templateMatchers,
		commandCache:     newCommandInvocationCache(plan.commandExpectations),
		commandEvidence:  newCommandEvidenceIndex(normalized, repoRoot),
		contextMemo:      newMatchContextMemo(normalized.WritePaths),
	}
	ids := []string{}
	for index := range plan.rules {
		inputs := normalized
		if plan.rules[index].Kind == policy.KindRequireCommandSuccess {
			inputs = normalized.includingCommitted()
		}
		matched, err := ruleTriggerMatches(ctx, &plan.rules[index], inputs)
		if err != nil {
			return nil, err
		}
		if matched {
			ids = append(ids, plan.rules[index].ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func ruleTriggerMatches(ctx *evalContext, rule *policy.Rule, inputs ExecutionInputs) (bool, error) {
	inputs, scopeMatched, err := inputsInRuleScope(ctx.matchers, rule, inputs)
	if err != nil {
		return true, nil
	}
	if !scopeMatched {
		return false, nil
	}
	var paths []string
	switch rule.Kind {
	case policy.KindDenyWrite:
		paths, err = matchingPathsWithExclusions(ctx.matchers, inputs.WritePaths, rule.Paths, rule.ExcludePaths)
	case policy.KindRequireRead:
		paths, err = matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, rule.Paths)
	case policy.KindCoupleChange:
		if coupleChangeUsesTemplateOwners(rule) {
			var contexts []matchContext
			contexts, err = collectCoupleSourceContexts(ctx, rule.Paths, rule.WhenPaths, inputs.WritePaths)
			for _, context := range contexts {
				paths = append(paths, context.path)
			}
		} else {
			paths, err = matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, rule.Paths)
		}
	case policy.KindForbidCommand:
		commands := matchingForbiddenCommandsWithCache(ctx.commandCache, ctx.rawCommands, rule.Commands, ctx.repoRoot, rule.CommandMatch)
		if len(commands) == 0 {
			return false, nil
		}
		if len(rule.WhenPaths) == 0 {
			return true, nil
		}
		paths, err = matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, rule.WhenPaths)
	case policy.KindAllOf, policy.KindAnyOf, policy.KindNot:
		return compositeRuleTriggerMatches(ctx, rule, inputs)
	case policy.KindRequireFreshFile, policy.KindRequireEvidence, policy.KindRequireScript:
		var contexts []matchContext
		contexts, err = ctx.collectMatchContexts(inputs.WritePaths, rule.WhenPaths)
		return len(contexts) > 0, err
	default:
		paths, err = matchingPathsWithMatchers(ctx.matchers, inputs.WritePaths, rule.WhenPaths)
	}
	return len(paths) > 0, err
}

func evidenceItemCount(inputs ExecutionInputs) int {
	return len(inputs.ReadPaths) + len(inputs.WritePaths) + len(inputs.Commands) + len(inputs.Claims) + len(inputs.CommandResults)
}

func ruleComparisonUnits(rule *policy.Rule, inputs ExecutionInputs) int64 {
	reads, writes := int64(len(inputs.ReadPaths)), int64(len(inputs.WritePaths))
	commands := int64(len(inputs.Commands) + len(inputs.CommandResults))
	claims := int64(len(inputs.Claims))
	units := int64(len(rule.ScopePaths)) * (reads + writes)
	switch rule.Kind {
	case policy.KindDenyWrite:
		units += int64(len(rule.Paths)+len(rule.ExcludePaths)) * writes
	case policy.KindRequireRead:
		units += int64(len(rule.Paths))*writes + int64(len(rule.BeforePaths))*reads
	case policy.KindRequireCommand, policy.KindRequireCommandSuccess, policy.KindForbidCommand:
		units += int64(len(rule.WhenPaths))*writes + int64(len(rule.Commands))*commands
	case policy.KindCoupleChange:
		units += int64(len(rule.Paths)+len(rule.WhenPaths)) * writes
	case policy.KindRequireClaim:
		units += int64(len(rule.WhenPaths))*writes + int64(len(rule.Claims))*claims
	default:
		units += int64(len(rule.WhenPaths)) * writes
	}
	return units
}
