package agentsession

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/filelock"
	"reconc.dev/reconc/internal/runtime"
)

const (
	maxEvidenceGaps     = 16
	maxEvidenceGapBytes = 32 * 1024
	maxEvidenceGapPaths = 64
	maxGapDirEntries    = 4096
)

// EvidenceGap is one tool result Reconc could not record. A lost write keeps
// its paths and a lost failure keeps its command, so the next hook can still
// record both. A lost success is only named: the command has to run again.
type EvidenceGap struct {
	Tool   string   `json:"tool"`
	Cause  string   `json:"cause"`
	Writes []string `json:"writes,omitempty"`
	Failed string   `json:"failed,omitempty"`
}

func evidenceGapDir(root string) string {
	return filepath.Join(projectDir(root), "session-gaps")
}

func evidenceGapPrefix(sessionID string) string {
	return sessionFileKey(sessionID) + "."
}

func evidenceGapCause(err error) string {
	if errors.Is(err, filelock.ErrLockTimeout) || hookRequestBudgetElapsed() {
		return "the session state stayed locked"
	}
	return "the session state could not be saved"
}

// lostToolResult keeps what a failed post-tool hook knows outside the session
// lock and tells the person once per session and cause.
func lostToolResult(root string, payload *HookPayload, failed bool, recordErr error) Result {
	result := Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (post, warn): %s", recordErr)}
	if payload.SessionID == "" || (!payload.IsWriteTool() && !payload.IsCommandTool()) {
		return result
	}
	gap := EvidenceGap{Tool: payload.ToolName, Cause: evidenceGapCause(recordErr)}
	switch {
	case payload.IsWriteTool() && !failed:
		gap.Writes = withoutAgentMemoryPaths(root, payload.FilePathsIn(root))
	case payload.IsCommandTool() && failed:
		gap.Failed = finishedCommand(root, payload)
	}
	open, _, err := readEvidenceGaps(root, payload.SessionID)
	if err != nil {
		result.Stderr += "; " + err.Error()
	}
	known := open
	if state, err := inspectSessionStateResolved(root, payload.SessionID); err == nil {
		known = append(slices.Clone(open), state.EvidenceGaps...)
	}
	if len(open) < maxEvidenceGaps {
		if err := writeEvidenceGap(root, payload.SessionID, gap); err != nil {
			result.Stderr += "; keep the lost result: " + err.Error()
		}
	}
	for _, earlier := range known {
		if earlier.Cause == gap.Cause {
			return result
		}
	}
	result.Notice = fmt.Sprintf("Reconc: a %s result was not recorded because %s. Stop checks the files themselves.", gap.Tool, gap.Cause)
	return result
}

func writeEvidenceGap(root, sessionID string, gap EvidenceGap) error {
	if len(gap.Writes) > maxEvidenceGapPaths {
		gap.Writes = gap.Writes[:maxEvidenceGapPaths]
	}
	data, err := json.Marshal(gap)
	if err != nil {
		return fmt.Errorf("encode evidence gap: %w", err)
	}
	if len(data) > maxEvidenceGapBytes {
		data, err = json.Marshal(EvidenceGap{Tool: gap.Tool, Cause: gap.Cause})
		if err != nil {
			return fmt.Errorf("encode evidence gap: %w", err)
		}
	}
	directory := evidenceGapDir(root)
	if err := ensurePrivateStateDir(directory); err != nil {
		return fmt.Errorf("create evidence gap directory: %w", err)
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return fmt.Errorf("name evidence gap: %w", err)
	}
	path := filepath.Join(directory, evidenceGapPrefix(sessionID)+hex.EncodeToString(suffix[:])+".json")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create evidence gap: %w", err)
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return errors.Join(fmt.Errorf("write evidence gap: %w", err), os.Remove(path))
	}
	return nil
}

// readEvidenceGaps returns the open gaps of a session and their files. A
// damaged marker still counts as a gap without details.
func readEvidenceGaps(root, sessionID string) ([]EvidenceGap, []string, error) {
	directory := evidenceGapDir(root)
	entries, err := boundedio.ReadDirNoSymlink(directory, maxGapDirEntries)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read evidence gaps: %w", err)
	}
	var gaps []EvidenceGap
	var files []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), evidenceGapPrefix(sessionID)) {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		var gap EvidenceGap
		data, err := boundedio.ReadRegularFile(path, maxEvidenceGapBytes)
		if err != nil || json.Unmarshal(data, &gap) != nil || gap.Tool == "" {
			gap = EvidenceGap{Tool: "tool", Cause: "the session state could not be saved"}
		}
		gaps, files = append(gaps, gap), append(files, path)
	}
	return gaps, files, nil
}

// mergeEvidenceGaps records what open gaps still know.
func mergeEvidenceGaps(state SessionState, gaps []EvidenceGap) SessionState {
	for _, gap := range gaps {
		if len(gap.Writes) > 0 {
			state = RecordWriteEvent(state, gap.Writes)
		}
		if gap.Failed != "" {
			state = AppendCommandResult(state, CommandResult{
				Command: gap.Failed, Outcome: runtime.CommandOutcomeFailure, EvidenceEpoch: state.EvidenceEpoch,
			})
		}
		named := EvidenceGap{Tool: gap.Tool, Cause: gap.Cause}
		if len(state.EvidenceGaps) < maxEvidenceGaps && !slices.ContainsFunc(state.EvidenceGaps, func(known EvidenceGap) bool {
			return known.Tool == named.Tool && known.Cause == named.Cause
		}) {
			state.EvidenceGaps = append(slices.Clone(state.EvidenceGaps), named)
		}
	}
	return state
}

func removeEvidenceGapFiles(files []string) {
	for _, file := range files {
		// A marker that stays is merged again, which records nothing new.
		_ = os.Remove(file)
	}
	if len(files) > 0 {
		// Succeeds only once no session has an open gap.
		_ = os.Remove(filepath.Dir(files[0]))
	}
}

// settleEvidenceGaps merges open gaps before a Stop reads the session.
func settleEvidenceGaps(root, sessionID string) error {
	gaps, _, err := readEvidenceGaps(root, sessionID)
	if err != nil || len(gaps) == 0 {
		return err
	}
	_, err = mutateSessionStateResolved(root, sessionID, func(state SessionState) SessionState { return state })
	return err
}

// evidenceGapLine names the lost results a blocked Stop could not use.
func evidenceGapLine(gaps []EvidenceGap) string {
	if len(gaps) == 0 {
		return ""
	}
	tools := make([]string, 0, len(gaps))
	for _, gap := range gaps {
		if !slices.Contains(tools, gap.Tool) {
			tools = append(tools, gap.Tool)
		}
	}
	return "Not recorded: " + strings.Join(tools, ", ") + " result, because " + gaps[0].Cause + ". Run the required commands again."
}

func joinLines(lines ...string) string {
	return strings.Join(slices.DeleteFunc(lines, func(line string) bool { return line == "" }), "\n")
}
