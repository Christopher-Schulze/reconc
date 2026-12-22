package agentsession

import (
	"os"
	"testing"
)

func TestSessionTransitionFor(t *testing.T) {
	for _, test := range []struct {
		source        string
		exists, fresh sessionTransition
	}{
		{"startup", keepSession, startEmpty},
		{"resume", keepSession, startEmpty},
		{"compact", keepSession, startEmpty},
		{"clear", inheritWrites, inheritWrites},
		{" Clear ", inheritWrites, inheritWrites},
		{"fork", keepSession, inheritWrites},
		{"", keepSession, startEmpty},
		{"new-source", keepSession, startEmpty},
	} {
		if got := sessionTransitionFor(test.source, true); got != test.exists {
			t.Errorf("%q with a state = %d, want %d", test.source, got, test.exists)
		}
		if got := sessionTransitionFor(test.source, false); got != test.fresh {
			t.Errorf("%q without a state = %d, want %d", test.source, got, test.fresh)
		}
	}
}

func TestSessionStartKeepsEvidenceOnly(t *testing.T) {
	t.Setenv(StateRootEnv, t.TempDir())
	root := canonicalWriteTarget(t.TempDir())
	if _, err := InitializeSessionState(root, "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := MutateSessionState(root, "one", func(state SessionState) SessionState {
		state = RecordWriteEvent(AppendReadPath(state, "notes.md"), []string{"src/a.go"})
		state = AppendCommandResult(AppendClaim(state, "reviewed"), CommandResult{Command: "go test", Outcome: "success", EvidenceEpoch: 1})
		state.CommandEvidenceGeneration = "generation"
		state.PendingToolCalls = map[string]PendingToolCall{"call": {ToolName: "Bash", ToolInput: map[string]interface{}{"command": "ls"}}}
		state.LastStopBlockViolationHash = "blocked"
		state.RepositoryRunNudges = 3
		return state
	}); err != nil {
		t.Fatal(err)
	}
	if warning, err := startSession(root, "one", "claude", "resume"); err != nil || warning != "" {
		t.Fatal(warning, err)
	}
	state, err := LoadSessionState(root, "one")
	if err != nil {
		t.Fatal(err)
	}
	if len(state.ReadPaths) != 1 || len(state.WritePaths) != 1 || state.WriteEpochs["src/a.go"] != 1 || len(state.Claims) != 1 ||
		len(state.CommandResults) != 1 || state.CommandEvidenceGeneration != "generation" {
		t.Errorf("resume lost evidence: %+v", state)
	}
	if len(state.PendingToolCalls) != 0 || state.LastStopBlockViolationHash != "" || state.RepositoryRunNudges != 0 {
		t.Errorf("resume kept state of the ended host process: %+v", state)
	}
}

func TestInheritanceStaysWithTheHost(t *testing.T) {
	t.Setenv(StateRootEnv, t.TempDir())
	root := canonicalWriteTarget(t.TempDir())
	open := func(session, host, source string) SessionState {
		t.Helper()
		if warning, err := startSession(root, session, host, source); err != nil || warning != "" {
			t.Fatal(warning, err)
		}
		state, err := LoadSessionState(root, session)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	open("parent", "claude", "startup")
	if _, err := MutateSessionState(root, "parent", func(state SessionState) SessionState {
		return RecordWriteEvent(state, []string{"src/a.go"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := CleanupSessionState(root, "parent"); err != nil {
		t.Fatal(err)
	}
	if active, err := ResolveActiveSessionID(root); err != nil || active != "" {
		t.Fatalf("an ended session is active: %q, %v", active, err)
	}
	if state := open("codex", "codex", "clear"); len(state.WritePaths) != 0 {
		t.Errorf("another host inherited %v", state.WritePaths)
	}
	if err := CleanupSessionState(root, "codex"); err != nil {
		t.Fatal(err)
	}
	// The last ended session had nothing unverified, so nothing older returns.
	if state := open("later", "claude", "clear"); len(state.WritePaths) != 0 {
		t.Errorf("an older session came back: %v", state.WritePaths)
	}
}

func TestUnreadableEvidenceDoesNotWedgeTheSession(t *testing.T) {
	t.Setenv(StateRootEnv, t.TempDir())
	root := canonicalWriteTarget(t.TempDir())
	if _, err := InitializeSessionState(root, "one"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionStatePath(root, "one"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	warning, err := startSession(root, "one", "claude", "resume")
	if err != nil || warning == "" {
		t.Fatalf("warning=%q err=%v", warning, err)
	}
	if _, err := LoadSessionState(root, "one"); err != nil {
		t.Fatal(err)
	}
}
