package mcpgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/actionapproval"
	"reconc.dev/reconc/internal/actioninspect"
	"reconc.dev/reconc/internal/actionledger"
	"reconc.dev/reconc/internal/actionstate"
	"reconc.dev/reconc/internal/pathidentity"
)

const (
	gatewayProtocolCurrent               = "2026-07-28"
	gatewayProtocolLegacy                = "2025-11-25"
	repositoryManagedAuthorityDiagnostic = "reconc mcp gateway: repository-managed policy authority enabled; repository policy may be modified and refreshed by repository authority"
)

var supportedGatewayProtocols = []string{gatewayProtocolCurrent, gatewayProtocolLegacy}

func gatewayProtocolSupported(version string) bool {
	return version == gatewayProtocolCurrent || version == gatewayProtocolLegacy
}

type Gateway struct {
	config Config

	ctx    context.Context
	cancel context.CancelFunc

	lease    *actionstate.IdentityKeyLease
	state    *actionstate.Store
	storage  actionstate.PrivateProjectStorage
	ledger   *actionledger.Store
	registry actionapproval.LoadedApprovalRegistry

	boundContext actionstate.BoundContext
	server       actionstate.ObservedServer
	// serverObserver re-observes server before every dispatch.
	serverObserver actionstate.ServerObserver
	bindings       []actionstate.EnvironmentBinding
	snapshot       PolicySnapshot
	inspections    *actioninspect.EngineFactory

	requestContextOnce   sync.Once
	requestContextValues []action.RawContextValue
	requestContextErr    error

	process      *ownedProcess
	downstream   Downstream
	upstreamMu   sync.Mutex
	upstream     *mcp.Server
	sessionMu    sync.RWMutex
	session      *mcp.ServerSession
	upstreamWire *upstreamObserver

	toolsMu       sync.RWMutex
	published     *publishedToolGeneration
	notifyCatalog func() error
	refreshMu     sync.Mutex
	transitionMu  sync.Mutex
	lifecycleMu   sync.Mutex
	diagnosticMu  sync.Mutex
	closing       bool
	fatalErr      error

	pendingMu sync.Mutex
	pending   map[string]pendingApproval
	// pendingCleanup owns approvals that durable expiry has terminalized but
	// whose ledger transition still needs a retry. They continue to count
	// against the gateway's bounded pending capacity until cleanup succeeds.
	pendingCleanup map[string]*pendingApprovalCleanup
	// pendingShutdownCleanup owns approvals detached during shutdown whose
	// durable finalization or ledger terminalization still needs a retry.
	// They remain bound to the gateway's identity-key lease until complete.
	pendingShutdownCleanup map[string]*pendingApprovalCleanup

	semaphore          chan struct{}
	refreshRequests    chan struct{}
	refreshWorkerDone  chan struct{}
	expiryWorkerDone   chan struct{}
	fatalErrors        chan error
	closeOnce          sync.Once
	closeRetryMu       sync.Mutex
	closeErr           error
	pendingShutdownErr error
}

type publishedToolGeneration struct {
	contracts  map[string]ToolContract
	tools      []*mcp.Tool
	generation uint64
	cache      *action.DecisionCache
}

type pendingApproval struct {
	phase                 action.Phase
	callID                string
	requestState          string
	approvalRequest       actionapproval.Request
	originalRPCID         json.RawMessage
	originalParams        json.RawMessage
	canonicalArguments    json.RawMessage
	contract              ToolContract
	generation            uint64
	snapshot              PolicySnapshot
	preRequest            action.Request
	evaluation            action.EvaluationInput
	decision              action.EvaluationResult
	downstreamDecision    action.EvaluationResult
	reservation           *actionstate.Reservation
	budget                action.BudgetSnapshot
	issuanceVersion       string
	ledger                *callLedger
	approvalReserved      bool
	postApprovalReserved  bool
	postApprovalCommitted bool
	resultIsError         bool
	actualResultBytes     uint64
	upstreamProtocol      string
	downstreamProtocol    string
	rawResult             json.RawMessage
	repositoryPaths       []RepositoryPathBinding
}

type pendingApprovalCleanup struct {
	pending                  pendingApproval
	result                   actionstate.ApprovalConsumeResult
	reason                   action.ReasonCode
	finalized                bool
	denialCapacityExhausted  bool
	approvalRecorded         bool
	reservationSettled       bool
	reservationIndeterminate bool
	budgetRecorded           bool
	deliveryRecorded         bool
}

func (p *pendingApprovalCleanup) release() {
	if p == nil {
		return
	}
	p.pending.release()
	*p = pendingApprovalCleanup{}
}

func (p *pendingApproval) releaseWireBuffers() {
	if p == nil {
		return
	}
	clear(p.originalRPCID)
	clear(p.originalParams)
	clear(p.canonicalArguments)
	clear(p.rawResult)
	p.originalRPCID = nil
	p.originalParams = nil
	p.canonicalArguments = nil
	p.rawResult = nil
}

func (p *pendingApproval) release() {
	if p == nil {
		return
	}
	clear(p.originalRPCID)
	clear(p.originalParams)
	clear(p.canonicalArguments)
	clear(p.rawResult)
	*p = pendingApproval{}
}

func Run(ctx context.Context, config Config) (resultErr error) {
	gateway, err := startGateway(ctx, config)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, gateway.Close()) }()
	return gateway.serve()
}

func startGateway(parent context.Context, config Config) (*Gateway, error) {
	if parent == nil {
		return nil, fmt.Errorf("gateway context is required")
	}
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	config.CallTimeout = effectiveCallTimeout(config.CallTimeout)
	config.Arguments = append([]string(nil), config.Arguments...)
	config.CredentialLabels = append([]string(nil), config.CredentialLabels...)
	config.InheritedEnvNames = append([]string(nil), config.InheritedEnvNames...)
	startupCtx, startupCancel := context.WithTimeout(parent, StartupTimeout)
	defer startupCancel()
	snapshot, err := config.PolicyLoader.Load(startupCtx, config.Repository)
	if err != nil {
		return nil, fmt.Errorf("load current action policy: %w", err)
	}
	if err := validatePolicySnapshot(snapshot); err != nil {
		return nil, err
	}
	if err := config.PolicyAuthority.VerifyLockDigest(snapshot.LockDigest); err != nil {
		return nil, fmt.Errorf("verify policy authority: %w", err)
	}
	inspections, err := actioninspect.NewEngineFactory()
	if err != nil {
		return nil, fmt.Errorf("compile action inspection detectors: %w", err)
	}
	home, err := actionstate.ResolveHome(config.ReconcHome)
	if err != nil {
		return nil, err
	}
	lease, err := actionstate.AcquireIdentityKey(startupCtx, home)
	if err != nil {
		return nil, fmt.Errorf("acquire action identity key: %w", err)
	}
	gatewayCtx, cancel := context.WithCancel(parent)
	gateway := &Gateway{
		config: config, ctx: gatewayCtx, cancel: cancel, lease: lease,
		snapshot: snapshot, inspections: inspections,
		pending: make(map[string]pendingApproval), pendingCleanup: make(map[string]*pendingApprovalCleanup),
		pendingShutdownCleanup: make(map[string]*pendingApprovalCleanup),
		semaphore:              make(chan struct{}, MaxConcurrentCalls),
		refreshRequests:        make(chan struct{}, 1), fatalErrors: make(chan error, 1),
	}
	fail := func(cause error) (*Gateway, error) {
		return nil, errors.Join(cause, gateway.Close())
	}
	resolvedRepository, repositoryIdentity, err := actionstate.ObserveRepository(lease.Key, snapshot.Repository)
	if err != nil {
		return fail(err)
	}
	if resolvedRepository != snapshot.Repository {
		return fail(fmt.Errorf("policy repository identity is not canonical"))
	}
	contextInput := actionstate.OperatorContext{
		Principal: config.Principal, Role: config.Role, Environment: config.Environment,
		Credentials: credentialBindings(config.CredentialLabels), ServerLabel: config.ServerLabel,
		RunID: config.RunID, SessionID: config.SessionID,
	}
	gateway.boundContext, err = contextInput.Bind(lease.Key)
	if err != nil {
		return fail(fmt.Errorf("bind operator context: %w", err))
	}
	workingDirectory := config.ServerWorkingDir
	if workingDirectory == "" {
		workingDirectory = snapshot.Repository
	}
	bindings, environment, err := selectedEnvironment(config.InheritedEnvNames)
	if err != nil {
		return fail(err)
	}
	initialServer, err := actionstate.ObserveServer(
		lease.Key, config.Command, config.Arguments, workingDirectory, bindings,
	)
	if err != nil {
		return fail(fmt.Errorf("observe downstream server: %w", err))
	}
	gateway.server, err = actionstate.ObserveServer(
		lease.Key, initialServer.ExecutablePath, config.Arguments, workingDirectory, bindings,
	)
	if err != nil {
		return fail(fmt.Errorf("bind resolved downstream server: %w", err))
	}
	if err := gateway.server.Validate(lease.Key); err != nil {
		return fail(err)
	}
	gateway.bindings = append([]actionstate.EnvironmentBinding(nil), bindings...)
	gateway.state, err = actionstate.OpenStore(actionstate.StoreOptions{
		Home: home, Repository: snapshot.Repository, KeyLease: lease, Clock: config.clock,
	})
	if err != nil {
		return fail(fmt.Errorf("open action state: %w", err))
	}
	gateway.storage, err = gateway.state.PrivateProjectStorage()
	if err != nil {
		return fail(err)
	}
	if repositoryIdentity != gateway.storage.RepositoryIdentity() {
		return fail(fmt.Errorf("action state repository identity drifted"))
	}
	gateway.ledger, err = actionledger.OpenStore(gateway.storage)
	if err != nil {
		return fail(fmt.Errorf("open action ledger: %w", err))
	}
	if config.ApprovalAuthorities != "" {
		gateway.registry, err = actionapproval.LoadApprovalAuthorityRegistry(
			config.ApprovalAuthorities, snapshot.Repository,
		)
		if err != nil {
			return fail(fmt.Errorf("load approval authorities: %w", err))
		}
	}
	if err := validateApprovalConfiguration(
		snapshot.Plan,
		gateway.registry,
		config.ApprovalPolicyID,
	); err != nil {
		return fail(err)
	}
	if _, err := gateway.state.ReconcileExpiredApprovals(startupCtx); err != nil {
		if !actionstate.DenialCountCapacityExhausted(err) {
			return fail(fmt.Errorf("reconcile expired approvals: %w", err))
		}
		gateway.diagnostic(
			"expired approval reconciliation persisted with " + string(action.ReasonBudgetExhausted),
		)
	}
	_, err = gateway.inspectionEngine(snapshot.Plan)
	if err != nil {
		return fail(fmt.Errorf("prepare action inspection: %w", err))
	}
	gateway.process, err = startOwnedProcess(gateway.server, config.Arguments, environment)
	if err != nil {
		return fail(err)
	}
	resampled, err := actionstate.ObserveServer(
		lease.Key, gateway.server.ExecutablePath, config.Arguments,
		gateway.server.WorkingDirectory, bindings,
	)
	if err != nil || !reflect.DeepEqual(resampled, gateway.server) {
		return fail(fmt.Errorf("downstream server identity changed during launch"))
	}
	gateway.downstream, err = defaultDownstreamFactory(
		startupCtx, gateway.process, config.Version, gateway.toolListChanged,
	)
	if err != nil {
		return fail(err)
	}
	if !gatewayProtocolSupported(gateway.downstream.ProtocolVersion()) {
		return fail(fmt.Errorf("downstream MCP protocol is unsupported"))
	}
	if err := gateway.refreshTools(startupCtx); err != nil {
		return fail(err)
	}
	if config.PolicyAuthority.Mode == action.AuthorityRepositoryManaged {
		gateway.diagnostic(repositoryManagedAuthorityDiagnostic)
	}
	gateway.refreshWorkerDone = make(chan struct{})
	gateway.expiryWorkerDone = make(chan struct{})
	go gateway.runToolRefreshes()
	go gateway.runApprovalExpiry()
	return gateway, nil
}

func (g *Gateway) inspectionEngine(plan *action.CompiledPlan) (*actioninspect.Engine, error) {
	if g == nil || g.inspections == nil || g.lease == nil {
		return nil, fmt.Errorf("gateway inspection engine is unavailable")
	}
	return g.inspections.NewEngine(plan, g.lease.Key)
}

func validateApprovalConfiguration(
	plan *action.CompiledPlan,
	registry actionapproval.LoadedApprovalRegistry,
	policyID string,
) error {
	if plan == nil {
		return fmt.Errorf("approval policy plan is unavailable")
	}
	if policyID != "" && !registry.HasPolicy(policyID) {
		return fmt.Errorf("configured approval authority policy is absent from the operator registry")
	}
	if planRequiresApproval(plan) && policyID == "" {
		return fmt.Errorf("action policy can require approval but no operator approval authority is configured")
	}
	return nil
}

func planRequiresApproval(compiled *action.CompiledPlan) bool {
	plan := compiled.Plan()
	if plan.Defaults.DeclaredTool == action.DecisionRequireApproval {
		return true
	}
	for _, rule := range plan.Rules {
		if rule.Decision == action.DecisionRequireApproval ||
			rule.OnIndeterminate == action.DecisionRequireApproval {
			return true
		}
	}
	for _, detector := range plan.Detectors {
		if detector.PreCallDecision == action.DecisionRequireApproval {
			return true
		}
	}
	return false
}

func validateConfig(config Config) error {
	if config.Repository == "" || config.ServerLabel == "" || config.Command == "" ||
		config.Version == "" || config.Input == nil || config.Output == nil ||
		config.Diagnostics == nil || config.PolicyLoader == nil {
		return fmt.Errorf("gateway repository, server, command, version, streams, and policy loader are required")
	}
	if err := config.PolicyAuthority.Validate(); err != nil {
		return err
	}
	if config.Principal == "" {
		return fmt.Errorf("gateway principal is required")
	}
	if config.CallTimeout != 0 &&
		(config.CallTimeout < time.Millisecond || config.CallTimeout > MaximumCallTimeout) {
		return fmt.Errorf("gateway timeout must be between 1ms and %s", MaximumCallTimeout)
	}
	if (config.ApprovalAuthorities == "") != (config.ApprovalPolicyID == "") {
		return fmt.Errorf("approval authorities and approval policy must be configured together")
	}
	return nil
}

func effectiveCallTimeout(timeout time.Duration) time.Duration {
	if timeout == 0 {
		return DefaultCallTimeout
	}
	return timeout
}

func validatePolicySnapshot(snapshot PolicySnapshot) error {
	if snapshot.Repository == "" || snapshot.Evaluator == nil || snapshot.Plan == nil ||
		len(snapshot.SourceDigest) != 64 || len(snapshot.LockDigest) != 64 {
		return fmt.Errorf("action policy snapshot is incomplete")
	}
	resolved, err := pathidentity.ResolveExisting(snapshot.Repository)
	if err != nil || resolved != snapshot.Repository {
		return fmt.Errorf("action policy repository is not a canonical existing path")
	}
	evaluator, err := action.NewEvaluator(snapshot.Plan)
	if err != nil || evaluator.PlanIdentity() != snapshot.Evaluator.PlanIdentity() {
		return fmt.Errorf("action policy evaluator and plan identities disagree")
	}
	for _, digest := range []string{snapshot.SourceDigest, snapshot.LockDigest} {
		for _, character := range digest {
			if character < '0' || character > '9' && character < 'a' || character > 'f' {
				return fmt.Errorf("action policy digest is not lowercase SHA-256")
			}
		}
	}
	return nil
}

func selectedEnvironment(names []string) ([]actionstate.EnvironmentBinding, []string, error) {
	bindings := make([]actionstate.EnvironmentBinding, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		key := name
		if runtime.GOOS == "windows" {
			key = strings.ToLower(name)
		}
		if name == "" {
			return nil, nil, fmt.Errorf("inherited environment name is empty")
		}
		if _, duplicate := seen[key]; duplicate {
			return nil, nil, fmt.Errorf("inherited environment name %q is duplicated", name)
		}
		seen[key] = struct{}{}
		value, exists := os.LookupEnv(name)
		if !exists {
			return nil, nil, fmt.Errorf("selected inherited environment name %q is unavailable", name)
		}
		bindings = append(bindings, actionstate.EnvironmentBinding{Name: name, Value: value})
	}
	sort.Slice(bindings, func(i, j int) bool {
		left, right := bindings[i].Name, bindings[j].Name
		if runtime.GOOS == "windows" {
			left, right = strings.ToLower(left), strings.ToLower(right)
		}
		return left < right
	})
	environment := make([]string, len(bindings))
	for index, binding := range bindings {
		environment[index] = binding.Name + "=" + binding.Value
	}
	return bindings, environment, nil
}

func credentialBindings(labels []string) []actionstate.CredentialBinding {
	bindings := make([]actionstate.CredentialBinding, len(labels))
	for index, label := range labels {
		bindings[index] = actionstate.CredentialBinding{Label: label}
	}
	return bindings
}

func (g *Gateway) discoverTools(ctx context.Context) ([]ToolContract, error) {
	discoveryCtx, cancel := context.WithTimeout(ctx, ToolDiscoveryTimeout)
	defer cancel()
	validator, err := newCatalogValidator()
	if err != nil {
		return nil, wrapBoundaryError("validate downstream tool catalog", err)
	}
	seenCursors := make(map[string]struct{})
	cursor := ""
	for pageNumber := 0; pageNumber < MaxToolPages; pageNumber++ {
		pageCtx, pageCancel := context.WithTimeout(discoveryCtx, ToolPageTimeout)
		page, err := g.downstream.ListTools(pageCtx, cursor)
		pageCancel()
		if err != nil {
			return nil, fmt.Errorf("discover downstream tools: %w", err)
		}
		if err := validator.addPage(discoveryCtx, page); err != nil {
			return nil, wrapBoundaryError("validate downstream tool catalog", err)
		}
		if page.NextCursor == "" {
			contracts, err := validator.finish()
			if err != nil {
				return nil, wrapBoundaryError("validate downstream tool catalog", err)
			}
			return contracts, nil
		}
		if _, duplicate := seenCursors[page.NextCursor]; duplicate {
			return nil, fmt.Errorf("downstream tool pagination cursor repeated")
		}
		seenCursors[page.NextCursor] = struct{}{}
		cursor = page.NextCursor
	}
	return nil, fmt.Errorf("downstream tool discovery exceeds %d pages", MaxToolPages)
}

func (g *Gateway) refreshTools(ctx context.Context) error {
	g.refreshMu.Lock()
	defer g.refreshMu.Unlock()
	contracts, err := g.discoverTools(ctx)
	if err != nil {
		return err
	}
	tools := toolMap(contracts)
	if g.publishedContractsEqual(tools) {
		// A new generation would expire in-flight calls, pending approvals,
		// and progress streams although no tool contract changed.
		return nil
	}
	catalogTools, err := sdkToolsFromContracts(contracts)
	if err != nil {
		return wrapBoundaryError("prepare validated downstream tool catalog", err)
	}
	sort.Slice(catalogTools, func(i, j int) bool { return catalogTools[i].Name < catalogTools[j].Name })
	if err := g.notifyUpstreamToolListChanged(); err != nil {
		return wrapBoundaryError("prepare downstream tool catalog notification", err)
	}
	g.publishToolGeneration(tools, catalogTools)
	return nil
}

func (g *Gateway) publishedContractsEqual(contracts map[string]ToolContract) bool {
	g.toolsMu.RLock()
	defer g.toolsMu.RUnlock()
	if g.published == nil || len(g.published.contracts) != len(contracts) {
		return false
	}
	for name, contract := range contracts {
		published, ok := g.published.contracts[name]
		if !ok || published.ContractDigest != contract.ContractDigest {
			return false
		}
	}
	return true
}

func (g *Gateway) publishToolGeneration(contracts map[string]ToolContract, tools []*mcp.Tool) {
	g.toolsMu.Lock()
	defer g.toolsMu.Unlock()
	generation := uint64(1)
	if g.published != nil {
		generation = g.published.generation + 1
	}
	g.published = &publishedToolGeneration{
		contracts: contracts, tools: tools, generation: generation,
		cache: action.NewDecisionCache(),
	}
}

func (g *Gateway) toolListChanged(context.Context) {
	select {
	case g.refreshRequests <- struct{}{}:
	default:
	}
}

func (g *Gateway) runToolRefreshes() {
	defer close(g.refreshWorkerDone)
	for {
		select {
		case <-g.ctx.Done():
			return
		case <-g.refreshRequests:
			refreshCtx, cancel := context.WithTimeout(g.ctx, ToolDiscoveryTimeout)
			err := g.refreshTools(refreshCtx)
			cancel()
			if err != nil {
				fatalErr := fmt.Errorf("refresh downstream tool catalog: %w", err)
				g.recordFatalError(fatalErr)
				select {
				case g.fatalErrors <- fatalErr:
				default:
				}
				return
			}
		}
	}
}

func (g *Gateway) runApprovalExpiry() {
	defer close(g.expiryWorkerDone)
	ticker := time.NewTicker(ApprovalExpirySweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-g.ctx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(g.ctx, ApprovalExpirySweepInterval)
			err := g.reconcileExpiredApprovals(ctx)
			cancel()
			if err != nil {
				g.diagnostic("approval expiry cleanup failed: " + err.Error())
			}
		}
	}
}

func (g *Gateway) pendingSweepNeeded() bool {
	if g == nil {
		return false
	}
	g.pendingMu.Lock()
	defer g.pendingMu.Unlock()
	return len(g.pending) > 0 || len(g.pendingCleanup) > 0 || len(g.pendingShutdownCleanup) > 0
}

// reconcileExpiredApprovals first reconciles the durable approval contract and
// then claims matching in-memory approvals for ledger cleanup. Durable state
// is never considered released merely because the gateway map was changed.
func (g *Gateway) reconcileExpiredApprovals(ctx context.Context) error {
	if g == nil || g.state == nil {
		return fmt.Errorf("approval expiry reconciliation is unavailable")
	}
	terminalCtx, cancel := terminalContext(ctx)
	defer cancel()
	g.transitionMu.Lock()
	defer g.transitionMu.Unlock()

	cleanupErr := g.retryPendingCleanupLocked(terminalCtx)
	reconciled, reconcileErr := g.state.ReconcileExpiredApprovals(terminalCtx)
	g.claimExpiredPending(reconciled.Expired)
	cleanupErr = errors.Join(cleanupErr, g.retryPendingCleanupLocked(terminalCtx))
	return errors.Join(reconcileErr, cleanupErr)
}

func (g *Gateway) claimExpiredPending(expired []actionstate.ApprovalConsumeResult) {
	if len(expired) == 0 {
		return
	}
	byRequestID := make(map[string]actionstate.ApprovalConsumeResult, len(expired))
	for _, result := range expired {
		if result.Evidence.RequestID != "" {
			byRequestID[result.Evidence.RequestID] = result
		}
	}
	if len(byRequestID) == 0 {
		return
	}
	g.pendingMu.Lock()
	defer g.pendingMu.Unlock()
	if g.pendingCleanup == nil {
		g.pendingCleanup = make(map[string]*pendingApprovalCleanup)
	}
	for requestState, pending := range g.pending {
		result, expired := byRequestID[pending.approvalRequest.RequestID]
		if !expired {
			continue
		}
		delete(g.pending, requestState)
		g.pendingCleanup[requestState] = &pendingApprovalCleanup{
			pending: pending, result: result, reason: action.ReasonApprovalExpired, finalized: true,
		}
	}
}

func (g *Gateway) retryPendingCleanupLocked(ctx context.Context) error {
	g.pendingMu.Lock()
	items := make([]struct {
		state string
		item  *pendingApprovalCleanup
	}, 0, len(g.pendingCleanup))
	for state, item := range g.pendingCleanup {
		items = append(items, struct {
			state string
			item  *pendingApprovalCleanup
		}{state: state, item: item})
	}
	g.pendingMu.Unlock()
	sort.Slice(items, func(i, j int) bool {
		left, right := items[i].item.pending, items[j].item.pending
		if left.callID != right.callID {
			return left.callID < right.callID
		}
		if left.phase != right.phase {
			return left.phase < right.phase
		}
		return items[i].state < items[j].state
	})
	var resultErr error
	for _, entry := range items {
		if err := g.finishExpiredApproval(ctx, entry.item); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf(
				"retry expired approval call %q phase %q: %w",
				entry.item.pending.callID, entry.item.pending.phase, err,
			))
			continue
		}
		g.pendingMu.Lock()
		if current, exists := g.pendingCleanup[entry.state]; exists && current == entry.item {
			delete(g.pendingCleanup, entry.state)
		}
		g.pendingMu.Unlock()
		entry.item.release()
	}
	return resultErr
}

func (g *Gateway) finishExpiredApproval(
	ctx context.Context,
	cleanup *pendingApprovalCleanup,
) error {
	if cleanup != nil && cleanup.reason == "" {
		cleanup.reason = action.ReasonApprovalExpired
	}
	return g.finishTerminalizedApproval(ctx, cleanup)
}

func (g *Gateway) finishTerminalizedApproval(
	ctx context.Context,
	cleanup *pendingApprovalCleanup,
) error {
	if cleanup == nil {
		return fmt.Errorf("terminalized approval cleanup is unavailable")
	}
	cleanup.reason = approvalLedgerReason(cleanup.result.Status)
	call := callFromPending(cleanup.pending)
	call.stateVersion = cleanup.result.StateVersion
	if call.ledger == nil {
		return fmt.Errorf("terminalized approval ledger is unavailable")
	}
	if !cleanup.approvalRecorded {
		if err := call.ledger.approval(ctx, call.decision, cleanup.result.Evidence); err != nil {
			return err
		}
		cleanup.approvalRecorded = true
	}
	if cleanup.pending.phase == action.PhasePostResult {
		return g.finishTerminalizedPostApproval(ctx, call, cleanup)
	}
	if cleanup.pending.reservation == nil || cleanup.budgetRecorded {
		return nil
	}
	if err := call.ledger.budget(
		ctx, blockDecision(call.decision, cleanup.reason),
		actionledger.BudgetDenied, call.budget, cleanup.result.StateVersion, 0,
		cleanup.pending.approvalReserved, false,
		cleanup.result.DenialAccounting,
	); err != nil {
		return err
	}
	cleanup.budgetRecorded = true
	return nil
}

func (g *Gateway) finishTerminalizedPostApproval(
	ctx context.Context,
	call *gatewayCall,
	cleanup *pendingApprovalCleanup,
) error {
	decision := postApprovalBlockedDecision(call.decision, cleanup.reason)
	if call.reservation != nil && !cleanup.reservationSettled {
		outcome := actionstate.OutcomeSucceeded
		if call.resultIsError {
			outcome = actionstate.OutcomeFailed
		}
		version, err := g.state.Settle(
			ctx, call.reservation.Identity, call.stateVersion, outcome, call.actualResultBytes,
		)
		if err != nil && version == "" {
			version, err = g.state.Settle(
				ctx, call.reservation.Identity, actionstate.CurrentStateTransition, outcome, call.actualResultBytes,
			)
		}
		if err != nil && version != "" {
			// Settle can durably mark an oversized result indeterminate while
			// still returning the committed state version. Preserve that outcome
			// and finish its ledger transition instead of retrying forever.
			call.stateVersion = version
			cleanup.result.StateVersion = version
			cleanup.reservationSettled = true
			cleanup.reservationIndeterminate = true
			err = nil
		}
		if err != nil {
			return err
		}
		if version == "" {
			return fmt.Errorf("expired post-result settlement returned no state version")
		}
		call.stateVersion = version
		cleanup.result.StateVersion = version
		cleanup.reservationSettled = true
	}
	if call.reservation != nil && !cleanup.budgetRecorded {
		budgetKind := actionledger.BudgetSettled
		budgetDecision := call.downstreamDecision
		actualResultBytes := call.actualResultBytes
		approvalReserved := cleanup.pending.postApprovalReserved
		approvalCommitted := cleanup.pending.postApprovalCommitted
		if cleanup.reservationIndeterminate {
			budgetKind = actionledger.BudgetIndeterminate
			budgetDecision = postFailureDecision(call, action.ReasonReservationIndeterminate)
			actualResultBytes = 0
			approvalReserved = false
			approvalCommitted = false
		}
		if err := call.ledger.budget(
			ctx, budgetDecision, budgetKind, call.budget, call.stateVersion,
			actualResultBytes, approvalReserved, approvalCommitted,
			nil,
		); err != nil {
			return err
		}
		// A held settlement is recorded together with the delivery below. When
		// that fails, the next attempt states it again.
		cleanup.budgetRecorded = !call.ledger.holds()
	}
	if cleanup.deliveryRecorded {
		return nil
	}
	response := safeGatewayResult(
		"withheld", cleanup.reason,
		"Reconc withheld the downstream tool result.", call.callID,
		"succeeded", "withheld",
	)
	body, err := json.Marshal(response)
	if err != nil {
		return err
	}
	if err := call.ledger.delivery(
		ctx, decision, actionledger.DeliveryWithheld, uint64(len(body)), 0,
	); err != nil {
		return err
	}
	cleanup.budgetRecorded, cleanup.deliveryRecorded = true, true
	return nil
}

func (g *Gateway) finishShutdownApproval(
	ctx context.Context,
	cleanup *pendingApprovalCleanup,
) error {
	if cleanup == nil {
		return fmt.Errorf("shutdown approval cleanup is unavailable")
	}
	if cleanup.reason == "" {
		cleanup.reason = action.ReasonShutdown
	}
	if !cleanup.finalized {
		if g.state == nil {
			return fmt.Errorf("shutdown approval state is unavailable")
		}
		outcome, err := g.state.FinalizeApproval(ctx, actionstate.ApprovalFinalizeRequest{
			RequestState:         cleanup.pending.requestState,
			ExpectedStateVersion: cleanup.pending.issuanceVersion,
			Status:               actionapproval.StatusCancelled,
		})
		if !retainShutdownFinalization(cleanup, outcome) {
			if err != nil {
				return err
			}
			return fmt.Errorf("shutdown approval finalization did not persist a terminal result")
		}
	}
	if err := g.finishTerminalizedApproval(ctx, cleanup); err != nil {
		return err
	}
	if cleanup.denialCapacityExhausted {
		g.diagnostic(
			"approval shutdown persisted a terminal result with " +
				string(action.ReasonBudgetExhausted),
		)
	}
	return nil
}

func retainShutdownFinalization(
	cleanup *pendingApprovalCleanup,
	outcome actionstate.ApprovalFinalizeOutcome,
) bool {
	result, ok := outcome.TerminalResult()
	if !ok || cleanup == nil {
		return false
	}
	cleanup.result = result
	cleanup.finalized = true
	cleanup.denialCapacityExhausted = outcome.DenialCapacityExhausted
	return true
}

func (g *Gateway) tool(name string) (ToolContract, uint64, bool) {
	g.toolsMu.RLock()
	defer g.toolsMu.RUnlock()
	if g.published == nil {
		return ToolContract{}, 0, false
	}
	contract, ok := g.published.contracts[name]
	if ok {
		contract.Canonical = append(json.RawMessage(nil), contract.Canonical...)
	}
	return contract, g.published.generation, ok
}

func (g *Gateway) generationCurrent(generation uint64, contract ToolContract) bool {
	g.toolsMu.RLock()
	defer g.toolsMu.RUnlock()
	if g.published == nil {
		return false
	}
	current, ok := g.published.contracts[contract.Name]
	return ok && g.published.generation == generation && current.ContractDigest == contract.ContractDigest
}

func (g *Gateway) freshSnapshot(ctx context.Context) (PolicySnapshot, error) {
	resampleCtx, cancel := context.WithTimeout(ctx, ResampleTimeout)
	defer cancel()
	snapshot, err := g.config.PolicyLoader.Load(resampleCtx, g.snapshot.Repository)
	if err != nil {
		return PolicySnapshot{}, err
	}
	if err := validatePolicySnapshot(snapshot); err != nil {
		return PolicySnapshot{}, err
	}
	if snapshot.Repository != g.snapshot.Repository {
		return PolicySnapshot{}, fmt.Errorf("policy repository identity drifted")
	}
	if err := g.config.PolicyAuthority.VerifyLockDigest(snapshot.LockDigest); err != nil {
		return PolicySnapshot{}, &action.RequestError{Code: action.ReasonLockMismatch, Message: err.Error()}
	}
	if g.config.PolicyAuthority.Mode == action.AuthorityOperatorPinned &&
		(snapshot.SourceDigest != g.snapshot.SourceDigest ||
			snapshot.Evaluator.PlanIdentity() != g.snapshot.Evaluator.PlanIdentity()) {
		return PolicySnapshot{}, fmt.Errorf("operator-pinned policy source changed")
	}
	return snapshot, nil
}

func terminalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx != nil && ctx.Err() == nil {
		deadline, bounded := ctx.Deadline()
		if !bounded || time.Until(deadline) >= CancellationGrace {
			return ctx, func() {}
		}
	}
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, CancellationGrace)
}

func (g *Gateway) callContext(requestCtx context.Context) (context.Context, context.CancelFunc) {
	if requestCtx == nil {
		requestCtx = context.Background()
	}
	timeout := time.Duration(0)
	if g != nil {
		timeout = g.config.CallTimeout
	}
	return g.boundedContext(requestCtx, effectiveCallTimeout(timeout))
}

// boundedContext ends with the request, the gateway, or timeout.
func (g *Gateway) boundedContext(requestCtx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	callCtx, cancel := context.WithTimeout(requestCtx, timeout)
	if g == nil || g.ctx == nil {
		return callCtx, cancel
	}
	if g.ctx.Err() != nil {
		cancel()
		return callCtx, cancel
	}
	stopGatewayCancellation := context.AfterFunc(g.ctx, cancel)
	return callCtx, func() {
		stopGatewayCancellation()
		cancel()
	}
}

func (g *Gateway) Close() error {
	if g == nil {
		return nil
	}
	initialClose := false
	g.closeOnce.Do(func() {
		initialClose = true
		// Mark the child before cancellation or transport closure can make it exit.
		if g.process != nil {
			g.process.expectShutdown()
		}
		g.lifecycleMu.Lock()
		g.closing = true
		g.lifecycleMu.Unlock()
		if g.cancel != nil {
			g.cancel()
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
		defer cancel()
		if g.expiryWorkerDone != nil {
			select {
			case <-g.expiryWorkerDone:
			case <-shutdownCtx.Done():
				g.closeErr = errors.Join(g.closeErr, fmt.Errorf("approval expiry worker did not terminate"))
			}
		}
		// Both sessions wait for their running calls. A peer that no longer
		// reads can block such a call in a write, which only the end of the
		// owned process releases.
		sessionCtx, sessionCancel := context.WithTimeout(shutdownCtx, CancellationGrace)
		if session := g.upstreamSession(); session != nil {
			g.closeErr = errors.Join(g.closeErr, closeWithin(sessionCtx, "upstream", session.Close))
		}
		if g.downstream != nil {
			g.closeErr = errors.Join(g.closeErr, closeWithin(sessionCtx, "downstream", g.downstream.Close))
		}
		sessionCancel()
		if g.process != nil {
			g.closeErr = errors.Join(g.closeErr, g.process.Close())
		}
		pendingErr := g.shutdownPending(shutdownCtx)
		drainErr := g.waitForCalls(shutdownCtx)
		g.closeRetryMu.Lock()
		g.pendingShutdownErr = pendingErr
		g.closeErr = errors.Join(g.closeErr, drainErr)
		g.closeRetryMu.Unlock()
		if g.refreshWorkerDone != nil {
			select {
			case <-g.refreshWorkerDone:
			case <-shutdownCtx.Done():
				g.closeErr = errors.Join(g.closeErr, fmt.Errorf("tool refresh worker did not terminate"))
			}
		}
		g.closeErr = errors.Join(g.closeErr, g.fatalError())
		g.closeRetryMu.Lock()
		if !g.pendingCleanupNeededLocked() && g.lease != nil {
			g.closeErr = errors.Join(g.closeErr, g.lease.Close())
		}
		g.closeRetryMu.Unlock()
	})
	if !initialClose {
		retryCtx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
		retryErr := g.shutdownPending(retryCtx)
		cancel()
		g.closeRetryMu.Lock()
		g.pendingShutdownErr = retryErr
		if !g.pendingCleanupNeededLocked() && g.lease != nil {
			g.closeErr = errors.Join(g.closeErr, g.lease.Close())
		}
		result := errors.Join(g.closeErr, g.pendingShutdownErr)
		g.closeRetryMu.Unlock()
		return result
	}
	g.closeRetryMu.Lock()
	defer g.closeRetryMu.Unlock()
	return errors.Join(g.closeErr, g.pendingShutdownErr)
}

func (g *Gateway) pendingCleanupNeededLocked() bool {
	g.pendingMu.Lock()
	defer g.pendingMu.Unlock()
	return len(g.pending) > 0 || len(g.pendingCleanup) > 0 || len(g.pendingShutdownCleanup) > 0
}

func (g *Gateway) beginCall() bool {
	g.lifecycleMu.Lock()
	defer g.lifecycleMu.Unlock()
	return !g.closing
}

func (g *Gateway) recordFatalError(err error) {
	g.lifecycleMu.Lock()
	defer g.lifecycleMu.Unlock()
	if g.fatalErr == nil {
		g.fatalErr = err
	}
	g.closing = true
}

func (g *Gateway) fatalError() error {
	g.lifecycleMu.Lock()
	defer g.lifecycleMu.Unlock()
	return g.fatalErr
}

func (g *Gateway) waitForCalls(ctx context.Context) error {
	for index := 0; index < MaxConcurrentCalls; index++ {
		select {
		case g.semaphore <- struct{}{}:
		case <-ctx.Done():
			return fmt.Errorf("gateway calls did not terminate: %w", ctx.Err())
		}
	}
	return nil
}

func (g *Gateway) shutdownPending(ctx context.Context) error {
	g.transitionMu.Lock()
	defer g.transitionMu.Unlock()
	g.pendingMu.Lock()
	if g.pending == nil {
		g.pending = make(map[string]pendingApproval)
	}
	if g.pendingCleanup == nil {
		g.pendingCleanup = make(map[string]*pendingApprovalCleanup)
	}
	if g.pendingShutdownCleanup == nil {
		g.pendingShutdownCleanup = make(map[string]*pendingApprovalCleanup)
	}
	for state, approval := range g.pending {
		approval.releaseWireBuffers()
		g.pendingShutdownCleanup[state] = &pendingApprovalCleanup{
			pending: approval, reason: action.ReasonShutdown,
		}
	}
	g.pending = make(map[string]pendingApproval)
	shutdownCleanup := make([]struct {
		state string
		item  *pendingApprovalCleanup
	}, 0, len(g.pendingShutdownCleanup))
	for state, item := range g.pendingShutdownCleanup {
		shutdownCleanup = append(shutdownCleanup, struct {
			state string
			item  *pendingApprovalCleanup
		}{state: state, item: item})
	}
	cleanup := make([]struct {
		state string
		item  *pendingApprovalCleanup
	}, 0, len(g.pendingCleanup))
	for state, item := range g.pendingCleanup {
		cleanup = append(cleanup, struct {
			state string
			item  *pendingApprovalCleanup
		}{state: state, item: item})
	}
	g.pendingMu.Unlock()
	sort.Slice(shutdownCleanup, func(i, j int) bool {
		left, right := shutdownCleanup[i].item.pending, shutdownCleanup[j].item.pending
		if left.callID != right.callID {
			return left.callID < right.callID
		}
		if left.phase != right.phase {
			return left.phase < right.phase
		}
		return shutdownCleanup[i].state < shutdownCleanup[j].state
	})
	var resultErr error
	for _, entry := range shutdownCleanup {
		if err := g.finishShutdownApproval(ctx, entry.item); err != nil {
			resultErr = errors.Join(resultErr, pendingShutdownError(entry.item.pending, err))
			continue
		}
		g.pendingMu.Lock()
		if current, exists := g.pendingShutdownCleanup[entry.state]; exists && current == entry.item {
			delete(g.pendingShutdownCleanup, entry.state)
		}
		g.pendingMu.Unlock()
		entry.item.release()
	}
	sort.Slice(cleanup, func(i, j int) bool {
		left, right := cleanup[i].item.pending, cleanup[j].item.pending
		if left.callID != right.callID {
			return left.callID < right.callID
		}
		if left.phase != right.phase {
			return left.phase < right.phase
		}
		return cleanup[i].state < cleanup[j].state
	})
	for _, entry := range cleanup {
		if err := g.finishExpiredApproval(ctx, entry.item); err != nil {
			resultErr = errors.Join(resultErr, pendingShutdownError(
				entry.item.pending, err,
			))
			continue
		}
		g.pendingMu.Lock()
		if current, exists := g.pendingCleanup[entry.state]; exists && current == entry.item {
			delete(g.pendingCleanup, entry.state)
		}
		g.pendingMu.Unlock()
		entry.item.release()
	}
	return resultErr
}

func pendingShutdownError(approval pendingApproval, err error) error {
	return fmt.Errorf(
		"finalize pending approval call %q phase %q during shutdown: %w",
		approval.callID,
		approval.phase,
		err,
	)
}

func closeWithin(ctx context.Context, owner string, closeSession func() error) error {
	done := make(chan error, 1)
	go func() { done <- closeSession() }()
	select {
	case err := <-done:
		return closeLifecycleError(err)
	case <-ctx.Done():
		return fmt.Errorf("%s MCP session did not close in time", owner)
	}
}

func closeLifecycleError(err error) error {
	if isNormalLifecycleError(err) || errors.Is(err, os.ErrClosed) || errors.Is(err, io.ErrClosedPipe) {
		return nil
	}
	return err
}

func (g *Gateway) diagnostic(message string) {
	if g == nil || message == "" {
		return
	}
	message = boundedDiagnostic(message)
	if message == "" {
		return
	}
	g.diagnosticMu.Lock()
	defer g.diagnosticMu.Unlock()
	if g.config.Diagnostics == nil {
		return
	}
	_, _ = io.WriteString(g.config.Diagnostics, message+"\n")
}

func boundedDiagnostic(message string) string {
	if len(message) > MaxDiagnosticBytes {
		message = message[:MaxDiagnosticBytes]
	}
	message = strings.ToValidUTF8(message, "")
	message = strings.Map(func(character rune) rune {
		if unicode.IsControl(character) {
			return ' '
		}
		return character
	}, message)
	return strings.Join(strings.Fields(message), " ")
}

func approvalStatus(err error) actionapproval.Status {
	var approvalErr *actionapproval.ApprovalError
	if errors.As(err, &approvalErr) {
		switch approvalErr.Code {
		case action.ReasonApprovalRejected:
			return actionapproval.StatusRejected
		case action.ReasonApprovalExpired:
			return actionapproval.StatusExpired
		case action.ReasonApprovalReplayed:
			return actionapproval.StatusReplayed
		case action.ReasonCancelled:
			return actionapproval.StatusCancelled
		case action.ReasonApprovalInvalid, action.ReasonProtocolError:
			return actionapproval.StatusMalformed
		}
	}
	return actionapproval.StatusUnavailable
}
