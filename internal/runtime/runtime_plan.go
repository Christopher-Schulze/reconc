package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"unsafe"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/customruntime"
	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/parser"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/templates"
)

// Evaluator owns immutable compiled plans. A short-lived evaluator preserves
// the public one-shot behavior; the hook worker keeps one evaluator for its
// lifetime so unchanged repositories skip lock JSON decoding and plan build.
type Evaluator struct {
	mu               sync.Mutex
	plans            map[string]runtimePlanCacheEntry
	loads            map[string]*runtimePlanLoad
	loadSlots        chan struct{}
	planBytes        uint64
	useSerial        uint64
	loadSeq          uint64
	loadHook         func(runtimePlanLoadStage)
	joinHook         func(root string, callers int, gen uint64)
	drainHook        func(root string, gen uint64)
	cacheObserveHook func(root string, gen uint64)
	slotWaitHook     func(root string)
	loadStats        *sourceFreshnessStats
	// planFreshnessFile locates the persisted plan freshness of a root, or
	// is nil when this evaluator persists none.
	planFreshnessFile func(root string) string
}

const maxRuntimePlanCacheEntries = 32

// The byte bound covers retained immutable plans in addition to the count
// bound. A compiled plan can be substantially larger than its lockfile, so
// admission uses conservative graph accounting rather than entry count alone.
const maxRuntimePlanCacheBytes = 128 << 20

// One evaluator may compile at most four distinct roots concurrently. This
// bounds transient lockfile/source/compiled-plan graphs that are not yet
// eligible for the retained-plan budget and remains cancellation-aware.
const maxRuntimePlanConcurrentLoads = 4

type runtimePlanCacheEntry struct {
	lockHash       [sha256.Size]byte
	freshness      [sha256.Size]byte
	freshnessValid bool
	lastUsed       uint64
	gen            uint64
	plan           *runtimePlan
	bytes          uint64
	// outdated marks a plan compiled from sources instead of the lockfile.
	outdated bool
}

type runtimePlanLoad struct {
	done   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	// discovery is the creating caller's discovery of the root, or nil; a
	// validation of an existing plan reuses it.
	discovery *ingest.DiscoveryResult
	plan      *runtimePlan
	err       error
	callers   int
	gen       uint64
	joinable  bool
	finished  bool
}

type runtimePlanLoadStage uint8

const (
	runtimePlanLoadAfterSourceSnapshot runtimePlanLoadStage = iota + 1
	runtimePlanLoadAfterInitialFreshness
	runtimePlanLoadAfterPublicationLock
)

type runtimePlan struct {
	defaultMode            policy.Mode
	rules                  []policy.Rule
	ruleByID               map[string]int
	rulesByKind            map[policy.Kind][]int
	preCommandRules        []int
	preWriteRules          []int
	sourceDigest           string
	lockDigest             string
	sourceCount            int
	actions                *action.CompiledPlan
	customRuntimeDigests   map[string]string
	sources                []runtimeSource
	templateDependencies   []templates.Dependency
	sourceFreshness        sourceFreshnessRecipe
	pathMatchers           *runtimePathMatchers
	templateMatchers       *runtimeTemplateMatchers
	commandExpectations    *commandExpectationPlan
	commandExpectationRoot string
	memoryBytes            uint64
}

type runtimeEnvelope struct {
	Schema               string                  `json:"$schema"`
	CompilerVersion      string                  `json:"compiler_version"`
	FormatVersion        string                  `json:"format_version"`
	RepoRoot             string                  `json:"repo_root"`
	DefaultMode          policy.Mode             `json:"default_mode"`
	RuleCount            int                     `json:"rule_count"`
	SourceCount          int                     `json:"source_count"`
	SourceDigest         string                  `json:"source_digest"`
	LockDigest           string                  `json:"lock_digest"`
	SourcePrecedence     []policy.SourceKind     `json:"source_precedence"`
	Discovery            ingest.DiscoveryResult  `json:"discovery"`
	Sources              []runtimeSource         `json:"sources"`
	TemplateDependencies []templates.Dependency  `json:"template_dependencies,omitempty"`
	Rules                json.RawMessage         `json:"rules"`
	Actions              json.RawMessage         `json:"actions"`
	CustomRuntimes       []customruntime.Summary `json:"custom_runtimes,omitempty"`
}

type runtimeSource struct {
	Kind          policy.SourceKind `json:"kind"`
	Path          string            `json:"path"`
	ContentSHA256 string            `json:"content_sha256"`
	BlockID       string            `json:"block_id,omitempty"`
	LineStart     int               `json:"line_start,omitempty"`
}

// NewEvaluator returns an isolated plan owner with no process-global state.
func NewEvaluator() *Evaluator {
	return &Evaluator{
		plans:     make(map[string]runtimePlanCacheEntry),
		loads:     make(map[string]*runtimePlanLoad),
		loadSlots: make(chan struct{}, maxRuntimePlanConcurrentLoads),
	}
}

// loadFreshRuntimePlanWithDiscovery loads the plan of root; discovery, when
// not nil, is the caller's discovery of root for this evaluation, which the
// validation of an existing plan reuses instead of discovering again.
func (e *Evaluator) loadFreshRuntimePlanWithDiscovery(ctx context.Context, root string, discovery *ingest.DiscoveryResult) (*runtimePlan, error) {
	if ctx == nil {
		return nil, context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e == nil {
		e = NewEvaluator()
	}
	plan, err := e.loadRuntimePlanWithDiscovery(ctx, root, discovery)
	if err != nil {
		if runtimePlanCallerAbort(err) {
			return nil, err
		}
		return nil, lockfileRefreshRequired(err)
	}
	return plan, nil
}

func (e *Evaluator) loadRuntimePlanWithDiscovery(ctx context.Context, root string, discovery *ingest.DiscoveryResult) (*runtimePlan, error) {
	if ctx == nil {
		return nil, context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e == nil {
		e = NewEvaluator()
	}
	e.mu.Lock()
	if e.plans == nil {
		e.plans = make(map[string]runtimePlanCacheEntry)
	}
	if e.loads == nil {
		e.loads = make(map[string]*runtimePlanLoad)
	}
	if e.loadSlots == nil {
		e.loadSlots = make(chan struct{}, maxRuntimePlanConcurrentLoads)
	}
	if active := e.loads[root]; active != nil && active.joinable {
		active.callers++
		callers, gen := active.callers, active.gen
		e.mu.Unlock()
		e.runJoinHook(root, callers, gen)
		return e.waitRuntimePlanLoad(ctx, root, active)
	}
	slots := e.loadSlots
	e.mu.Unlock()
	e.runSlotWaitHook(root)
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	// A different caller may have published the same-root load while this
	// caller waited for a bounded compilation slot. Reuse it and release the
	// transient slot rather than creating duplicate work.
	e.mu.Lock()
	if active := e.loads[root]; active != nil && active.joinable {
		active.callers++
		callers, gen := active.callers, active.gen
		e.mu.Unlock()
		<-slots
		e.runJoinHook(root, callers, gen)
		return e.waitRuntimePlanLoad(ctx, root, active)
	}
	e.loadSeq++
	loadCtx, loadCancel := context.WithCancel(context.Background())
	active := &runtimePlanLoad{
		done: make(chan struct{}), ctx: loadCtx, cancel: loadCancel, discovery: discovery,
		callers: 1, gen: e.loadSeq, joinable: true,
	}
	e.loads[root] = active
	gen := active.gen
	e.mu.Unlock()
	e.runJoinHook(root, 1, gen)
	go e.runRuntimePlanLoad(root, active, slots)
	return e.waitRuntimePlanLoad(ctx, root, active)
}

func (e *Evaluator) runRuntimePlanLoad(root string, active *runtimePlanLoad, slots chan struct{}) {
	defer func() { <-slots }()
	active.plan, active.err = e.loadRuntimePlanOwned(active.ctx, root, active.gen, active.discovery)
	e.mu.Lock()
	if current, ok := e.loads[root]; ok && current == active {
		delete(e.loads, root)
	}
	active.joinable = false
	active.finished = true
	close(active.done)
	e.mu.Unlock()
	active.cancel()
}

func (e *Evaluator) waitRuntimePlanLoad(
	ctx context.Context,
	root string,
	active *runtimePlanLoad,
) (*runtimePlan, error) {
	select {
	case <-active.done:
		return active.plan, active.err
	case <-ctx.Done():
		cancelWorker := false
		e.mu.Lock()
		if !active.finished && active.callers > 0 {
			active.callers--
			if active.callers == 0 {
				active.joinable = false
				if e.loads[root] == active {
					delete(e.loads, root)
				}
				cancelWorker = true
			}
		}
		e.mu.Unlock()
		if cancelWorker {
			e.runDrainHook(root, active.gen)
			active.cancel()
			<-active.done
		}
		return nil, ctx.Err()
	}
}

func (e *Evaluator) runJoinHook(root string, callers int, gen uint64) {
	if e != nil && e.joinHook != nil {
		e.joinHook(root, callers, gen)
	}
}

func (e *Evaluator) runDrainHook(root string, gen uint64) {
	if e != nil && e.drainHook != nil {
		e.drainHook(root, gen)
	}
}

func (e *Evaluator) runCacheObserveHook(root string, gen uint64) {
	if e != nil && e.cacheObserveHook != nil {
		e.cacheObserveHook(root, gen)
	}
}

func (e *Evaluator) runSlotWaitHook(root string) {
	if e != nil && e.slotWaitHook != nil {
		e.slotWaitHook(root)
	}
}

func runtimePlanCallerAbort(err error) bool {
	return err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}

func (e *Evaluator) loadRuntimePlanOwned(ctx context.Context, root string, gen uint64, discovery *ingest.DiscoveryResult) (*runtimePlan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := readLockfileBytes(root)
	if err != nil {
		return e.failRuntimePlanLoad(root, gen, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lockHash := sha256.Sum256(data)
	e.mu.Lock()
	cached, cachedOK := e.plans[root]
	e.mu.Unlock()
	if cachedOK {
		if cached.lockHash == lockHash && cached.freshnessValid {
			e.runCacheObserveHook(root, gen)
			freshness, freshnessErr := observeRuntimeSourceFreshnessWithStatsContext(ctx, root, cached.plan, discovery, nil)
			if freshnessErr == nil && freshness == cached.freshness {
				e.mu.Lock()
				e.useSerial++
				cached.lastUsed = e.useSerial
				if current, ok := e.plans[root]; ok && current.plan == cached.plan && current.lockHash == cached.lockHash {
					e.plans[root] = cached
				}
				e.mu.Unlock()
				return cached.plan, nil
			}
			if runtimePlanCallerAbort(freshnessErr) {
				return nil, freshnessErr
			}
			if freshnessErr != nil {
				return nil, freshnessErr
			}
			e.invalidateRuntimePlanFrom(root, gen)
		} else if cached.lockHash != lockHash {
			e.invalidateRuntimePlanFrom(root, gen)
		}
	}
	if plan, freshness, ok, err := e.planFromPersistedFreshness(ctx, root, data, lockHash, discovery); err != nil {
		return nil, err
	} else if ok {
		e.cacheRuntimePlan(root, runtimePlanCacheEntry{
			lockHash: lockHash, freshness: freshness, freshnessValid: true,
			gen: gen, plan: plan, bytes: plan.memoryBytes,
		})
		return plan, nil
	}
	loadContext, err := ingest.NewSourceLoadContextWithContext(ctx, root)
	if err != nil {
		return e.failRuntimePlanLoad(root, gen, err)
	}
	bundle, err := ingest.LoadPolicySourcesWithContextAndCancellation(ctx, loadContext)
	if err != nil {
		return e.failRuntimePlanLoad(root, gen, err)
	}
	e.runLoadHook(runtimePlanLoadAfterSourceSnapshot)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	currentDigest, err := compiler.ComputeSourceDigestWithContext(ctx, bundle)
	if err != nil {
		if runtimePlanCallerAbort(err) {
			return nil, err
		}
		e.invalidateRuntimePlanFrom(root, gen)
		return nil, &rerrors.LockfileError{Message: "compute current source digest", Cause: err}
	}

	lock, err := lockfileFor(data, bundle, currentDigest, nil)
	if err != nil {
		return e.failRuntimePlanLoad(root, gen, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lock.byteHash = lockHash
	plan, err := compileRuntimePlanFromLockForRoot(lock, root)
	if err != nil {
		return e.failRuntimePlanLoad(root, gen, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	plan.sourceFreshness, err = newSourceFreshnessRecipe(root, bundle.PolicyIncludePatterns())
	if err != nil {
		return e.failRuntimePlanLoad(root, gen, err)
	}
	freshness, err := observeRuntimeSourceFreshnessFromBundleWithStatsContext(ctx, root, plan, bundle, e.loadStats)
	if err != nil {
		if runtimePlanCallerAbort(err) {
			return nil, err
		}
		e.invalidateRuntimePlanFrom(root, gen)
		return nil, &rerrors.LockfileError{Message: "observe runtime source freshness", Cause: err}
	}
	e.runLoadHook(runtimePlanLoadAfterInitialFreshness)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	publicationLock, err := readLockfileBytes(root)
	if err != nil || sha256.Sum256(publicationLock) != lockHash {
		if runtimePlanCallerAbort(err) {
			return nil, err
		}
		e.invalidateRuntimePlanFrom(root, gen)
		return nil, &rerrors.LockfileError{Message: "compiled lockfile changed while preparing the runtime plan", Cause: err}
	}
	e.runLoadHook(runtimePlanLoadAfterPublicationLock)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	publicationFreshness, err := observeRuntimeSourceFreshnessWithStatsContext(ctx, root, plan, nil, e.loadStats)
	if err != nil || publicationFreshness != freshness {
		if runtimePlanCallerAbort(err) {
			return nil, err
		}
		e.invalidateRuntimePlanFrom(root, gen)
		return nil, &rerrors.LockfileError{Message: "policy sources changed while preparing the runtime plan", Cause: err}
	}
	e.cacheRuntimePlan(root, runtimePlanCacheEntry{
		lockHash: lockHash, freshness: freshness, freshnessValid: true,
		gen: gen, plan: plan, bytes: plan.memoryBytes, outdated: lock.outdated,
	})
	if !lock.outdated {
		e.storePlanFreshness(root, lockHash, freshness, bundle.PolicyIncludePatterns())
	}
	return plan, nil
}

// EnforcesLockfile reports whether the plan this evaluator last loaded for root
// is the stored lockfile, not its unchanged sources compiled in memory.
func (e *Evaluator) EnforcesLockfile(root string) bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	entry, ok := e.plans[root]
	return ok && !entry.outdated
}

func (e *Evaluator) runLoadHook(stage runtimePlanLoadStage) {
	if e != nil && e.loadHook != nil {
		e.loadHook(stage)
	}
}

func (e *Evaluator) failRuntimePlanLoad(root string, gen uint64, err error) (*runtimePlan, error) {
	if runtimePlanCallerAbort(err) {
		return nil, err
	}
	e.invalidateRuntimePlanFrom(root, gen)
	return nil, err
}

func (e *Evaluator) invalidateRuntimePlanFrom(root string, gen uint64) {
	e.mu.Lock()
	if entry, ok := e.plans[root]; ok && entry.gen <= gen {
		e.removeRuntimePlanLocked(root)
	}
	e.mu.Unlock()
}

func (e *Evaluator) cacheRuntimePlan(root string, entry runtimePlanCacheEntry) bool {
	if entry.plan == nil || entry.bytes > maxRuntimePlanCacheBytes {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if current, ok := e.plans[root]; ok && current.gen > entry.gen {
		return false
	}
	if e.plans == nil {
		e.plans = make(map[string]runtimePlanCacheEntry)
	}
	e.useSerial++
	entry.lastUsed = e.useSerial
	e.evictRuntimePlanCache(root, entry.bytes)
	e.plans[root] = entry
	e.planBytes += entry.bytes
	return true
}

func (e *Evaluator) removeRuntimePlanLocked(root string) {
	if entry, ok := e.plans[root]; ok {
		if e.planBytes >= entry.bytes {
			e.planBytes -= entry.bytes
		} else {
			e.planBytes = 0
		}
		delete(e.plans, root)
	}
}

func (e *Evaluator) evictRuntimePlanCache(incomingRoot string, incomingBytes uint64) {
	// Replacing a root must not double-count its retained graph.
	e.removeRuntimePlanLocked(incomingRoot)
	var oldestRoot string
	var oldest uint64
	for len(e.plans)+1 > maxRuntimePlanCacheEntries || e.planBytes+incomingBytes > maxRuntimePlanCacheBytes {
		oldestRoot = ""
		for root, entry := range e.plans {
			if oldestRoot == "" || entry.lastUsed < oldest {
				oldestRoot, oldest = root, entry.lastUsed
			}
		}
		if oldestRoot == "" {
			return
		}
		e.removeRuntimePlanLocked(oldestRoot)
	}
}

func compileRuntimePlanFromLock(lock *decodedLockfile) (*runtimePlan, error) {
	return compileRuntimePlanFromLockForRoot(lock, "")
}

func compileRuntimePlanFromLockForRoot(lock *decodedLockfile, repoRoot string) (*runtimePlan, error) {
	if lock == nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile is nil"}
	}
	if lock.rules != nil {
		if err := validateRuntimeRuleFieldPresence(lock.rulesJSON, lock.rules); err != nil {
			return nil, err
		}
	}
	return compileRuntimePlanPrepared(lock.payload, lock.envelope, lock.rulesJSON, lock.actionsJSON, lock.rules, lock.actions, repoRoot)
}

func compileRuntimePlanPrepared(
	payload map[string]interface{},
	envelope *runtimeEnvelope,
	rulesJSON, actionsJSON []byte,
	rules []policy.Rule,
	compiledActions *action.CompiledPlan,
	repoRoot string,
) (*runtimePlan, error) {
	var err error
	if envelope == nil {
		envelope, err = decodeRuntimeEnvelopeWithParts(payload, rulesJSON, actionsJSON)
	}
	if err != nil {
		return nil, err
	}
	if rules == nil {
		rules, err = decodeRuntimeRulesJSON(envelope.Rules)
		if err != nil {
			return nil, err
		}
	}
	if envelope.RuleCount < 0 || len(rules) != envelope.RuleCount {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile rule_count does not match the typed runtime plan"}
	}
	if envelope.SourceCount < 0 || len(envelope.Sources) != envelope.SourceCount {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile source_count does not match the typed runtime plan"}
	}
	actions := compiledActions
	if actions == nil {
		actions, err = decodeActionPlanJSON(envelope.Actions)
		if err != nil {
			return nil, err
		}
	}
	customRuntimeDigests, err := customRuntimeManifestDigests(envelope)
	if err != nil {
		return nil, err
	}
	plan := &runtimePlan{
		defaultMode:          envelope.DefaultMode,
		rules:                rules,
		ruleByID:             make(map[string]int, len(rules)),
		rulesByKind:          make(map[policy.Kind][]int, len(policy.AllKinds())),
		preCommandRules:      make([]int, 0),
		preWriteRules:        make([]int, 0),
		sourceDigest:         envelope.SourceDigest,
		lockDigest:           envelope.LockDigest,
		sourceCount:          envelope.SourceCount,
		actions:              actions,
		customRuntimeDigests: customRuntimeDigests,
		sources:              append([]runtimeSource(nil), envelope.Sources...),
		templateDependencies: append([]templates.Dependency(nil), envelope.TemplateDependencies...),
	}
	for index := range plan.rules {
		rule := &plan.rules[index]
		if err := validateRuntimeRule(rule); err != nil {
			return nil, &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile rule[%d] is invalid: %s", index, err)}
		}
		if _, duplicate := plan.ruleByID[rule.ID]; duplicate {
			return nil, &rerrors.LockfileError{Message: "compiled lockfile contains duplicate rule id: " + rule.ID}
		}
		plan.ruleByID[rule.ID] = index
		plan.rulesByKind[rule.Kind] = append(plan.rulesByKind[rule.Kind], index)
		if runtimeRuleContainsForbidCommand(rule) {
			plan.preCommandRules = append(plan.preCommandRules, index)
		}
		if runtimeRulePreventsWrite(rule) {
			plan.preWriteRules = append(plan.preWriteRules, index)
		}
	}
	pathMatchers, err := compileRuntimePathMatchers(plan.rules)
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile path matcher preparation failed", Cause: err}
	}
	plan.pathMatchers = pathMatchers
	templateMatchers, err := compileRuntimeTemplateMatchers(plan.rules)
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile template matcher preparation failed", Cause: err}
	}
	plan.templateMatchers = templateMatchers
	plan.bindCommandExpectations(repoRoot)
	if len(rulesJSON) == 0 {
		rulesJSON = envelope.Rules
	}
	if len(actionsJSON) == 0 {
		actionsJSON = envelope.Actions
	}
	plan.memoryBytes = estimateRuntimePlanBytes(plan, rulesJSON, actionsJSON)
	return plan, nil
}

const runtimePlanAllocationOverhead = uint64(1024)

// estimateRuntimePlanBytes bounds retained heap conservatively. The typed
// rule/action wire graphs are multiplied to cover decoded values, maps, and
// compiled matchers; explicit backing-array and map overhead is then added.
// This is admission accounting, not a claim about exact allocator behavior.
func estimateRuntimePlanBytes(plan *runtimePlan, rulesJSON, actionsJSON []byte) uint64 {
	if plan == nil {
		return 0
	}
	size := runtimePlanAllocationOverhead + uint64(unsafe.Sizeof(*plan))
	wireBytes := uint64(len(rulesJSON)) + uint64(len(actionsJSON))
	addRuntimePlanBytes(&size, wireBytes*4)
	addRuntimePlanBytes(&size, uint64(len(plan.rules))*uint64(unsafe.Sizeof(policy.Rule{})))
	addRuntimePlanBytes(&size, uint64(len(plan.sources))*uint64(unsafe.Sizeof(runtimeSource{})))
	addRuntimePlanBytes(&size, uint64(len(plan.templateDependencies))*uint64(unsafe.Sizeof(templates.Dependency{})))
	addRuntimePlanBytes(&size, uint64(len(plan.ruleByID)+len(plan.rulesByKind))*128)
	for key, value := range plan.ruleByID {
		addRuntimePlanBytes(&size, uint64(len(key))+uint64(unsafe.Sizeof(value))+32)
	}
	for key, value := range plan.customRuntimeDigests {
		addRuntimePlanBytes(&size, uint64(len(key)+len(value))+32+uint64(unsafe.Sizeof(value)))
	}
	return size
}

func addRuntimePlanBytes(total *uint64, amount uint64) {
	if ^uint64(0)-*total < amount {
		*total = ^uint64(0)
		return
	}
	*total += amount
}

func (plan *runtimePlan) bindCommandExpectations(repoRoot string) {
	plan.commandExpectations = compileCommandExpectationPlan(plan.rules, repoRoot)
	plan.commandExpectationRoot = repoRoot
}

func (plan *runtimePlan) withCommandExpectationRoot(repoRoot string) *runtimePlan {
	if plan == nil || plan.commandExpectationRoot == repoRoot {
		return plan
	}
	rooted := *plan
	rooted.bindCommandExpectations(repoRoot)
	return &rooted
}

func customRuntimeManifestDigests(envelope *runtimeEnvelope) (map[string]string, error) {
	customRuntimeDigests := map[string]string{}
	for _, summary := range envelope.CustomRuntimes {
		if err := customruntime.ValidateSummary(summary); err != nil {
			return nil, &rerrors.LockfileError{Message: "compiled lockfile custom runtime is invalid: " + err.Error()}
		}
		if _, duplicate := customRuntimeDigests[summary.Runtime]; duplicate {
			return nil, &rerrors.LockfileError{Message: "compiled lockfile contains duplicate custom runtime " + summary.Runtime}
		}
		customRuntimeDigests[summary.Runtime] = summary.ManifestDigest
	}
	customSourceNames := map[string]struct{}{}
	for _, source := range envelope.Sources {
		if source.Kind != policy.SourceCustomRuntime {
			continue
		}
		const prefix = ".reconc/runtimes/"
		if !strings.HasPrefix(source.Path, prefix) || !strings.HasSuffix(source.Path, ".json") {
			return nil, &rerrors.LockfileError{Message: "compiled lockfile custom runtime source path is invalid"}
		}
		name := strings.TrimSuffix(strings.TrimPrefix(source.Path, prefix), ".json")
		if strings.Contains(name, "/") {
			return nil, &rerrors.LockfileError{Message: "compiled lockfile custom runtime source path is invalid"}
		}
		customSourceNames["custom:"+name] = struct{}{}
	}
	if len(customSourceNames) != len(customRuntimeDigests) {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile custom runtime summaries do not match manifest sources"}
	}
	for runtimeName := range customSourceNames {
		if _, ok := customRuntimeDigests[runtimeName]; !ok {
			return nil, &rerrors.LockfileError{Message: "compiled lockfile custom runtime summaries do not match manifest sources"}
		}
	}
	return customRuntimeDigests, nil
}

func decodeRuntimeRulesJSON(data []byte) ([]policy.Rule, error) {
	return decodeRuntimeRulesTyped(data, true, 0)
}

func decodeRuntimeRulesTyped(data []byte, validatePresence bool, ruleCount int) ([]policy.Rule, error) {
	var rules []policy.Rule
	// The count is only an allocation hint, never a validation shortcut. Bound
	// speculative capacity by input size and the common 4096-rule workload;
	// larger arrays still decode normally and callers verify the actual count.
	const maxInitialRules = 4096
	if ruleCount > 0 {
		rules = make([]policy.Rule, 0, min(ruleCount, len(data)/2, maxInitialRules))
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if validatePresence {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(&rules); err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile rules are invalid", Cause: err}
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile rules contain trailing JSON"}
	}
	if rules == nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile rules must contain a list"}
	}
	if validatePresence {
		if err := validateRuntimeRuleFieldPresence(data, rules); err != nil {
			return nil, err
		}
	}
	return rules, nil
}

func decodeActionPlanJSON(data []byte) (*action.CompiledPlan, error) {
	if len(data) == 0 || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile must contain an actions object"}
	}
	var plan action.Plan
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile action plan is invalid", Cause: err}
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile action plan contains trailing JSON"}
	}
	compiled, err := action.CompilePlan(plan)
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile action plan is invalid: " + err.Error()}
	}
	return compiled, nil
}

func decodeRuntimeEnvelopeWithParts(payload map[string]interface{}, rulesJSON, actionsJSON []byte) (*runtimeEnvelope, error) {
	if len(rulesJSON) == 0 {
		var err error
		rulesJSON, err = json.Marshal(payload["rules"])
		if err != nil {
			return nil, &rerrors.LockfileError{Message: "encode compiled lockfile rules for typed runtime plan", Cause: err}
		}
	}
	if len(actionsJSON) == 0 {
		var err error
		actionsJSON, err = json.Marshal(payload["actions"])
		if err != nil {
			return nil, &rerrors.LockfileError{Message: "encode compiled lockfile action plan for typed runtime plan", Cause: err}
		}
	}
	// Validate the typed envelope with constant-size placeholders, then attach
	// the already canonical rule and action bytes. This keeps unknown-field and
	// scalar/source validation without re-encoding either large subtree.
	envelopePayload := make(map[string]interface{}, len(payload))
	for key, value := range payload {
		switch key {
		case "rules", "actions":
			continue
		default:
			envelopePayload[key] = value
		}
	}
	envelopePayload["rules"] = json.RawMessage("[]")
	envelopePayload["actions"] = json.RawMessage("{}")
	data, err := json.Marshal(envelopePayload)
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "encode compiled lockfile for typed runtime plan", Cause: err}
	}
	envelope, err := decodeRuntimeEnvelopeJSON(data)
	if err != nil {
		return nil, err
	}
	envelope.Rules = rulesJSON
	envelope.Actions = actionsJSON
	return envelope, nil
}

func decodeRuntimeEnvelopeJSON(data []byte) (*runtimeEnvelope, error) {
	var envelope runtimeEnvelope
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&envelope); err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile typed envelope is invalid", Cause: err}
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile typed envelope contains trailing JSON"}
	}
	if envelope.CompilerVersion == "" || !envelope.DefaultMode.Valid() || envelope.Rules == nil || envelope.Actions == nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile typed envelope is incomplete"}
	}
	if err := templates.ValidateDependencies(envelope.TemplateDependencies); err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled template dependencies are invalid", Cause: err}
	}
	precedence := policy.SourcePrecedence()
	if len(envelope.SourcePrecedence) != len(precedence) {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile source_precedence is invalid"}
	}
	for index := range precedence {
		if envelope.SourcePrecedence[index] != precedence[index] {
			return nil, &rerrors.LockfileError{Message: "compiled lockfile source_precedence is invalid"}
		}
	}
	return &envelope, nil
}

func validateRuntimeRuleFieldPresence(data []byte, rules []policy.Rule) error {
	layouts, err := scanRuntimeRuleLayouts(data)
	if err != nil || len(layouts) != len(rules) {
		return &rerrors.LockfileError{Message: "compiled lockfile rule field layout is invalid", Cause: err}
	}
	for index, layout := range layouts {
		allowed := runtimeFieldSet(
			"source_path", "source_block_id",
			"scope_paths", "scope_id",
		)
		if rules[index].RecipeContract != "" {
			runtimeAddFields(allowed, "recipe_contract")
		}
		for _, field := range parser.RuleKindFields(rules[index].Kind) {
			// template is an authoring-only field and is consumed before a
			// rule reaches the compiled lockfile.
			if field != "template" {
				runtimeAddFields(allowed, field)
			}
		}
		if err := rejectRuntimeFields(layout.fields, allowed, fmt.Sprintf("rules[%d]", index)); err != nil {
			return err
		}
		if _, present := layout.fields["checks"]; present {
			if err := validateRuntimeCheckFieldPresence(layout.checks, rules[index].Checks, index); err != nil {
				return err
			}
		}
		if _, present := layout.fields["assurance"]; present {
			if err := validateRuntimeAssuranceFieldPresence(layout.assurance, rules[index].Assurance, index); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateRuntimeCheckFieldPresence(layouts []map[string]struct{}, checks []policy.Check, ruleIndex int) error {
	if len(layouts) != len(checks) {
		return &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile rules[%d].checks field layout is invalid", ruleIndex)}
	}
	for index, layout := range layouts {
		allowed := runtimeFieldSet("kind", "optional")
		switch checks[index].Kind {
		case policy.KindRequireFreshFile:
			runtimeAddFields(allowed, "path", "max_age_hours")
		case policy.KindRequireEvidence:
			runtimeAddFields(allowed, "file", "must_exist", "must_contain", "must_not_contain", "max_line_count")
		case policy.KindRequireClaim:
			runtimeAddFields(allowed, "claims")
		case policy.KindRequireCommand, policy.KindRequireCommandSuccess, policy.KindForbidCommand:
			runtimeAddFields(allowed, "commands", "command_match")
		case policy.KindDenyWrite:
			runtimeAddFields(allowed, "paths")
		case policy.KindRequireScript:
			runtimeAddFields(allowed, "script", "args", "timeout_sec", "cache_inputs")
		}
		if err := rejectRuntimeFields(layout, allowed, fmt.Sprintf("rules[%d].checks[%d]", ruleIndex, index)); err != nil {
			return err
		}
	}
	return nil
}

func validateRuntimeAssuranceFieldPresence(layouts []map[string]struct{}, gates []policy.AssuranceGate, ruleIndex int) error {
	if len(layouts) != len(gates) {
		return &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile rules[%d].assurance field layout is invalid", ruleIndex)}
	}
	for index, layout := range layouts {
		allowed := runtimeFieldSet("id", "type", "applicable_if")
		switch gates[index].Type {
		case policy.AssuranceRepositoryLayout:
			runtimeAddFields(allowed, "allowed_root_entries", "required_root_entries", "forbidden_root_entries", "reserved_dirs", "allow_hidden_entries")
		case policy.AssuranceGeneratedReference, policy.AssuranceLiveVerification:
			runtimeAddFields(allowed, "commands", "command_policy")
		case policy.AssuranceLanguageBoundary:
			runtimeAddFields(allowed, "scan_paths", "exclude_paths", "exemptions", "allowed_extensions")
		case policy.AssuranceDependencyPins:
			runtimeAddFields(allowed, "manifest_paths", "dependency_sections", "allowed_version_prefixes")
		case policy.AssurancePackageScripts:
			runtimeAddFields(allowed, "manifest_paths", "manifest_markers", "exclude_paths", "package_manager", "commands")
		case policy.AssuranceNetworkBoundary, policy.AssuranceProcessBoundary:
			runtimeAddFields(allowed, "scan_paths", "exclude_paths", "exemptions", "site_patterns", "guard_markers", "marker_window_lines")
		case policy.AssuranceSubstantiveProof:
			runtimeAddFields(allowed, "proof_file", "min_samples", "max_age_hours")
		case policy.AssuranceGoConcurrency, policy.AssuranceGoFormat, policy.AssuranceSourceHygiene:
			runtimeAddFields(allowed, "scan_paths", "exclude_paths", "exemptions")
		}
		if err := rejectRuntimeFields(layout, allowed, fmt.Sprintf("rules[%d].assurance[%d]", ruleIndex, index)); err != nil {
			return err
		}
	}
	return nil
}

type runtimeRuleLayout struct {
	fields    map[string]struct{}
	checks    []map[string]struct{}
	assurance []map[string]struct{}
}

func scanRuntimeRuleLayouts(data []byte) ([]runtimeRuleLayout, error) {
	decoder := jsontext.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.ReadToken()
	if err != nil || opening.Kind() != jsontext.KindBeginArray {
		return nil, fmt.Errorf("rules must contain a JSON array")
	}
	layouts := make([]runtimeRuleLayout, 0)
	for decoder.PeekKind() != jsontext.KindEndArray {
		layout, err := scanRuntimeRuleLayout(decoder)
		if err != nil {
			return nil, err
		}
		layouts = append(layouts, layout)
	}
	closing, err := decoder.ReadToken()
	if err != nil || closing.Kind() != jsontext.KindEndArray {
		return nil, fmt.Errorf("rules array is not closed")
	}
	if _, err := decoder.ReadToken(); err != io.EOF {
		return nil, fmt.Errorf("rules contain trailing JSON")
	}
	return layouts, nil
}

func scanRuntimeRuleLayout(decoder *jsontext.Decoder) (runtimeRuleLayout, error) {
	opening, err := decoder.ReadToken()
	if err != nil || opening.Kind() != jsontext.KindBeginObject {
		return runtimeRuleLayout{}, fmt.Errorf("rule must contain a JSON object")
	}
	layout := runtimeRuleLayout{fields: make(map[string]struct{})}
	for decoder.PeekKind() != jsontext.KindEndObject {
		nameToken, err := decoder.ReadToken()
		if err != nil || nameToken.Kind() != jsontext.KindString {
			return runtimeRuleLayout{}, fmt.Errorf("rule field name must be a string")
		}
		name := nameToken.String()
		layout.fields[name] = struct{}{}
		switch name {
		case "checks":
			layout.checks, err = scanRuntimeObjectArray(decoder, "checks")
		case "assurance":
			layout.assurance, err = scanRuntimeObjectArray(decoder, "assurance")
		default:
			err = decoder.SkipValue()
		}
		if err != nil {
			return runtimeRuleLayout{}, err
		}
	}
	closing, err := decoder.ReadToken()
	if err != nil || closing.Kind() != jsontext.KindEndObject {
		return runtimeRuleLayout{}, fmt.Errorf("rule object is not closed")
	}
	return layout, nil
}

func scanRuntimeObjectArray(decoder *jsontext.Decoder, field string) ([]map[string]struct{}, error) {
	opening, err := decoder.ReadToken()
	if err != nil || opening.Kind() != jsontext.KindBeginArray {
		return nil, fmt.Errorf("%s must contain a JSON array", field)
	}
	layouts := make([]map[string]struct{}, 0)
	for decoder.PeekKind() != jsontext.KindEndArray {
		opening, err := decoder.ReadToken()
		if err != nil || opening.Kind() != jsontext.KindBeginObject {
			return nil, fmt.Errorf("%s entry must contain a JSON object", field)
		}
		fields := make(map[string]struct{})
		for decoder.PeekKind() != jsontext.KindEndObject {
			nameToken, err := decoder.ReadToken()
			if err != nil || nameToken.Kind() != jsontext.KindString {
				return nil, fmt.Errorf("%s field name must be a string", field)
			}
			fields[nameToken.String()] = struct{}{}
			if err := decoder.SkipValue(); err != nil {
				return nil, err
			}
		}
		if _, err := decoder.ReadToken(); err != nil {
			return nil, err
		}
		layouts = append(layouts, fields)
	}
	if _, err := decoder.ReadToken(); err != nil {
		return nil, err
	}
	return layouts, nil
}

func rejectRuntimeFields(fields map[string]struct{}, allowed map[string]struct{}, context string) error {
	unknown := make([]string, 0)
	for field := range fields {
		if _, ok := allowed[field]; !ok {
			unknown = append(unknown, field)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	return &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile %s contains unknown field(s) invalid for its kind: %s", context, strings.Join(unknown, ", "))}
}

func runtimeFieldSet(fields ...string) map[string]struct{} {
	out := make(map[string]struct{}, len(fields))
	runtimeAddFields(out, fields...)
	return out
}

func runtimeAddFields(set map[string]struct{}, fields ...string) {
	for _, field := range fields {
		set[field] = struct{}{}
	}
}

func validateRuntimeRule(rule *policy.Rule) error {
	if rule.ID == "" || strings.TrimSpace(rule.ID) != rule.ID {
		return fmt.Errorf("id must be a non-empty string without surrounding whitespace")
	}
	if !rule.Kind.Valid() {
		return fmt.Errorf("unsupported kind %q", rule.Kind)
	}
	if rule.Mode != "" && !rule.Mode.Valid() {
		return fmt.Errorf("unsupported mode %q", rule.Mode)
	}
	if strings.TrimSpace(rule.Message) == "" {
		return fmt.Errorf("message must be non-empty")
	}
	if !rule.CommandMatch.Valid() {
		return fmt.Errorf("unsupported command_match %q", rule.CommandMatch)
	}
	if !rule.Cover.Valid() {
		return fmt.Errorf("unsupported cover %q", rule.Cover)
	}
	if rule.Challenge != nil {
		if err := rule.Challenge.Validate(); err != nil {
			return fmt.Errorf("challenge: %w", err)
		}
	}
	if rule.RecipeContract != "" && rule.Kind != policy.KindRequireScript {
		return fmt.Errorf("recipe_contract is invalid for kind %s", rule.Kind)
	}
	if rule.CommandMatch != "" && rule.Kind != policy.KindRequireCommand && rule.Kind != policy.KindRequireCommandSuccess && rule.Kind != policy.KindForbidCommand {
		return fmt.Errorf("command_match is invalid for kind %s", rule.Kind)
	}
	for _, field := range runtimeRuleFieldValues(rule) {
		if !field.present {
			continue
		}
		if field.name != "scope_paths" && field.name != "scope_id" && field.name != "recipe_contract" && !parser.RuleKindFieldAllowed(rule.Kind, field.name) {
			return fmt.Errorf("field %q is invalid for kind %s", field.name, rule.Kind)
		}
	}
	stringLists := []struct {
		name   string
		values []string
	}{
		{"paths", rule.Paths},
		{"exclude_paths", rule.ExcludePaths},
		{"before_paths", rule.BeforePaths},
		{"when_paths", rule.WhenPaths},
		{"test_paths", rule.TestPaths},
		{"commands", rule.Commands},
		{"claims", rule.Claims},
		{"args", rule.Args},
		{"scope_paths", rule.ScopePaths},
	}
	for _, field := range stringLists {
		if err := validateRuntimeStrings(field.name, field.values); err != nil {
			return err
		}
	}
	if rule.ScopeID != "" && len(rule.ScopePaths) == 0 {
		return fmt.Errorf("scope_id requires non-empty scope_paths")
	}
	patterns := append(append(append(append([]string{}, rule.Paths...), rule.ExcludePaths...), rule.BeforePaths...), rule.WhenPaths...)
	for _, pattern := range append(append(patterns, rule.TestPaths...), rule.ScopePaths...) {
		if _, err := templates.Variables(pattern); err != nil {
			return fmt.Errorf("invalid template syntax in path pattern %q: %w", pattern, err)
		}
		if _, err := MatchPath(pattern, "runtime-plan-validation"); err != nil {
			return fmt.Errorf("invalid path pattern %q: %w", pattern, err)
		}
	}
	if err := validateRuntimeRuleShape(rule); err != nil {
		return err
	}
	for index, required := range rule.RequiredFiles {
		if !runtimePlanRepoRelativePath(required.Path) {
			return fmt.Errorf("required_files[%d].path must be a safe repo-relative path", index)
		}
		if required.MaxAgeHours < 0 {
			return fmt.Errorf("required_files[%d].max_age_hours must be non-negative", index)
		}
	}
	for index, evidence := range rule.Evidence {
		if err := validateRuntimeEvidence(evidence.File, evidence.MustExist, evidence.MustContain, evidence.MustNotContain, evidence.MaxLineCount); err != nil {
			return fmt.Errorf("evidence[%d]: %w", index, err)
		}
	}
	for index := range rule.Checks {
		if err := validateRuntimeCheck(&rule.Checks[index]); err != nil {
			return fmt.Errorf("checks[%d]: %w", index, err)
		}
	}
	seenGates := make(map[string]struct{}, len(rule.Assurance))
	for index := range rule.Assurance {
		gate := &rule.Assurance[index]
		if gate.ID == "" || strings.TrimSpace(gate.ID) != gate.ID || !gate.Type.Valid() {
			return fmt.Errorf("assurance[%d] has invalid id or type", index)
		}
		if _, duplicate := seenGates[gate.ID]; duplicate {
			return fmt.Errorf("assurance[%d] duplicates gate id %q", index, gate.ID)
		}
		seenGates[gate.ID] = struct{}{}
		if err := parser.ValidateCompiledAssuranceGate(*gate); err != nil {
			return fmt.Errorf("assurance[%d]: %w", index, err)
		}
	}
	return nil
}

func runtimeRuleFieldValues(rule *policy.Rule) []struct {
	name    string
	present bool
} {
	return []struct {
		name    string
		present bool
	}{
		{"paths", len(rule.Paths) > 0},
		{"exclude_paths", len(rule.ExcludePaths) > 0},
		{"before_paths", len(rule.BeforePaths) > 0},
		{"when_paths", len(rule.WhenPaths) > 0},
		{"commands", len(rule.Commands) > 0},
		{"claims", len(rule.Claims) > 0},
		{"command_match", rule.CommandMatch != ""},
		{"challenge", rule.Challenge != nil},
		{"test_paths", len(rule.TestPaths) > 0},
		{"cover", rule.Cover != ""},
		{"required_files", len(rule.RequiredFiles) > 0},
		{"evidence", len(rule.Evidence) > 0},
		{"checks", len(rule.Checks) > 0},
		{"script", rule.Script != ""},
		{"args", len(rule.Args) > 0},
		{"timeout_sec", rule.TimeoutSec != 0},
		{"kill_timeout_sec", rule.KillTimeoutSec != 0},
		{"cache_inputs", len(rule.CacheInputs) > 0},
		{"recipe_contract", rule.RecipeContract != ""},
		{"assurance", len(rule.Assurance) > 0},
		{"scope_paths", len(rule.ScopePaths) > 0},
		{"scope_id", rule.ScopeID != ""},
	}
}

func validateRuntimeRuleShape(rule *policy.Rule) error {
	require := func(field string, values []string) error {
		if len(values) == 0 {
			return fmt.Errorf("kind %s requires non-empty %s", rule.Kind, field)
		}
		return nil
	}
	if rule.Kind != policy.KindRequireAssurance && len(rule.Assurance) > 0 {
		return fmt.Errorf("assurance is only valid for kind require_assurance")
	}
	switch rule.Kind {
	case policy.KindDenyWrite:
		return require("paths", rule.Paths)
	case policy.KindRequireRead:
		if err := require("paths", rule.Paths); err != nil {
			return err
		}
		return require("before_paths", rule.BeforePaths)
	case policy.KindRequireCommand, policy.KindRequireCommandSuccess:
		if err := require("when_paths", rule.WhenPaths); err != nil {
			return err
		}
		return require("commands", rule.Commands)
	case policy.KindForbidCommand:
		return require("commands", rule.Commands)
	case policy.KindCoupleChange:
		if err := require("paths", rule.Paths); err != nil {
			return err
		}
		return require("when_paths", rule.WhenPaths)
	case policy.KindRequireClaim:
		if err := require("when_paths", rule.WhenPaths); err != nil {
			return err
		}
		return require("claims", rule.Claims)
	case policy.KindRequireFreshFile:
		if len(rule.RequiredFiles) == 0 {
			return fmt.Errorf("kind require_fresh_file requires required_files")
		}
		return require("when_paths", rule.WhenPaths)
	case policy.KindRequireEvidence:
		if len(rule.Evidence) == 0 {
			return fmt.Errorf("kind require_evidence requires evidence")
		}
		return require("when_paths", rule.WhenPaths)
	case policy.KindRequireScript:
		if !rule.RecipeContract.Valid() {
			return fmt.Errorf("unsupported recipe contract %q", rule.RecipeContract)
		}
		if rule.RecipeContract != "" {
			if err := templates.ValidateRecipeInvocation(rule.RecipeContract, rule.Args, "compiled rule "+rule.ID); err != nil {
				return err
			}
		}
		if !runtimePlanRepoRelativePath(rule.Script) {
			return fmt.Errorf("script must be a safe repo-relative path")
		}
		if rule.TimeoutSec < 0 || rule.KillTimeoutSec < 0 {
			return fmt.Errorf("script timeouts must be non-negative")
		}
		if err := validateRuntimePlanCacheInputs(rule.CacheInputs); err != nil {
			return err
		}
		return require("when_paths", rule.WhenPaths)
	case policy.KindAllOf, policy.KindAnyOf, policy.KindNot:
		if len(rule.Checks) == 0 {
			return fmt.Errorf("kind %s requires checks", rule.Kind)
		}
		if rule.Kind == policy.KindNot && len(rule.Checks) != 1 {
			return fmt.Errorf("kind not requires exactly one check")
		}
		if err := policy.ValidateCompositeWritePhase(rule.Kind, rule.Checks); err != nil {
			return err
		}
		if err := policy.ValidateCompositeCommandPhase(rule.Kind, rule.Checks); err != nil {
			return err
		}
		return require("when_paths", rule.WhenPaths)
	case policy.KindRequireAssurance:
		if len(rule.Assurance) == 0 {
			return fmt.Errorf("kind require_assurance requires assurance")
		}
		if len(rule.Paths) > 0 || len(rule.BeforePaths) > 0 || len(rule.Commands) > 0 || len(rule.Claims) > 0 || len(rule.RequiredFiles) > 0 || len(rule.Evidence) > 0 || rule.Script != "" || len(rule.Args) > 0 || rule.TimeoutSec != 0 || rule.KillTimeoutSec != 0 || len(rule.CacheInputs) > 0 || len(rule.Checks) > 0 {
			return fmt.Errorf("kind require_assurance contains fields that are invalid for this kind")
		}
		return require("when_paths", rule.WhenPaths)
	}
	return nil
}

func validateRuntimeCheck(check *policy.Check) error {
	if !check.Kind.Valid() || check.Kind.IsComposite() || check.Kind == policy.KindRequireAssurance || check.Kind == policy.KindCoupleChange || check.Kind == policy.KindRequireRead {
		return fmt.Errorf("unsupported composite check kind %q", check.Kind)
	}
	if !check.CommandMatch.Valid() {
		return fmt.Errorf("unsupported command_match %q", check.CommandMatch)
	}
	if check.CommandMatch != "" && check.Kind != policy.KindRequireCommand && check.Kind != policy.KindRequireCommandSuccess && check.Kind != policy.KindForbidCommand {
		return fmt.Errorf("command_match is invalid for kind %s", check.Kind)
	}
	stringLists := []struct {
		name   string
		values []string
	}{
		{"paths", check.Paths},
		{"commands", check.Commands},
		{"claims", check.Claims},
		{"args", check.Args},
	}
	for _, field := range stringLists {
		if err := validateRuntimeStrings(field.name, field.values); err != nil {
			return err
		}
	}
	for _, pattern := range check.Paths {
		if _, err := MatchPath(pattern, "runtime-plan-validation"); err != nil {
			return fmt.Errorf("invalid path pattern %q: %w", pattern, err)
		}
	}
	switch check.Kind {
	case policy.KindRequireFreshFile:
		if !runtimePlanRepoRelativePath(check.Path) {
			return fmt.Errorf("path must be a safe repo-relative path")
		}
		if check.MaxAgeHours < 0 {
			return fmt.Errorf("max_age_hours must be non-negative")
		}
	case policy.KindRequireEvidence:
		return validateRuntimeEvidence(check.File, check.MustExist, check.MustContain, check.MustNotContain, check.MaxLineCount)
	case policy.KindRequireClaim:
		if len(check.Claims) == 0 {
			return fmt.Errorf("require_claim requires claims")
		}
	case policy.KindRequireCommand, policy.KindRequireCommandSuccess, policy.KindForbidCommand:
		if len(check.Commands) == 0 {
			return fmt.Errorf("command check requires commands")
		}
	case policy.KindDenyWrite:
		if len(check.Paths) == 0 {
			return fmt.Errorf("deny_write requires paths")
		}
	case policy.KindRequireScript:
		if !runtimePlanRepoRelativePath(check.Script) {
			return fmt.Errorf("script must be a safe repo-relative path")
		}
		if check.TimeoutSec < 0 {
			return fmt.Errorf("timeout_sec must be non-negative")
		}
		if err := validateRuntimePlanCacheInputs(check.CacheInputs); err != nil {
			return err
		}
	}
	return nil
}

func validateRuntimeEvidence(file string, mustExist bool, mustContain []string, mustNotContain string, maxLineCount int) error {
	if !runtimePlanRepoRelativePath(file) {
		return fmt.Errorf("file must be a safe repo-relative path")
	}
	if err := validateRuntimeStrings("must_contain", mustContain); err != nil {
		return err
	}
	if mustNotContain != "" && strings.TrimSpace(mustNotContain) == "" {
		return fmt.Errorf("must_not_contain must be non-empty when present")
	}
	if maxLineCount < 0 {
		return fmt.Errorf("max_line_count must be non-negative")
	}
	if !mustExist && len(mustContain) == 0 && mustNotContain == "" && maxLineCount == 0 {
		return fmt.Errorf("must specify at least one evidence assertion")
	}
	return nil
}

func validateRuntimeStrings(field string, values []string) error {
	for index, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s[%d] must be non-empty", field, index)
		}
	}
	return nil
}

// validateRuntimePlanCacheInputs re-checks the declared script inputs against
// the shape Stop report reuse can bind, so a hand-edited lockfile cannot smuggle
// a glob or an escaping path past the compiler.
func validateRuntimePlanCacheInputs(inputs []string) error {
	seen := make(map[string]struct{}, len(inputs))
	for _, input := range inputs {
		if !runtimePlanRepoRelativePath(input) || strings.ContainsAny(input, "*?[]{}") {
			return fmt.Errorf("cache_inputs must name literal repo-relative files")
		}
		if _, duplicate := seen[input]; duplicate {
			return fmt.Errorf("cache_inputs lists %s more than once", input)
		}
		seen[input] = struct{}{}
	}
	return nil
}

func runtimePlanRepoRelativePath(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || pathidentity.Rooted(value) || strings.Contains(value, ":") {
		return false
	}
	return !pathidentity.EscapesLexically(value)
}

func runtimeRuleContainsForbidCommand(rule *policy.Rule) bool {
	if rule.Kind == policy.KindForbidCommand {
		return true
	}
	if !rule.Kind.IsComposite() {
		return false
	}
	for _, check := range rule.Checks {
		if check.Kind == policy.KindForbidCommand {
			return true
		}
	}
	return false
}
