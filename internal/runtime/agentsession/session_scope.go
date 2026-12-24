package agentsession

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/workstate"
)

// maxConcurrentSessions bounds the other sessions one evaluation reads to
// attribute a change nobody reported in this session.
const maxConcurrentSessions = 32

func sessionBaselinePath(root, sessionID string) string {
	return filepath.Join(projectDir(root), "session-baselines", sessionFileKey(sessionID)+".json")
}

// saveSessionBaseline records the content a new session starts from. Without
// one the session answers only for the writes its host reports.
func saveSessionBaseline(root, sessionID string, snapshot stopPolicyGitSnapshot) error {
	if err := removeSessionBaseline(root, sessionID); err != nil {
		return err
	}
	current, err := workStateFromSnapshot(root, snapshot, nil)
	if err != nil {
		return nil
	}
	return writeSessionBaseline(root, sessionID, current.state)
}

func writeSessionBaseline(root, sessionID string, state workstate.State) error {
	path := sessionBaselinePath(root, sessionID)
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("marshal session baseline: %w", err)
	}
	if len(data) > commandreceipt.WorktreeMaxSize {
		return nil
	}
	if err := ensurePrivateStateDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("create session baseline directory: %w", err)
	}
	if _, err := atomicfile.WritePrivateOrderedIfChanged(path, data, 0o600); err != nil {
		return fmt.Errorf("write session baseline: %w", err)
	}
	return nil
}

func removeSessionBaseline(root, sessionID string) error {
	if err := os.Remove(sessionBaselinePath(root, sessionID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove session baseline: %w", err)
	}
	return nil
}

func loadSessionBaseline(root, sessionID string) (workstate.State, bool) {
	data, err := boundedio.ReadRegularFile(sessionBaselinePath(root, sessionID), commandreceipt.WorktreeMaxSize)
	if err != nil {
		return workstate.State{}, false
	}
	var baseline workstate.State
	if err := json.Unmarshal(data, &baseline); err != nil || baseline.Head == "" {
		return workstate.State{}, false
	}
	return baseline, true
}

// sessionScope decides which changed paths a session answers for.
type sessionScope struct {
	root      string
	sessionID string
	baseline  workstate.State
	known     bool

	snapshot stopPolicyGitSnapshot
	changed  []string
	current  workstate.State
	observed bool
}

func newSessionScope(root, sessionID string) *sessionScope {
	scope := &sessionScope{root: root, sessionID: sessionID}
	if sessionID != "" {
		scope.baseline, scope.known = loadSessionBaseline(root, sessionID)
	}
	return scope
}

// apply adds the changes no host reported to the recorded writes and names the
// recorded writes a commit already contains.
func (scope *sessionScope) apply(state SessionState, snapshot stopPolicyGitSnapshot, scanCache *stopPolicyScanCache) SessionState {
	if !scope.known || !snapshot.StatusOK || !scope.observe(snapshot, scanCache) || len(scope.changed) == 0 {
		return state
	}
	recorded := make(map[string]string, len(state.WritePaths))
	for index, path := range repositoryRelativePaths(scope.root, state.WritePaths) {
		recorded[path] = state.WritePaths[index]
	}
	var unreported []string
	for _, path := range scope.changed {
		written, reported := recorded[path]
		_, dirty := scope.current.Paths[path]
		switch {
		case dirty && !reported:
			unreported = append(unreported, path)
		case !dirty && reported && state.WriteEpochs[written] > state.VerifiedEpoch:
			state.committedPaths = append(state.committedPaths, written)
		}
	}
	unreported = withoutForeignWrites(scope.root, scope.sessionID, unreported)
	if len(unreported) == 0 {
		return state
	}
	// An unreported change may be newer than any result without a receipt.
	epoch := state.EvidenceEpoch
	if epoch < runtime.ExplicitEvidenceEpoch-1 {
		epoch++
	}
	state.WriteEpochs = cloneWriteEpochs(state.WriteEpochs)
	for _, path := range unreported {
		state.WriteEpochs[path] = epoch
	}
	state.WritePaths = sortedUniqueExact(append(append([]string{}, state.WritePaths...), unreported...))
	return state
}

// verified moves the baseline to the content a passing Stop judged. Work that
// passed is existing content from then on.
func (scope *sessionScope) verified() error {
	if !scope.observed || len(scope.changed) == 0 {
		return nil
	}
	return writeSessionBaseline(scope.root, scope.sessionID, scope.current)
}

func (scope *sessionScope) observe(snapshot stopPolicyGitSnapshot, scanCache *stopPolicyScanCache) bool {
	if scope.observed && scope.snapshot == snapshot {
		return true
	}
	current, err := workStateFromSnapshot(scope.root, snapshot, scanCache)
	if err != nil {
		return false
	}
	changed, err := changedSince(scope.root, scope.baseline, current)
	if err != nil {
		return false
	}
	scope.snapshot, scope.changed, scope.current, scope.observed = snapshot, changed, current.state, true
	return true
}

// withoutForeignWrites drops paths that another session of this worktree wrote
// while this one was at work and has not verified yet.
func withoutForeignWrites(root, sessionID string, paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	entries, err := boundedio.ReadDirNoSymlink(filepath.Dir(sessionStatePath(root, sessionID)), 4*maxConcurrentSessions)
	if err != nil {
		return paths
	}
	baseline, err := os.Lstat(sessionBaselinePath(root, sessionID))
	if err != nil {
		return paths
	}
	foreign := map[string]struct{}{}
	own := filepath.Base(sessionStatePath(root, sessionID))
	read := 0
	for _, entry := range entries {
		if entry.Name() == own || !strings.HasSuffix(entry.Name(), ".json") || read == maxConcurrentSessions {
			continue
		}
		if info, err := entry.Info(); err != nil || info.ModTime().Before(baseline.ModTime()) {
			// Whatever it wrote is part of the content this session began with.
			continue
		}
		read++
		for _, path := range foreignWrites(root, filepath.Join(filepath.Dir(sessionStatePath(root, sessionID)), entry.Name())) {
			foreign[path] = struct{}{}
		}
	}
	kept := make([]string, 0, len(paths))
	for _, path := range paths {
		if _, belongs := foreign[path]; !belongs {
			kept = append(kept, path)
		}
	}
	return kept
}

// foreignWrites reads another session's writes without its lock. An unreadable
// session attributes nothing.
func foreignWrites(root, statePath string) []string {
	data, err := boundedio.ReadRegularFile(statePath, maxLegacySessionStateBytes)
	if err != nil {
		return nil
	}
	var identity struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(data, &identity); err != nil || validateSessionID(identity.SessionID) != nil ||
		sessionStatePath(root, identity.SessionID) != statePath {
		return nil
	}
	state, err := inspectSessionStateResolved(root, identity.SessionID)
	if err != nil {
		return nil
	}
	if state, err = loadCompleteSessionEvidence(root, state); err != nil {
		return nil
	}
	var open []string
	for _, path := range state.WritePaths {
		if state.WriteEpochs[path] > state.VerifiedEpoch {
			open = append(open, path)
		}
	}
	return repositoryRelativePaths(root, open)
}
