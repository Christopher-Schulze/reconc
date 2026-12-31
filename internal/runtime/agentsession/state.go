// Package agentsession is the stateful hook-runtime core used by every
// registered agent adapter. It uses runtime.CheckRepoPolicy as the policy
// backend.
//
// Session state is a small JSON file per session kept under
//
//	$RECONC_HOME/sessions/claude/projects/<hash16(repo)>/sessions/<id>.json
//
// The location is outside the repo so multiple concurrent checkouts
// of the same remote don't clobber each other's state, and so a
// destructive `rm -rf .reconc/` doesn't wipe live-session evidence
// mid-flight.
//
// Security guarantees come from the threat-model documented in
// docs/architecture.md#threat-model-hook-runtime. Key invariants:
//
//   - session_id mismatch across events -> rejected.
//   - repo_root stored in state is canonicalised to the operating-system
//     filesystem identity, so aliases such as macOS /var vs /private/var and
//     Windows 8.3 paths do not reject legitimate events.
//   - state is rewritten atomically via a tmp-then-rename dance so a
//     crash mid-write doesn't produce a half-parsed file.
//   - session mutations are serialized with a per-session file lock and
//     unique temp files so parallel agent tool events cannot race.
package agentsession

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/filelock"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/privatefs"
	"reconc.dev/reconc/internal/retention"
)

// StateRootEnv lets operators pin the session-state directory to a
// specific location. Useful for sandboxes and CI isolation. When
// unset we default to $RECONC_HOME/sessions/claude/.
const StateRootEnv = "RECONC_CLAUDE_STATE_DIR"

const agentSessionLockTimeout = 30 * time.Second

// hookRequest bounds the hook request this process is serving by its host's
// route budget. A process serves one hook request at a time, the one-shot
// CLI its single request and the hook worker its requests in order, so the
// bound is process state; in-process callers without a bound keep the
// per-wait defaults.
var hookRequest atomic.Pointer[hookRequestBound]

type hookRequestBound struct {
	ctx      context.Context
	deadline time.Time
	// projectDirs keeps, for this request only, the state directory of each
	// repository root it asked for. Deriving one confirms the stored spelling
	// of every path component.
	mu          sync.Mutex
	projectDirs map[string]string
}

func (bound *hookRequestBound) projectDir(stateRoot, repoRoot string) string {
	key := stateRoot + "\x00" + repoRoot
	bound.mu.Lock()
	defer bound.mu.Unlock()
	directory, known := bound.projectDirs[key]
	if !known {
		directory = retention.ProjectDir(stateRoot, repoRoot)
		if bound.projectDirs == nil {
			bound.projectDirs = make(map[string]string, 1)
		}
		bound.projectDirs[key] = directory
	}
	return directory
}

// BeginHookRequest bounds the hook request this process serves next by
// deadline: lock and Git waits end at it and the policy evaluation, policy
// scripts included, is cancelled at it. The returned call ends the bound.
func BeginHookRequest(deadline time.Time) (end func()) {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	bound := &hookRequestBound{ctx: ctx, deadline: deadline}
	hookRequest.Store(bound)
	return func() {
		hookRequest.CompareAndSwap(bound, nil)
		cancel()
	}
}

// hookRequestContext is the context of the bounded hook request, if any.
func hookRequestContext() context.Context {
	if bound := hookRequest.Load(); bound != nil {
		return bound.ctx
	}
	return context.Background()
}

// boundedWait shortens one lock or Git wait to the remaining request budget.
func boundedWait(timeout time.Duration) time.Duration {
	bound := hookRequest.Load()
	if bound == nil {
		return timeout
	}
	return max(min(timeout, time.Until(bound.deadline)), time.Millisecond)
}

// hookRequestBudgetElapsed reports whether the bounded request's budget ran
// out. It reads the clock as well: a wait shortened to the deadline ends at
// or after it, possibly before the request context's own timer has fired.
func hookRequestBudgetElapsed() bool {
	bound := hookRequest.Load()
	return bound != nil && (bound.ctx.Err() != nil || !time.Now().Before(bound.deadline))
}

// CommandResult mirrors the evaluator's runtime.CommandResult but we
// keep our own copy in the session state so we can replay / inspect
// them without importing runtime types back into the state file.
type CommandResult struct {
	Command       string `json:"command"`
	Outcome       string `json:"outcome"` // "success" | "failure" | "unfinished"
	EvidenceEpoch uint64 `json:"evidence_epoch,omitempty"`
	ToolUseID     string `json:"tool_use_id,omitempty"`
	ExitCode      *int   `json:"exit_code,omitempty"`
	Error         string `json:"error,omitempty"`
	IsInterrupt   *bool  `json:"is_interrupt,omitempty"`
	// ContentBound marks a result whose repository receipt carries the exact
	// content it ran on. The receipt, not the epoch, proves such a result.
	ContentBound bool `json:"content_bound,omitempty"`
	// Receipt names that receipt. A later run of the command on the same content
	// has the same one.
	Receipt string `json:"receipt,omitempty"`
	// Located marks a Command that Reconc spelled from the repository root. The
	// text the agent ran is in the session's commands.
	Located bool `json:"located,omitempty"`
	// CompletedAtUnixNano orders the result among repository receipts. States
	// of earlier versions have none.
	CompletedAtUnixNano int64 `json:"completed_at_unix_nano,omitempty"`
}

type PendingToolCall struct {
	ToolName          string                 `json:"tool_name"`
	ToolInput         map[string]interface{} `json:"tool_input"`
	ToolUseID         string                 `json:"tool_use_id,omitempty"`
	CreatedAtUnixNano int64                  `json:"created_at_unix_nano,omitempty"`
}

// SessionState is the on-disk shape of one agent session's accumulated
// evidence. Every field is JSON-tagged so adding a new one is strictly
// additive for back-compat.
type SessionState struct {
	RepoRoot  string `json:"repo_root"`
	SessionID string `json:"session_id"`
	Runtime   string `json:"runtime,omitempty"`
	// ParentSession is the session that a child agent with its own identity works for.
	ParentSession string `json:"parent_session,omitempty"`
	// EndedAtUnixNano is when the session ended with work that no Stop judged.
	EndedAtUnixNano int64 `json:"ended_at_unix_nano,omitempty"`
	// StartHead is the commit the session started on, workstate.Unborn without
	// one. It never changes, so work committed during the session stays visible.
	StartHead     string            `json:"start_head,omitempty"`
	ReadPaths     []string          `json:"read_paths"`
	WritePaths    []string          `json:"write_paths"`
	WriteEpochs   map[string]uint64 `json:"write_epochs,omitempty"`
	EvidenceEpoch uint64            `json:"evidence_epoch,omitempty"`
	// VerifiedEpoch is the evidence epoch of the last Stop that passed. Later
	// writes stay with the next session after a resume, clear, or fork.
	VerifiedEpoch  uint64          `json:"verified_epoch,omitempty"`
	Commands       []string        `json:"commands"`
	Claims         []string        `json:"claims"`
	CommandResults []CommandResult `json:"command_results"`
	// A lazy execution binding ends with this state. It is retained across a
	// resume, ordinary writes and evidence rotation, even when the host reuses its ID.
	CommandEvidenceGeneration string `json:"command_evidence_generation,omitempty"`
	// CommandResultBytes caches the JSON-encoded byte total of
	// CommandResults so the append budget check is O(1) instead of
	// re-marshaling every stored result. Legacy states load with it zero
	// and backfill through the normalize rebuild.
	CommandResultBytes int64  `json:"command_result_bytes,omitempty"`
	ReportPath         string `json:"report_path"`
	// SavedReportHash identifies the last report Reconc wrote for this session.
	// It proves the file is unchanged; StopPolicyReportHash only says that a
	// later Stop may reuse it.
	SavedReportHash        string `json:"saved_report_hash,omitempty"`
	StopPolicyFingerprint  string `json:"stop_policy_fingerprint,omitempty"`
	StopPolicyEvidenceHash string `json:"stop_policy_evidence_hash,omitempty"`
	StopPolicyReportHash   string `json:"stop_policy_report_hash,omitempty"`
	// StopPolicyExpiresAt is the Unix second after which the cached report no
	// longer describes its inputs because a require_fresh_file age elapses.
	// Zero means the policy has no wall-clock dependence.
	StopPolicyExpiresAt        int64  `json:"stop_policy_expires_at,omitempty"`
	LastStopBlockViolationHash string `json:"last_stop_block_violation_hash,omitempty"`
	// StopBlockKey identifies the last held Stop; StopBlocks counts the held
	// Stops since the last user prompt or clean Stop.
	StopBlockKey string `json:"stop_block_key,omitempty"`
	StopBlocks   int    `json:"stop_blocks,omitempty"`
	// UserPromptSeen reports whether the host sends user prompts.
	UserPromptSeen bool     `json:"user_prompt_seen,omitempty"`
	PromptDigests  []string `json:"prompt_digests,omitempty"`
	// NamedTests are hashes of the names in user prompts, and SparedTests of those that a
	// prompt only names to leave them alone.
	NamedTests  []string `json:"named_tests,omitempty"`
	SparedTests []string `json:"spared_tests,omitempty"`
	// NotesHere are the notes about open tests that concerned this checkout when the turn
	// began, and NotesHead is its HEAD then.
	NotesHere           []string                   `json:"notes_here,omitempty"`
	NotesHead           string                     `json:"notes_head,omitempty"`
	Handoffs            map[string]Handoff         `json:"handoffs,omitempty"`
	PendingToolCalls    map[string]PendingToolCall `json:"pending_tool_calls,omitempty"`
	RetiredToolCallKeys map[string]int64           `json:"retired_tool_call_keys,omitempty"`
	// AntigravityStepHighWater is the highest verified monotonic stepIdx
	// retired for this conversation. A pointer preserves step zero while
	// keeping legacy states without a sequence marker distinguishable.
	AntigravityStepHighWater *uint64 `json:"antigravity_step_high_water,omitempty"`
	// HostArgumentOverwrite names the tool whose arguments another hook
	// rewrote after Reconc checked them; the conversation stays blocked.
	HostArgumentOverwrite      string   `json:"host_argument_overwrite,omitempty"`
	ConsumedApprovalIdentities []string `json:"consumed_approval_identities,omitempty"`
	MaterialEvents             uint64   `json:"material_events,omitempty"`
	LastMaterialSignature      string   `json:"last_material_signature,omitempty"`
	CursorPendingWriteKey      string   `json:"cursor_pending_write_key,omitempty"`
	CursorPendingWriteSource   string   `json:"cursor_pending_write_source,omitempty"`
	GrokSteerAttempts          uint64   `json:"grok_steer_attempts,omitempty"`
	GrokSteerContinuationKey   string   `json:"grok_steer_continuation_key,omitempty"`
	GrokSteerMaterialEvents    uint64   `json:"grok_steer_material_events,omitempty"`
	RepositoryRunEnabledAt     int64    `json:"repository_run_enabled_at,omitempty"`
	RepositoryRunProgressHash  string   `json:"repository_run_progress_hash,omitempty"`
	RepositoryRunNudges        int      `json:"repository_run_nudges,omitempty"`
	RepositoryRunAwaiting      bool     `json:"repository_run_awaiting,omitempty"`
	EvidenceSegmentCount       uint64   `json:"evidence_segment_count,omitempty"`
	EvidenceSegmentBase        uint64   `json:"evidence_segment_base,omitempty"`
	EvidenceSegmentDigest      string   `json:"evidence_segment_digest,omitempty"`
	EvidenceOverflow           bool     `json:"evidence_overflow,omitempty"`
	EvidenceOverflowReason     string   `json:"evidence_overflow_reason,omitempty"`
	EvidenceOverflowLimit      string   `json:"evidence_overflow_limit,omitempty"`
	EvidenceTaintToken         string   `json:"evidence_taint_token,omitempty"`
	UncertifiedTermination     bool     `json:"uncertified_termination,omitempty"`
	// WarningsShown reports that Stop told the person about open warnings.
	WarningsShown bool `json:"warnings_shown,omitempty"`
	// EvidenceGaps names lost tool results until the next passing Stop.
	EvidenceGaps []EvidenceGap `json:"evidence_gaps,omitempty"`
	// ClaimApprovalQuotes keeps, per user-approved claim, the words the agent
	// attests the user approved its latest grant with; every new grant replaces
	// or clears them. It is attestation context for review, never independent
	// approval evidence, and authorizes nothing.
	ClaimApprovalQuotes map[string]string `json:"claim_approval_quotes,omitempty"`
	commandTexts        map[string]string
	// committedPaths are recorded writes a commit contains that no passing Stop
	// has judged. The session scope derives them for one evaluation.
	committedPaths []string
	// gitPaths are changes no host reported. Git names them.
	gitPaths []string
	// origins are other checkouts from which unverified work of the session arrived in
	// commits. Their receipts can prove it here.
	origins []string
	// judgedAt is when a passing Stop judged exactly the present content, or zero.
	judgedAt time.Time
}

type sessionStateSizeError struct {
	actual int
	limit  int
}

func (err *sessionStateSizeError) Error() string {
	return fmt.Sprintf("bounded session state is %d bytes; maximum is %d", err.actual, err.limit)
}

// emptyState builds a fresh, unpopulated state for a (repo, session).
// The ReportPath is set up-front so callers referencing state.ReportPath
// before any check has run still see a valid path (the file may not
// exist yet).
func emptyState(repoRoot, sessionID string) SessionState {
	return SessionState{
		RepoRoot:       repoRoot,
		SessionID:      sessionID,
		ReadPaths:      []string{},
		WritePaths:     []string{},
		WriteEpochs:    map[string]uint64{},
		Commands:       []string{},
		Claims:         []string{},
		CommandResults: []CommandResult{},
		ReportPath:     sessionReportPath(repoRoot, sessionID),
	}
}

// --- path helpers ---------------------------------------------------

// stateRoot returns the base directory where every agent session's
// state lives. Honours RECONC_CLAUDE_STATE_DIR first, then falls back
// to $RECONC_HOME/sessions/claude, then ~/.reconc/sessions/claude.
func stateRoot() string {
	return retention.ResolveStateRoot()
}

func projectDir(repoRoot string) string {
	if bound := hookRequest.Load(); bound != nil {
		return bound.projectDir(stateRoot(), repoRoot)
	}
	return retention.ProjectDir(stateRoot(), repoRoot)
}

// PlanFreshnessPath is where one-shot hook processes persist which policy
// lockfile was validated against which source content, inside the project's
// private state directory.
func PlanFreshnessPath(repoRoot string) string {
	return filepath.Join(projectDir(repoRoot), "plan-freshness.json")
}

func sessionStatePath(repoRoot, sessionID string) string {
	return filepath.Join(projectDir(repoRoot), "sessions", sessionFileKey(sessionID)+".json")
}

func sessionReportPath(repoRoot, sessionID string) string {
	return filepath.Join(projectDir(repoRoot), "reports", sessionFileKey(sessionID)+".json")
}

func activeSessionPath(repoRoot string) string {
	return filepath.Join(projectDir(repoRoot), "active-session.txt")
}

func activeSessionLockPath(repoRoot string) string {
	return filepath.Join(projectDir(repoRoot), "locks", "active-session.lock")
}

func sessionLockPath(repoRoot, sessionID string) string {
	return filepath.Join(projectDir(repoRoot), "locks", sessionFileKey(sessionID)+".lock")
}

func legacySessionStatePath(repoRoot, sessionID string) string {
	return filepath.Join(projectDir(repoRoot), "sessions", sanitiseID(sessionID)+".json")
}

func legacySessionReportPath(repoRoot, sessionID string) string {
	return filepath.Join(projectDir(repoRoot), "reports", sanitiseID(sessionID)+".json")
}

// sanitiseID scrubs a session id to a safe filename. Claude Code sends
// UUIDs so this is almost always a no-op, but we defend against any
// payload that slips path-traversal-like characters through.
func sanitiseID(id string) string {
	id = strings.TrimSpace(id)
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := b.String()
	if out == "" {
		return "unknown"
	}
	return out
}

func sessionFileKey(id string) string {
	return retention.SessionFileID(id)
}

func validateSessionID(sessionID string) error {
	return retention.ValidateSessionID(sessionID)
}

// --- resolve repo root ----------------------------------------------

// ResolvedRepoRoot is a validated operating-system filesystem identity. The
// path is intentionally private so callers outside this package cannot forge a
// resolved root and bypass the existence, directory, or identity checks.
type ResolvedRepoRoot struct {
	path     string
	identity os.FileInfo
}

// Path returns the canonical filesystem path carried by this root handle.
func (root ResolvedRepoRoot) Path() string {
	return root.path
}

// Revalidate proves that the directory entry still names the exact filesystem
// object resolved for this handle. Persistent hook workers call this before
// reuse so repository replacement or alias drift forces a fresh resolution.
func (root ResolvedRepoRoot) Revalidate() error {
	if root.path == "" || root.identity == nil {
		return errors.New("resolved repository root is empty")
	}
	info, err := os.Stat(root.path)
	if err != nil {
		return fmt.Errorf("revalidate repository root: %w", err)
	}
	if !info.IsDir() || !os.SameFile(root.identity, info) {
		return errors.New("repository root filesystem identity changed")
	}
	resolved, err := pathidentity.ResolveExisting(root.path)
	if err != nil {
		return fmt.Errorf("revalidate repository path identity: %w", err)
	}
	if resolved != root.path {
		return errors.New("repository root canonical path changed")
	}
	return nil
}

// ResolveRepoRoot resolves the repo root to its operating-system filesystem
// identity. This follows Unix symlinks and Windows reparse points and expands
// Windows 8.3 aliases. The returned path is stamped into every state file so
// all events compare consistently.
//
// Errors if the path does not exist or is not a directory -- we want
// the hook adapter to fail fast on bogus paths rather than silently
// create state for a nonexistent repo.
func ResolveRepoRoot(repoRoot string) (string, error) {
	root, err := ResolveRepoRootRef(repoRoot)
	if err != nil {
		return "", err
	}
	return root.path, nil
}

// ResolveRepoRootRef validates and canonicalizes a repository root once for a
// complete hook request. Downstream resolved APIs accept this opaque value and
// therefore do not rediscover the same filesystem identity.
func ResolveRepoRootRef(repoRoot string) (ResolvedRepoRoot, error) {
	abs, err := filepath.Abs(repoRoot)
	if err != nil {
		return ResolvedRepoRoot{}, fmt.Errorf("resolve repo path: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return ResolvedRepoRoot{}, fmt.Errorf("repo path does not exist: %s: %w", abs, err)
	}
	if !info.IsDir() {
		return ResolvedRepoRoot{}, fmt.Errorf("repo path is not a directory: %s", abs)
	}
	resolved, err := pathidentity.ResolveExisting(abs)
	if err != nil {
		return ResolvedRepoRoot{}, fmt.Errorf("resolve repo filesystem identity: %w", err)
	}
	identity, err := os.Stat(resolved)
	if err != nil {
		return ResolvedRepoRoot{}, fmt.Errorf("inspect resolved repo filesystem identity: %w", err)
	}
	// Go resolves Windows file IDs lazily inside os.SameFile. Compare the two
	// known-current handles now so the stored identity is frozen before a
	// persistent worker can observe the same lexical path after replacement.
	if !os.SameFile(info, identity) {
		return ResolvedRepoRoot{}, errors.New("resolved repository filesystem identity changed during resolution")
	}
	return ResolvedRepoRoot{path: resolved, identity: identity}, nil
}

// --- load / save -----------------------------------------------------

// LoadSessionState returns the state file for (repo, session_id), or
// an empty state if the file doesn't yet exist. Malformed on-disk
// content is a hard error; we refuse to keep running with a state
// file we can't trust.
func LoadSessionState(repoRoot, sessionID string) (SessionState, error) {
	if err := validateSessionID(sessionID); err != nil {
		return SessionState{}, err
	}
	root, err := ResolveRepoRoot(repoRoot)
	if err != nil {
		return SessionState{}, err
	}
	state, err := loadSessionStateWithLockResolved(root, sessionID)
	if err != nil {
		return SessionState{}, err
	}
	return resolveCommandTexts(state)
}

func loadSessionStateWithLockResolved(root, sessionID string) (SessionState, error) {
	var state SessionState
	err := withSessionLock(root, sessionID, func() error {
		loaded, err := loadSessionStateResolved(root, sessionID)
		state = loaded
		return err
	})
	return state, err
}

func loadSessionStateResolved(root, sessionID string) (SessionState, error) {
	state, _, err := loadSessionStateResolvedPersisted(root, sessionID)
	return state, err
}

// loadSessionStateResolvedPersisted also returns the canonical state file the
// load read, so a caller can tell whether the loaded state is already stored.
func loadSessionStateResolvedPersisted(root, sessionID string) (SessionState, persistedSessionState, error) {
	state, persisted, err := readSessionStateResolvedPersisted(root, sessionID)
	if err != nil {
		return SessionState{}, persistedSessionState{}, err
	}
	if taint, err := loadEvidenceTaint(root); err != nil {
		return SessionState{}, persistedSessionState{}, err
	} else if taint != nil {
		before := evidenceTaintFields(state)
		applyEvidenceTaint(&state, *taint)
		persisted.current = persisted.current && evidenceTaintFields(state) == before
	} else if state.EvidenceOverflow {
		resolved, err := evidenceTaintWasResolved(state)
		if err != nil {
			return SessionState{}, persistedSessionState{}, err
		}
		if resolved {
			persisted.current = false
			state.EvidenceOverflow = false
			state.EvidenceOverflowReason = ""
			state.EvidenceOverflowLimit = ""
			state.EvidenceTaintToken = ""
			return state, persisted, nil
		}
		if err := persistEvidenceTaint(root, state); err != nil {
			return SessionState{}, persistedSessionState{}, err
		}
	}
	return state, persisted, nil
}

// persistedSessionState describes the canonical state file one load read, or
// nothing when the state was absent or came from the legacy location.
type persistedSessionState struct {
	info os.FileInfo
	// current reports that loading changed no stored value: no default,
	// migration, bound, or evidence taint altered what the file holds.
	current bool
}

// holdsLoaded reports whether the canonical file already stores the state its
// load returned with private permissions, so saving that state again would
// change nothing. Windows always republishes, because its private-file
// contract is an ACL, not a mode.
func (persisted persistedSessionState) holdsLoaded() bool {
	return persisted.current && persisted.info != nil && filepath.Separator != '\\' &&
		persisted.info.Mode().Perm() == 0o600
}

// evidenceTaintValues are the state fields an evidence taint sets.
type evidenceTaintValues struct {
	overflow             bool
	reason, limit, token string
}

func evidenceTaintFields(state SessionState) evidenceTaintValues {
	return evidenceTaintValues{
		overflow: state.EvidenceOverflow, reason: state.EvidenceOverflowReason,
		limit: state.EvidenceOverflowLimit, token: state.EvidenceTaintToken,
	}
}

func readSessionStateResolved(root, sessionID string) (SessionState, error) {
	state, _, err := readSessionStateResolvedPersisted(root, sessionID)
	return state, err
}

func readSessionStateResolvedPersisted(root, sessionID string) (SessionState, persistedSessionState, error) {
	if err := validateSessionID(sessionID); err != nil {
		return SessionState{}, persistedSessionState{}, err
	}
	path := sessionStatePath(root, sessionID)
	data, info, err := boundedio.ReadRegularFileSnapshot(path, maxLegacySessionStateBytes)
	loadedLegacyPath := false
	legacyPath := legacySessionStatePath(root, sessionID)
	if os.IsNotExist(err) && legacyPath != path {
		data, _, err = boundedio.ReadRegularFileSnapshot(legacyPath, maxLegacySessionStateBytes)
		if err == nil {
			path = legacyPath
			loadedLegacyPath = true
		}
	}
	if err != nil {
		if os.IsNotExist(err) {
			return emptyState(root, sessionID), persistedSessionState{}, nil
		}
		return SessionState{}, persistedSessionState{}, fmt.Errorf("read session state %s: %w", path, err)
	}
	state, current, err := decodeSessionStateCurrent(data, path, root, sessionID, loadedLegacyPath)
	if err != nil {
		return SessionState{}, persistedSessionState{}, &unusableSessionStateError{path: path, err: err}
	}
	if loadedLegacyPath {
		return state, persistedSessionState{}, nil
	}
	return state, persistedSessionState{info: info, current: current}, nil
}

// unusableSessionStateError marks a state file that exists but cannot be
// decoded as the requested session's state for this repository.
type unusableSessionStateError struct {
	path string
	err  error
}

func (failure *unusableSessionStateError) Error() string { return failure.err.Error() }

func (failure *unusableSessionStateError) Unwrap() error { return failure.err }

// decodeSessionStateCurrent also reports whether every stored value was
// already canonical, so decoding filled, migrated, and bounded nothing.
func decodeSessionStateCurrent(data []byte, path, root, sessionID string, loadedLegacyPath bool) (SessionState, bool, error) {
	var state SessionState
	if err := json.Unmarshal(data, &state); err != nil {
		return SessionState{}, false, fmt.Errorf("session state is not valid JSON: %s: %w", path, err)
	}
	storedSessionID, storedRuntime := state.SessionID, state.Runtime
	storedRoot, storedReport := state.RepoRoot, state.ReportPath
	migrated := false
	// Validate identity and command-result invariants before normalizing the
	// bounded evidence collections below.
	if loadedLegacyPath && state.SessionID == "" {
		return SessionState{}, false, fmt.Errorf("%s: legacy session state has no session_id", path)
	}
	if state.SessionID != "" && state.SessionID != sessionID {
		return SessionState{}, false, fmt.Errorf("%s: session_id %q does not match requested session %q", path, state.SessionID, sessionID)
	}
	state.SessionID = sessionID
	state.Runtime = normalizeRuntimeName(state.Runtime)
	if state.RepoRoot != "" {
		if filepath.Clean(state.RepoRoot) != filepath.Clean(root) {
			resolvedStoredRoot, resolveErr := pathidentity.ResolveExisting(state.RepoRoot)
			if resolveErr != nil || filepath.Clean(resolvedStoredRoot) != filepath.Clean(root) {
				return SessionState{}, false, fmt.Errorf("%s: repo_root %q does not match resolved repository %q", path, state.RepoRoot, root)
			}
		} else if _, resolveErr := os.Stat(state.RepoRoot); resolveErr != nil {
			return SessionState{}, false, fmt.Errorf("%s: repo_root %q does not match resolved repository %q", path, state.RepoRoot, root)
		}
	}
	state.RepoRoot = root
	if len(state.WritePaths) > 0 && state.EvidenceEpoch == 0 && len(state.WriteEpochs) == 0 {
		// Legacy states cannot prove whether recorded commands ran before or
		// after their writes. Put every legacy write one epoch ahead so old
		// command outcomes fail closed until the command is rerun.
		migrated = true
		state.EvidenceEpoch = 1
		state.WriteEpochs = make(map[string]uint64, len(state.WritePaths))
		for _, writePath := range state.WritePaths {
			state.WriteEpochs[writePath] = state.EvidenceEpoch
		}
	}
	for i, cr := range state.CommandResults {
		if strings.TrimSpace(cr.Command) == "" {
			return SessionState{}, false, fmt.Errorf("%s: command_results[%d].command is empty", path, i)
		}
		if !recordedOutcome(cr.Outcome) {
			return SessionState{}, false, fmt.Errorf("%s: command_results[%d].outcome must be success|failure|unfinished", path, i)
		}
	}
	expectedReportPath := sessionReportPath(root, sessionID)
	if state.ReportPath != "" && filepath.Clean(state.ReportPath) != filepath.Clean(expectedReportPath) {
		legacyReportPath := legacySessionReportPath(root, sessionID)
		if !loadedLegacyPath || filepath.Clean(state.ReportPath) != filepath.Clean(legacyReportPath) {
			return SessionState{}, false, fmt.Errorf("%s: report_path %q does not match session report %q", path, state.ReportPath, expectedReportPath)
		}
	}
	state.ReportPath = expectedReportPath
	// The canonical encoding omits these two collections when they are empty.
	if state.WriteEpochs == nil {
		state.WriteEpochs = map[string]uint64{}
	}
	if state.ConsumedApprovalIdentities == nil {
		state.ConsumedApprovalIdentities = []string{}
	}
	if !sessionStateIsNormalized(state) {
		return rebuildNormalizedSessionState(state), false, nil
	}
	current := !migrated && len(data) <= MaxSessionStateBytes && isCompactJSONLine(data) && storedSessionID == state.SessionID && storedRuntime == state.Runtime &&
		storedRoot == state.RepoRoot && storedReport == state.ReportPath
	return state, current, nil
}

// saveSessionStateLocked writes the state file atomically. Tmp-file-then-
// rename so a crash mid-write never leaves an unreadable state.
func saveSessionStateLocked(state SessionState) error {
	_, err := saveSessionStateLockedIfChanged(state)
	return err
}

func saveSessionStateLockedIfChanged(state SessionState) (bool, error) {
	if err := validateSessionID(state.SessionID); err != nil {
		return false, err
	}
	// Deterministic compact marshalling (sorted keys, trailing newline) keeps
	// the bounded publication small while remaining compatible with the JSON
	// readers used for current and legacy session files.
	state = normalizeSessionState(state)
	data, err := marshalNormalizedStateDeterministic(state)
	if err != nil {
		return false, fmt.Errorf("marshal session state: %w", err)
	}
	return writeSessionStateLockedIfChanged(state, data)
}

func writeSessionStateLockedIfChanged(state SessionState, data []byte) (bool, error) {
	path := sessionStatePath(state.RepoRoot, state.SessionID)
	if err := ensurePrivateStateDir(filepath.Dir(path)); err != nil {
		return false, fmt.Errorf("mkdir session dir: %w", err)
	}
	if err := publishCommandTexts(state); err != nil {
		return false, err
	}
	result, err := atomicfile.WritePrivateOrderedIfChanged(path, data, 0o600)
	if err != nil {
		return false, fmt.Errorf("write session state: %w", err)
	}
	return result.Changed, nil
}

func ensurePrivateStateDir(path string) error {
	// A directory that validates as private needs nothing: the repair walk
	// below only creates missing components or narrows exposed modes.
	if err := privatefs.ValidateDirectory(path); err == nil {
		return nil
	}
	// A missing or incomplete project directory must not become observable
	// between filesystem creation and Windows DACL publication. The product-wide
	// retention lock is the existing cross-process authority for this boundary.
	root := filepath.Clean(stateRoot())
	projectRoot := filepath.Join(root, "projects")
	relative, err := filepath.Rel(projectRoot, filepath.Clean(path))
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return repairPrivateStateDir(path)
	}
	return publishPrivateStateDirectory(root, path)
}

// repairPrivateStateDir creates or narrows a private state directory.
var repairPrivateStateDir = privatefs.RepairDirectory

func publishPrivateStateDirectory(root, path string) error {
	return withProjectStatePublicationLock(root, func() error { return repairPrivateStateDir(path) })
}

func withProjectStatePublicationLock(root string, publish func() error) error {
	if err := repairPrivateStateDir(root); err != nil {
		return fmt.Errorf("secure private state root: %w", err)
	}
	lock, err := privatefs.OpenLock(filepath.Join(root, retention.ProjectRootRetentionLockName))
	if err != nil {
		return fmt.Errorf("open project state publication lock: %w", err)
	}
	unlock, err := filelock.LockContext(context.Background(), lock, boundedWait(agentSessionLockTimeout))
	if err != nil {
		return errors.Join(
			fmt.Errorf("lock project state publication: %w", err),
			wrapOperationError("close project state publication lock", lock.Close()),
		)
	}
	publicationErr := publish()
	unlockErr := unlock()
	closeErr := lock.Close()
	return errors.Join(
		publicationErr,
		wrapOperationError("unlock project state publication", unlockErr),
		wrapOperationError("close project state publication lock", closeErr),
	)
}

func withSessionLock(repoRoot, sessionID string, fn func() error) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	return withStateLock(sessionLockPath(repoRoot, sessionID), "session", fn)
}

func withActiveSessionLock(repoRoot string, fn func() error) error {
	return withStateLock(activeSessionLockPath(repoRoot), "active session", fn)
}

func withStateLock(lockPath, subject string, fn func() error) error {
	file, unlock, err := lockStateFile(lockPath, subject)
	if err != nil {
		return err
	}
	fnErr := fn()
	unlockErr := unlock()
	closeErr := file.Close()
	return errors.Join(fnErr, wrapOperationError("unlock "+subject+" state", unlockErr), wrapOperationError("close "+subject+" lock", closeErr))
}

// lockStateFile locks the file that lockPath names while it is held. Retention
// removes an idle lock file under its own lock, so a waiter can receive a file
// that no longer has the name; the next process would lock another one.
func lockStateFile(lockPath, subject string) (*os.File, func() error, error) {
	deadline := time.Now().Add(boundedWait(agentSessionLockTimeout))
	for {
		if err := ensurePrivateStateDir(filepath.Dir(lockPath)); err != nil {
			return nil, nil, fmt.Errorf("mkdir %s lock dir: %w", subject, err)
		}
		file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, nil, fmt.Errorf("open %s lock: %w", subject, err)
		}
		unlock, err := filelock.LockContext(context.Background(), file, max(time.Until(deadline), time.Millisecond))
		if err != nil {
			return nil, nil, errors.Join(fmt.Errorf("lock %s state: %w", subject, err), wrapOperationError("close "+subject+" lock", file.Close()))
		}
		held, heldErr := file.Stat()
		named, namedErr := os.Stat(lockPath)
		if heldErr == nil && namedErr == nil && os.SameFile(held, named) {
			return file, unlock, nil
		}
		if err := errors.Join(heldErr, unlock(), file.Close()); err != nil {
			return nil, nil, fmt.Errorf("release a removed %s lock: %w", subject, err)
		}
		if namedErr != nil && !errors.Is(namedErr, os.ErrNotExist) {
			return nil, nil, fmt.Errorf("inspect %s lock: %w", subject, namedErr)
		}
	}
}

func wrapOperationError(operation string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", operation, err)
}

// MutateSessionState serializes load -> mutate -> save for one session.
// Hook evidence updates must use this path so concurrent tool events
// merge instead of overwriting each other.
func MutateSessionState(repoRoot, sessionID string, mutate func(SessionState) SessionState) (SessionState, error) {
	root, err := ResolveRepoRoot(repoRoot)
	if err != nil {
		return SessionState{}, err
	}
	return mutateSessionStateResolved(root, sessionID, mutate)
}

func mutateSessionStateResolved(root, sessionID string, mutate func(SessionState) SessionState) (SessionState, error) {
	return mutateSessionStateResolvedMode(root, sessionID, mutate, true)
}

// Bound execution results update an existing session without making it active.
// Ordinary hook mutations retain their create-and-activate behavior.
func mutateSessionStateResolvedMode(root, sessionID string, mutate func(SessionState) SessionState, createAndActivate bool) (SessionState, error) {
	var updated SessionState
	err := withSessionLock(root, sessionID, func() error {
		if !createAndActivate {
			if err := requireExistingSessionStateResolved(root, sessionID); err != nil {
				return err
			}
		}
		state, err := loadSessionStateResolved(root, sessionID)
		if err != nil {
			return err
		}
		gaps, gapFiles, err := readEvidenceGaps(root, sessionID)
		if err != nil {
			return err
		}
		if len(gaps) > 0 {
			requested := mutate
			mutate = func(state SessionState) SessionState { return requested(mergeEvidenceGaps(state, gaps)) }
		}
		updated = mutate(cloneSessionState(state))
		if updated.EvidenceOverflow && !state.EvidenceOverflow && evidenceFieldRotatable(updated.EvidenceOverflowReason) && sessionHasEvidence(state) {
			rotated, rotateErr := rotateSessionEvidenceLocked(root, state)
			if rotateErr == nil {
				updated = mutate(cloneSessionState(rotated))
			} else {
				if state.EvidenceSegmentCount >= maxEvidenceSegments {
					updated.EvidenceOverflowLimit = "segment_count"
				} else {
					updated.EvidenceOverflowLimit = "segment_storage"
				}
			}
		}
		updated.RepoRoot = root
		updated.SessionID = sessionID
		if updated.ReportPath == "" {
			updated.ReportPath = sessionReportPath(root, sessionID)
		}
		// Admission is deliberately conservative: exact no-ops skip all
		// collection work, and already-canonical mutations skip the rebuilding
		// normalizer. Arbitrary callbacks still cross the full normalizer before
		// publication, so the persisted boundary retains its existing limits.
		stateChanged := !reflect.DeepEqual(state, updated)
		if stateChanged && !sessionStateIsNormalized(updated) {
			updated = normalizeSessionState(updated)
			stateChanged = !reflect.DeepEqual(state, updated)
		}
		if !stateChanged {
			info, err := os.Stat(sessionStatePath(root, sessionID))
			if errors.Is(err, os.ErrNotExist) {
				stateChanged = true
			} else if err != nil {
				return fmt.Errorf("inspect session state before no-op mutation: %w", err)
			} else if filepath.Separator != '\\' && info.Mode().Perm() != 0o600 {
				stateChanged = true
			}
		}
		if stateChanged {
			data, marshalErr := marshalNormalizedStateDeterministic(updated)
			var sizeErr *sessionStateSizeError
			if errors.As(marshalErr, &sizeErr) && !state.EvidenceOverflow && sessionHasEvidence(state) {
				// The serialized state outgrew its budget. Seal the evidence
				// gathered so far into a segment and replay the mutation on the
				// emptied state before falling back to a taint.
				if rotated, rotateErr := rotateSessionEvidenceLocked(root, state); rotateErr == nil {
					replayed := mutate(cloneSessionState(rotated))
					replayed.RepoRoot = root
					replayed.SessionID = sessionID
					if replayed.ReportPath == "" {
						replayed.ReportPath = sessionReportPath(root, sessionID)
					}
					if !sessionStateIsNormalized(replayed) {
						replayed = normalizeSessionState(replayed)
					}
					if replayedData, replayErr := marshalNormalizedStateDeterministic(replayed); replayErr == nil {
						updated, data, marshalErr = replayed, replayedData, nil
					}
				}
			}
			if marshalErr != nil {
				if !errors.As(marshalErr, &sizeErr) {
					return fmt.Errorf("marshal session state: %w", marshalErr)
				}
				updated = state
				markEvidenceOverflowWithLimit(&updated, "session_state", "byte_budget")
				if err := persistEvidenceTaint(root, updated); err != nil {
					return err
				}
				if createAndActivate {
					return writeActiveSession(root, sessionID)
				}
				return nil
			}
			if _, err := writeSessionStateLockedIfChanged(updated, data); err != nil {
				return err
			}
			if updated.EvidenceSegmentBase != state.EvidenceSegmentBase {
				// The compacted chain is published; the superseded one is
				// inert, so a failed removal is retried by the next compaction.
				_ = reclaimStaleEvidenceSegments(root, updated)
			}
		}
		removeEvidenceGapFiles(gapFiles)
		if updated.EvidenceOverflow {
			if err := persistEvidenceTaint(root, updated); err != nil {
				return err
			}
		}
		if createAndActivate {
			return writeActiveSession(root, sessionID)
		}
		return nil
	})
	if err != nil {
		return SessionState{}, err
	}
	return updated, nil
}

func requireExistingSessionStateResolved(root, sessionID string) error {
	_, err := os.Stat(sessionStatePath(root, sessionID))
	if errors.Is(err, os.ErrNotExist) {
		_, err = os.Stat(legacySessionStatePath(root, sessionID))
	}
	if err != nil {
		return fmt.Errorf("bound session state is unavailable: %w", err)
	}
	return nil
}

func marshalNormalizedStateDeterministic(state SessionState) ([]byte, error) {
	body, err := marshalWithoutHTMLEscape(state)
	if err != nil {
		return nil, err
	}
	if len(body) > MaxSessionStateBytes {
		return nil, &sessionStateSizeError{actual: len(body), limit: MaxSessionStateBytes}
	}
	return body, nil
}

// sortedUnique trims, sorts, and deduplicates xs. An input that already is
// that result is returned as it is.
func sortedUnique(xs []string) []string {
	if len(xs) == 0 {
		return []string{}
	}
	if strictlyAscending(xs) && !slices.ContainsFunc(xs, func(value string) bool { return strings.TrimSpace(value) != value }) {
		return slices.Clip(xs)
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(xs))
	for _, v := range xs {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// strictlyAscending reports whether values are sorted, distinct, and not empty.
func strictlyAscending(values []string) bool {
	for index, value := range values {
		if value == "" || (index > 0 && values[index-1] >= value) {
			return false
		}
	}
	return true
}

// isCompactJSONLine reports whether valid JSON has no whitespace between its
// tokens and ends in one newline, as every saved state does.
func isCompactJSONLine(data []byte) bool {
	body, ok := bytes.CutSuffix(data, []byte("\n"))
	if !ok {
		return false
	}
	for len(body) > 0 {
		quote := bytes.IndexByte(body, '"')
		between := body
		if quote >= 0 {
			between = body[:quote]
		}
		if bytes.ContainsAny(between, " \t\r\n") {
			return false
		}
		if quote < 0 {
			return true
		}
		body = body[quote+1:]
		for {
			end := bytes.IndexAny(body, `"\`)
			if end < 0 {
				return false
			}
			if body[end] == '"' {
				body = body[end+1:]
				break
			}
			body = body[min(end+2, len(body)):]
		}
	}
	return true
}

// sortedUniqueExact sorts and deduplicates values without trimming them. An
// input that already is that result is returned as it is.
func sortedUniqueExact(values []string) []string {
	if len(values) == 0 {
		return []string{}
	}
	if strictlyAscending(values) {
		return slices.Clip(values)
	}
	seen := map[string]struct{}{}
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, duplicate := seen[value]; duplicate {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

// --- active session tracking ---------------------------------------

func createSessionState(root, sessionID, runtime string, prepare func(SessionState) SessionState) (SessionState, error) {
	if err := validateSessionID(sessionID); err != nil {
		return SessionState{}, err
	}
	state := emptyState(root, sessionID)
	state.Runtime = normalizeRuntimeName(runtime)
	if taint, err := loadEvidenceTaint(root); err != nil {
		return SessionState{}, err
	} else if taint != nil {
		applyEvidenceTaint(&state, *taint)
	}
	if prepare != nil {
		state = prepare(state)
	}
	if err := withSessionLock(root, sessionID, func() error {
		if err := discardEndedReport(root, sessionID); err != nil {
			return err
		}
		if err := saveSessionStateLocked(state); err != nil {
			return err
		}
		return writeActiveSession(root, sessionID)
	}); err != nil {
		return SessionState{}, err
	}
	return state, nil
}

// discardEndedReport removes the report an ended session with the same ID left
// for diagnosis. A new state has not judged anything yet.
func discardEndedReport(root, sessionID string) error {
	if err := os.Remove(sessionReportPath(root, sessionID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove report of the ended session: %w", err)
	}
	return nil
}

func ensureSessionStateResolved(root, sessionID string) (SessionState, error) {
	var state SessionState
	err := withSessionLock(root, sessionID, func() error {
		loaded, persisted, err := loadSessionStateResolvedPersisted(root, sessionID)
		if err != nil {
			return err
		}
		state = loaded
		// An event after the end of a session opens it again.
		reopened := state.EndedAtUnixNano != 0
		state.EndedAtUnixNano = 0
		// Persist any default-normalisation done by LoadSessionState unless
		// the canonical file already holds it, and record this as the active
		// session.
		if reopened || !persisted.holdsLoaded() {
			if persisted.info == nil {
				// No SessionStart arrived for this checkout, as after a change into
				// another worktree. The session starts here with its first event.
				if err := beginSessionLocked(root, &state); err != nil {
					return err
				}
				if state.SavedReportHash == "" && state.StopPolicyReportHash == "" {
					if err := discardEndedReport(root, sessionID); err != nil {
						return err
					}
				}
			}
			if err := saveSessionStateLocked(state); err != nil {
				return err
			}
		}
		return writeActiveSession(root, sessionID)
	})
	if err != nil {
		return SessionState{}, err
	}
	return state, nil
}

// observeSessionStateResolved validates an existing state without creating a
// session, refreshing the active-session pointer, or serializing unchanged
// state. A passive event arriving before SessionStart is liveness only and has
// no state.
func observeSessionStateResolved(root, sessionID string) (*SessionState, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	canonicalPath := sessionStatePath(root, sessionID)
	legacyPath := legacySessionStatePath(root, sessionID)
	present := false
	paths := []string{canonicalPath}
	if legacyPath != canonicalPath {
		paths = append(paths, legacyPath)
	}
	for _, path := range paths {
		_, err := os.Stat(path)
		switch {
		case err == nil:
			present = true
		case errors.Is(err, os.ErrNotExist):
			continue
		default:
			return nil, fmt.Errorf("inspect passive session state: %w", err)
		}
	}
	if !present {
		return nil, nil
	}
	state, err := loadSessionStateWithLockResolved(root, sessionID)
	if err != nil {
		return nil, err
	}
	return &state, nil
}

func cleanupSessionStateResolved(root, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	return withSessionLock(root, sessionID, func() error {
		state, err := loadSessionStateResolved(root, sessionID)
		if err != nil {
			return err
		}
		complete, err := loadCompleteSessionEvidence(root, state)
		if err != nil {
			return fmt.Errorf("verify evidence chain before cleanup: %w", err)
		}
		snapshot := completionPolicyGitSnapshotFor(root)
		writes, committed := unverifiedWork(root, complete, snapshot)
		unverified := len(writes)+len(committed) > 0
		taint, err := loadEvidenceTaint(root)
		if err != nil {
			return err
		}
		return withActiveSessionLock(root, func() error {
			activePath := activeSessionPath(root)
			activeID, err := readActiveSessionID(activePath)
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			if err := recordEndedSessionLocked(root, sessionID, unverified); err != nil {
				return err
			}
			if unverified {
				state.EndedAtUnixNano = time.Now().UnixNano()
				if err := saveSessionStateLocked(state); err != nil {
					return err
				}
				if activeID != sessionID {
					return nil
				}
				if err := dropForeignOperatorGrantsLocked(root, ""); err != nil {
					return fmt.Errorf("expire operator claims: %w", err)
				}
				return removeActiveSessionPointer(activePath)
			}
			for _, statePath := range []string{sessionStatePath(root, sessionID), legacySessionStatePath(root, sessionID)} {
				if err := os.Remove(statePath); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("remove session state: %w", err)
				}
			}
			if err := removeSessionBaseline(root, sessionID); err != nil {
				return err
			}
			if err := dropSessionClaimGrantsLocked(root, sessionID); err != nil {
				return fmt.Errorf("remove session claim grants: %w", err)
			}
			preDecisionPath := filepath.Join(projectDir(root), "pre-decisions", sessionFileKey(sessionID)+".json")
			if err := os.Remove(preDecisionPath); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove pre-decision cache: %w", err)
			}
			if taint == nil && !state.EvidenceOverflow {
				if err := os.RemoveAll(evidenceSegmentsDir(root, sessionID)); err != nil {
					return fmt.Errorf("remove completed evidence segments: %w", err)
				}
			}
			if activeID != sessionID {
				return nil
			}
			return removeActiveSessionPointer(activePath)
		})
	})
}

func removeActiveSessionPointer(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove active session file: %w", err)
	}
	return nil
}

// ResolveActiveSessionID returns the last-known active session id for
// a repo, or "" if none is recorded. Used by `reconc hook claim` when
// the caller hasn't specified --session.
func ResolveActiveSessionID(repoRoot string) (string, error) {
	root, err := ResolveRepoRoot(repoRoot)
	if err != nil {
		return "", err
	}
	return resolveActiveSessionIDResolved(root)
}

const maxInspectionAttempts = 3

func inspectSessionStateResolved(root, sessionID string) (SessionState, error) {
	state, err := readSessionStateResolved(root, sessionID)
	if err != nil {
		return SessionState{}, err
	}
	taint, err := loadEvidenceTaint(root)
	if err != nil {
		return SessionState{}, err
	}
	if taint != nil {
		applyEvidenceTaint(&state, *taint)
	}
	return state, nil
}

// InspectActiveSessionState returns one lock-free, bounded snapshot of the
// active session for read-oriented status and briefing commands. Atomic
// replacement of the active pointer is retried a small, fixed number of times;
// persistent churn returns an explicit error instead of spinning forever.
func InspectActiveSessionState(repoRoot string) (string, SessionState, error) {
	root, err := ResolveRepoRoot(repoRoot)
	if err != nil {
		return "", SessionState{}, err
	}
	return inspectActiveSessionStateResolved(root)
}

func inspectActiveSessionStateResolved(root string) (string, SessionState, error) {
	var lastErr error
	for attempt := 0; attempt < maxInspectionAttempts; attempt++ {
		sessionID, before, err := readActiveSessionIDSnapshot(activeSessionPath(root))
		if errors.Is(err, os.ErrNotExist) {
			return "", SessionState{}, nil
		}
		if err != nil {
			return "", SessionState{}, err
		}
		if sessionID == "" {
			return "", SessionState{}, nil
		}
		state, err := inspectSessionStateResolved(root, sessionID)
		if err != nil {
			return sessionID, SessionState{}, err
		}
		afterID, after, err := readActiveSessionIDSnapshot(activeSessionPath(root))
		if errors.Is(err, os.ErrNotExist) {
			lastErr = errors.New("active session pointer disappeared during inspection")
			continue
		}
		if err != nil {
			return sessionID, SessionState{}, err
		}
		if sessionID == afterID && sameActiveSessionSnapshot(before, after) {
			return sessionID, state, nil
		}
		lastErr = errors.New("active session pointer changed during inspection")
	}
	if lastErr == nil {
		lastErr = errors.New("active session changed during inspection")
	}
	return "", SessionState{}, fmt.Errorf("%w; retry", lastErr)
}

func resolveActiveSessionIDResolved(root string) (string, error) {
	var sessionID string
	err := withActiveSessionLock(root, func() error {
		active, readErr := readActiveSessionID(activeSessionPath(root))
		sessionID = active
		return readErr
	})
	return sessionID, err
}

func readActiveSessionID(path string) (string, error) {
	data, err := boundedio.ReadRegularFile(path, maxSessionIDBytes+1)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("read active session file: %w", err)
	}
	return decodeActiveSessionID(data)
}

func readActiveSessionIDSnapshot(path string) (string, os.FileInfo, error) {
	data, info, err := boundedio.ReadRegularFileSnapshot(path, maxSessionIDBytes+1)
	if err != nil {
		return "", nil, err
	}
	sessionID, err := decodeActiveSessionID(data)
	return sessionID, info, err
}

// errActiveSessionDamaged marks a pointer without a usable name. The next
// event of a host names its session itself and writes the pointer again.
var errActiveSessionDamaged = errors.New("invalid active session file")

func decodeActiveSessionID(data []byte) (string, error) {
	sessionID := strings.TrimSuffix(string(data), "\n")
	if err := validateSessionID(sessionID); err != nil {
		return "", fmt.Errorf("%w: %w", errActiveSessionDamaged, err)
	}
	return sessionID, nil
}

func sameActiveSessionSnapshot(left, right os.FileInfo) bool {
	return left != nil && right != nil && os.SameFile(left, right) &&
		left.Mode() == right.Mode() && left.Size() == right.Size() &&
		left.ModTime().Equal(right.ModTime())
}

func writeActiveSession(repoRoot, sessionID string) error {
	_, err := writeActiveSessionIfChanged(repoRoot, sessionID)
	return err
}

func writeActiveSessionIfChanged(repoRoot, sessionID string) (bool, error) {
	if err := validateSessionID(sessionID); err != nil {
		return false, err
	}
	// An already current pointer needs no lock: the locked path would read
	// the same pointer and write nothing.
	if current, err := activeSessionMatches(repoRoot, sessionID); err == nil && current {
		return false, nil
	}
	var written bool
	err := withActiveSessionLock(repoRoot, func() error {
		changed, writeErr := writeActiveSessionLockedIfChanged(repoRoot, sessionID)
		written = changed
		return writeErr
	})
	return written, err
}

func writeActiveSessionLockedIfChanged(repoRoot, sessionID string) (bool, error) {
	if err := validateSessionID(sessionID); err != nil {
		return false, err
	}
	path := activeSessionPath(repoRoot)
	if err := ensurePrivateStateDir(filepath.Dir(path)); err != nil {
		return false, fmt.Errorf("mkdir active-session dir: %w", err)
	}
	current, err := activeSessionMatches(repoRoot, sessionID)
	if err != nil && !errors.Is(err, errActiveSessionDamaged) {
		return false, err
	}
	if current {
		return false, nil
	}
	result, err := atomicfile.WritePrivateOrderedIfChanged(path, []byte(sessionID+"\n"), 0o600)
	if err != nil {
		return false, fmt.Errorf("write active session: %w", err)
	}
	if result.Changed {
		// An operator claim belongs to the session that was active when it
		// was recorded; switching the active session ends it.
		if err := dropForeignOperatorGrantsLocked(repoRoot, sessionID); err != nil {
			return true, err
		}
	}
	return result.Changed, nil
}

func activeSessionMatches(repoRoot, sessionID string) (bool, error) {
	path := activeSessionPath(repoRoot)
	current, err := readActiveSessionID(path)
	if err != nil || current != sessionID {
		return false, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("stat active session: %w", err)
	}
	return filepath.Separator == '\\' || info.Mode().Perm() == 0o600, nil
}

// --- state mutators -------------------------------------------------

// AppendReadPath adds one read path to the state (dedup, non-empty).
// Returns a NEW state; callers should save it explicitly.
func AppendReadPath(state SessionState, p string) SessionState {
	appendBoundedExactString(&state, &state.ReadPaths, p, maxPathEvidenceItems, maxPathEvidenceBytes, maxPathBytes, "read_paths")
	return state
}

// AppendWritePath adds one write path.
func AppendWritePath(state SessionState, p string) SessionState {
	appendBoundedExactString(&state, &state.WritePaths, p, maxPathEvidenceItems, maxPathEvidenceBytes, maxPathBytes, "write_paths")
	return state
}

// RecordWriteEvent advances the causal evidence clock once and records every
// path produced by that single tool event at the new epoch.
func RecordWriteEvent(state SessionState, paths []string) SessionState {
	if len(paths) == 0 {
		return state
	}
	if state.EvidenceEpoch < ^uint64(0)-1 {
		state.EvidenceEpoch++
	}
	state.WriteEpochs = cloneWriteEpochs(state.WriteEpochs)
	if len(paths) == 1 {
		path := paths[0]
		before := len(state.WritePaths)
		state = AppendWritePath(state, path)
		if path != "" && (len(state.WritePaths) > before || containsString(state.WritePaths, path)) {
			state.WriteEpochs[path] = state.EvidenceEpoch
		}
		return state
	}
	seen := makeStringSet(state.WritePaths)
	retainedBytes := stringBytes(state.WritePaths)
	for _, path := range paths {
		if path == "" {
			continue
		}
		_, existed := seen[path]
		added := appendBoundedExactStringPrepared(
			&state, &state.WritePaths, path,
			maxPathEvidenceItems, maxPathEvidenceBytes, maxPathBytes, "write_paths",
			seen, &retainedBytes,
		)
		if existed || added {
			state.WriteEpochs[path] = state.EvidenceEpoch
		}
	}
	return state
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// AppendCommand retains complete command text for publication alongside its
// bounded, digest-bound state reference.
func AppendCommand(state SessionState, cmd string) SessionState {
	command := retainCommandText(&state, strings.TrimSpace(cmd))
	appendBoundedString(&state, &state.Commands, command, maxCommandEvidenceItems, maxCommandEvidenceBytes, maxCommandBytes, "commands")
	return state
}

// AppendClaim adds one explicit claim.
func AppendClaim(state SessionState, claim string) SessionState {
	appendBoundedString(&state, &state.Claims, claim, maxClaimEvidenceItems, maxClaimEvidenceBytes, maxClaimBytes, "claims")
	return state
}

// AppendCommandResult adds one command-execution outcome.
func AppendCommandResult(state SessionState, result CommandResult) SessionState {
	if result.CompletedAtUnixNano == 0 {
		result.CompletedAtUnixNano = time.Now().UnixNano()
	}
	appendBoundedCommandResult(&state, result)
	return state
}

// RecordMaterialEvent advances the bounded semantic-progress clock for a
// write or command event. Reads intentionally do not count as progress.
func RecordMaterialEvent(state SessionState, signature string) SessionState {
	signature = strings.TrimSpace(signature)
	if signature == "" || signature == state.LastMaterialSignature {
		return state
	}
	state.LastMaterialSignature = signature
	if state.MaterialEvents < ^uint64(0) {
		state.MaterialEvents++
	}
	return state
}
