package agentsession

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"reconc.dev/reconc/internal/atomicfile"
)

// sessionTransition is what a SessionStart does with recorded evidence.
type sessionTransition uint8

const (
	// startEmpty opens a session without evidence.
	startEmpty sessionTransition = iota
	// keepSession continues the state recorded for the same session ID.
	keepSession
	// inheritWrites opens a new conversation that still answers for the
	// unverified writes of the one before it.
	inheritWrites
)

// sessionTransitionFor maps the host's SessionStart source. Hosts name a new
// session ID for clear and fork but not the session it came from, and they
// repeat the ID for resume. Without a known source an existing state stays.
func sessionTransitionFor(source string, exists bool) sessionTransition {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "clear":
		return inheritWrites
	case "fork":
		if !exists {
			return inheritWrites
		}
	}
	if exists {
		return keepSession
	}
	return startEmpty
}

// startSession applies the transition for one SessionStart. The returned
// warning names evidence that could not be carried over; the session starts
// regardless.
func startSession(root, sessionID, runtimeName, source string) (string, error) {
	if err := validateSessionID(sessionID); err != nil {
		return "", err
	}
	startedAt := time.Now()
	exists, err := sessionStateExists(root, sessionID)
	if err != nil {
		return "", err
	}
	runtimeName = normalizeRuntimeName(runtimeName)
	transition := sessionTransitionFor(source, exists)
	warning := ""
	if transition == keepSession {
		keepErr := resumeSession(root, sessionID, runtimeName)
		if keepErr == nil {
			return "", nil
		}
		warning = fmt.Sprintf("reconc hook (session start, warn): earlier evidence is unreadable, so the session starts empty: %s", keepErr)
	}
	snapshot := completionPolicyGitSnapshotFor(root)
	var writes []string
	var continued *sessionBaseline
	if transition == inheritWrites {
		if writes, continued, err = previousUnverifiedWork(root, sessionID, runtimeName, exists, snapshot); err != nil {
			warning = fmt.Sprintf("reconc hook (session start, warn): unverified writes of the previous session are unreadable: %s", err)
		}
	}
	if _, err := createSessionState(root, sessionID, runtimeName, func(state SessionState) SessionState {
		state.StartHead = startHead(snapshot)
		return RecordWriteEvent(state, writes)
	}); err != nil {
		return "", err
	}
	return warning, saveSessionBaseline(root, sessionID, startedAt, snapshot, continued)
}

// startHead is the commit a session starts on, or "" if Git cannot tell.
func startHead(snapshot stopPolicyGitSnapshot) string {
	head, err := headObjectID(snapshot.Head)
	if err != nil || !snapshot.StatusOK {
		return ""
	}
	return head
}

// beginSessionLocked records where a session starts that no SessionStart opened. The
// caller holds the lock of the session.
func beginSessionLocked(root string, state *SessionState) error {
	startedAt := time.Now()
	snapshot := completionPolicyGitSnapshotFor(root)
	state.StartHead = startHead(snapshot)
	return saveSessionBaseline(root, state.SessionID, startedAt, snapshot, nil)
}

func sessionStateExists(root, sessionID string) (bool, error) {
	err := requireExistingSessionStateResolved(root, sessionID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// resumeSession continues a recorded session. Calls of the ended host process
// never complete, and its loop guards counted continuations of that process.
func resumeSession(root, sessionID, runtimeName string) error {
	return withSessionLock(root, sessionID, func() error {
		state, err := loadSessionStateResolved(root, sessionID)
		if err != nil {
			return err
		}
		if _, err := loadCompleteSessionEvidence(root, state); err != nil {
			return err
		}
		if runtimeName != "" {
			state.Runtime = runtimeName
		}
		state.EndedAtUnixNano = 0
		state.PendingToolCalls = nil
		state.CursorPendingWriteKey, state.CursorPendingWriteSource = "", ""
		clearStopBlocks(&state)
		state.RepositoryRunNudges, state.RepositoryRunAwaiting = 0, false
		state.GrokSteerAttempts, state.GrokSteerMaterialEvents, state.GrokSteerContinuationKey = 0, 0, ""
		if err := saveSessionStateLocked(state); err != nil {
			return err
		}
		return writeActiveSession(root, sessionID)
	})
}

// previousUnverifiedWork reads the session a new conversation continues: the
// state under the same ID, or else the last session of the same host that was
// active or ended in this worktree. It returns the writes that are not committed, and
// the baseline of that session if any of its work is unverified.
func previousUnverifiedWork(root, sessionID, runtimeName string, exists bool, snapshot stopPolicyGitSnapshot) ([]string, *sessionBaseline, error) {
	previous := sessionID
	if !exists {
		var err error
		if previous, err = latestSession(root); err != nil || previous == "" || previous == sessionID {
			return nil, nil, err
		}
		if exists, err = sessionStateExists(root, previous); err != nil || !exists {
			return nil, nil, err
		}
	}
	state, err := loadSessionStateWithLockResolved(root, previous)
	if err != nil {
		return nil, nil, err
	}
	if state.Runtime != runtimeName {
		return nil, nil, nil
	}
	if state, err = loadCompleteSessionEvidence(root, state); err != nil {
		return nil, nil, err
	}
	writes, committed := unverifiedWork(root, state, snapshot)
	if baseline, known := loadSessionBaseline(root, previous); known && len(writes)+len(committed) > 0 {
		return writes, &baseline, nil
	}
	return writes, nil, nil
}

// latestSession is the active or the last ended session, whichever changed
// last.
func latestSession(root string) (string, error) {
	latest := ""
	var changed os.FileInfo
	for _, path := range []string{activeSessionPath(root), endedSessionPath(root)} {
		sessionID, info, err := readActiveSessionIDSnapshot(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if changed == nil || !info.ModTime().Before(changed.ModTime()) {
			latest, changed = sessionID, info
		}
	}
	return latest, nil
}

// unverifiedWork lists the writes since the last Stop that passed, including those no
// host reported: first the ones that still differ from HEAD, then the ones a commit
// contains. When Git cannot tell, every such recorded write counts as the first.
func unverifiedWork(root string, state SessionState, snapshot stopPolicyGitSnapshot) (writes, committed []string) {
	return newSessionScope(root, state.SessionID).unverified(state, snapshot)
}

func (scope *sessionScope) unverified(state SessionState, snapshot stopPolicyGitSnapshot) (writes, committed []string) {
	state = scope.apply(state, snapshot, nil)
	for _, path := range state.WritePaths {
		if state.WriteEpochs[path] > state.VerifiedEpoch {
			writes = append(writes, path)
		}
	}
	return stopScopeWritePathsToUncommitted(scope.root, writes, snapshot), state.committedPaths
}

func endedSessionPath(repoRoot string) string {
	return filepath.Join(projectDir(repoRoot), "ended-session.txt")
}

// recordEndedSessionLocked names the last ended session that still has
// unverified writes. The caller holds the active-session lock.
func recordEndedSessionLocked(root, sessionID string, unverified bool) error {
	path := endedSessionPath(root)
	if unverified {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("replace ended session: %w", err)
		}
		if _, err := atomicfile.WritePrivateIfChanged(path, []byte(sessionID+"\n"), 0o600); err != nil {
			return fmt.Errorf("write ended session: %w", err)
		}
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove ended session: %w", err)
	}
	return nil
}
