package agentsession

import "reconc.dev/reconc/internal/workstate"

// WorkContent is one observation of the exact repository content.
type WorkContent struct {
	root     string
	observed observedWorkState
}

// CaptureWorkContent observes HEAD and every changed path. root is the
// canonical repository root.
func CaptureWorkContent(root string) (WorkContent, error) {
	observed, err := captureWorkState(root)
	return WorkContent{root: root, observed: observed}, err
}

// State returns the observed content.
func (content WorkContent) State() workstate.State { return content.observed.state }

// ChangedSince lists the paths whose content is not proven equal to recorded.
func (content WorkContent) ChangedSince(recorded workstate.State) ([]string, error) {
	return changedSince(content.root, recorded, content.observed)
}

// ActiveSessionStartHead returns the commit the active session started on, or
// "" without an active session or a recorded commit.
func ActiveSessionStartHead(root string) (string, error) {
	_, state, err := inspectActiveSessionStateResolved(root)
	return state.StartHead, err
}

// ActiveBaseline requires a matching session snapshot, including the
// identities of files already dirty at startup.
func ActiveBaseline(root string) (workstate.State, bool, error) {
	id, state, err := inspectActiveSessionStateResolved(root)
	if err != nil || id == "" || state.StartHead == "" {
		return workstate.State{}, false, err
	}
	start, found := state.Baseline()
	return start, found, nil
}

// Baseline verifies the snapshot of this session, even while another is active.
func (s SessionState) Baseline() (workstate.State, bool) {
	baseline, found := loadSessionBaseline(s.RepoRoot, s.SessionID)
	start := baseline.start()
	return start, found && start.Head != "" && start.Head == s.StartHead
}
