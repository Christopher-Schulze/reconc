package agentsession

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	exists, err := sessionStateExists(root, sessionID)
	if err != nil {
		return "", err
	}
	runtimeName = normalizeRuntimeName(runtimeName)
	switch sessionTransitionFor(source, exists) {
	case keepSession:
		keepErr := resumeSession(root, sessionID, runtimeName)
		if keepErr == nil {
			return "", nil
		}
		if _, err := initializeSessionStateResolved(root, sessionID, runtimeName); err != nil {
			return "", err
		}
		return fmt.Sprintf("reconc hook (session start, warn): earlier evidence is unreadable, so the session starts empty: %s", keepErr), nil
	case inheritWrites:
		writes, inheritErr := previousUnverifiedWrites(root, sessionID, runtimeName, exists)
		if _, err := initializeSessionWithWrites(root, sessionID, runtimeName, writes); err != nil {
			return "", err
		}
		if inheritErr != nil {
			return fmt.Sprintf("reconc hook (session start, warn): unverified writes of the previous session are unreadable: %s", inheritErr), nil
		}
		return "", nil
	default:
		_, err := initializeSessionStateResolved(root, sessionID, runtimeName)
		return "", err
	}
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
		state.PendingToolCalls = nil
		state.CursorPendingWriteKey, state.CursorPendingWriteSource = "", ""
		state.LastStopBlockViolationHash = ""
		state.RepositoryRunNudges, state.RepositoryRunAwaiting = 0, false
		state.GrokSteerAttempts, state.GrokSteerMaterialEvents, state.GrokSteerContinuationKey = 0, 0, ""
		if err := saveSessionStateLocked(state); err != nil {
			return err
		}
		return writeActiveSession(root, sessionID)
	})
}

// previousUnverifiedWrites reads the session a new conversation continues: the
// state under the same ID, or else the last session of the same host that was
// active or ended in this worktree.
func previousUnverifiedWrites(root, sessionID, runtimeName string, exists bool) ([]string, error) {
	previous := sessionID
	if !exists {
		var err error
		if previous, err = latestSession(root); err != nil || previous == "" || previous == sessionID {
			return nil, err
		}
		if exists, err = sessionStateExists(root, previous); err != nil || !exists {
			return nil, err
		}
	}
	state, err := loadSessionStateWithLockResolved(root, previous)
	if err != nil {
		return nil, err
	}
	if state.Runtime != runtimeName {
		return nil, nil
	}
	if state, err = loadCompleteSessionEvidence(root, state); err != nil {
		return nil, err
	}
	return unverifiedWrites(root, state), nil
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

// unverifiedWrites lists recorded writes since the last Stop that passed which
// still differ from HEAD. When Git cannot tell, every such write counts.
func unverifiedWrites(root string, state SessionState) []string {
	var writes []string
	for _, path := range state.WritePaths {
		if state.WriteEpochs[path] > state.VerifiedEpoch {
			writes = append(writes, path)
		}
	}
	if len(writes) == 0 {
		return nil
	}
	current, err := captureWorkState(root)
	if err != nil {
		return writes
	}
	changed := make([]string, 0, len(writes))
	for index, path := range repositoryRelativePaths(root, writes) {
		if _, differs := current.state.Paths[path]; differs {
			changed = append(changed, writes[index])
		}
	}
	return changed
}

func initializeSessionWithWrites(root, sessionID, runtimeName string, writes []string) (SessionState, error) {
	return createSessionState(root, sessionID, runtimeName, func(state SessionState) SessionState {
		return RecordWriteEvent(state, writes)
	})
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
