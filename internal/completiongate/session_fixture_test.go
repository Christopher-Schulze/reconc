package completiongate_test

import (
	"errors"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

func startTestSession(repo, sessionID string) (agentsession.SessionState, error) {
	if result := agentsession.RunSessionStart(repo, []byte(`{"session_id":"`+sessionID+`"}`)); result.ExitCode != 0 {
		return agentsession.SessionState{}, errors.New(result.Stderr)
	}
	return agentsession.LoadSessionState(repo, sessionID)
}
