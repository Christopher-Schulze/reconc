package cli

import (
	"errors"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

// These fixtures drive sessions through the hook handlers a host reaches.

func startTestSession(repo, sessionID string) (agentsession.SessionState, error) {
	if result := agentsession.RunSessionStart(repo, []byte(`{"session_id":"`+sessionID+`"}`)); result.ExitCode != 0 {
		return agentsession.SessionState{}, errors.New(result.Stderr)
	}
	return agentsession.LoadSessionState(repo, sessionID)
}

func saveTestSession(state agentsession.SessionState) error {
	_, err := agentsession.MutateSessionState(state.RepoRoot, state.SessionID, func(agentsession.SessionState) agentsession.SessionState {
		return state
	})
	return err
}

func endTestSession(repo, sessionID string) error {
	if result := agentsession.RunSessionEnd(repo, []byte(`{"session_id":"`+sessionID+`"}`)); result.ExitCode != 0 || result.Stderr != "" {
		return errors.New("session end: " + result.Stderr)
	}
	return nil
}

func recordTestToolUse(repo string, payload []byte) agentsession.Result {
	root, err := agentsession.ResolveRepoRootRef(repo)
	if err != nil {
		return agentsession.Result{ExitCode: 2, Stderr: err.Error()}
	}
	return agentsession.HookRequest{Root: root, Handler: agentsession.HookHandlerPostToolUse, Payload: payload}.Run()
}

func recordTestHookLiveness(repo, runtime, event string) error {
	root, err := agentsession.ResolveRepoRootRef(repo)
	if err != nil {
		return err
	}
	return agentsession.RecordHookLivenessResolved(root, runtime, event)
}
