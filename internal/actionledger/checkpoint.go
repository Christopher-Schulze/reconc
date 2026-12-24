package actionledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/actionstate"
	"reconc.dev/reconc/internal/jsonl"
)

const (
	checkpointFileName = "ledger.checkpoint.json"
	checkpointSchema   = "reconc.action-ledger-checkpoint/v1"
	maxCheckpointBytes = 16 << 20
)

type ledgerFileCheckpoint struct {
	Name       string `json:"name"`
	Generation string `json:"generation"`
	Size       int64  `json:"size"`
}

type ledgerCheckpointPayload struct {
	Schema             string                 `json:"schema"`
	RepositoryIdentity string                 `json:"repository_identity"`
	KeyID              string                 `json:"key_id"`
	Head               chainHead              `json:"head"`
	LastRecord         Record                 `json:"last_record"`
	Files              []ledgerFileCheckpoint `json:"files"`
	ActiveRecords      []Record               `json:"active_records"`
	TerminalCallCount  uint64                 `json:"terminal_call_count"`
	TerminalCallDigest string                 `json:"terminal_call_digest"`
}

type ledgerCheckpointEnvelope struct {
	Payload  ledgerCheckpointPayload `json:"payload"`
	Identity string                  `json:"identity"`
}

type ledgerCheckpointCache struct {
	payload              ledgerCheckpointPayload
	checkpointGeneration string
	terminalCallIDs      map[string]struct{}
	// live is the running hash of the first liveSize bytes of the live file as
	// this store verified or wrote them.
	live     hash.Hash
	liveSize int64
}

// extendLiveHash adds what the live file gained since the last checkpoint. A
// rotation starts a new file and a new hash.
func (s *Store) extendLiveHash(previous *ledgerCheckpointCache, files []ledgerFileCheckpoint) (hash.Hash, int64, error) {
	index := slices.IndexFunc(files, func(file ledgerFileCheckpoint) bool { return file.Name == liveFileName })
	if index < 0 {
		return nil, 0, nil
	}
	size := files[index].Size
	sum, from := sha256.New(), int64(0)
	if previous != nil && previous.live != nil && previous.liveSize <= size && len(previous.payload.Files) == len(files) {
		sum, from = previous.live, previous.liveSize
	}
	file, err := os.Open(s.livePath)
	if err != nil {
		return nil, 0, fmt.Errorf("read live action ledger: %w", err)
	}
	copied, copyErr := io.Copy(sum, io.NewSectionReader(file, from, size-from))
	if err := errors.Join(copyErr, file.Close()); err != nil || copied != size-from {
		return nil, 0, errors.Join(fmt.Errorf("hash live action ledger"), err)
	}
	return sum, size, nil
}

func (s *Store) checkpointFromRecords(
	records []Record,
	head *chainHead,
) (ledgerCheckpointPayload, []CallStatus, map[string]struct{}, error) {
	if len(records) == 0 || head == nil {
		return ledgerCheckpointPayload{}, nil, nil, fmt.Errorf("action ledger checkpoint requires a retained chain")
	}
	statuses, err := BuildCallStatuses(records)
	if err != nil {
		return ledgerCheckpointPayload{}, nil, nil, err
	}
	active := make(map[string]bool, len(statuses))
	terminal := make([]CallStatus, 0, len(statuses))
	terminalCallIDs := make(map[string]struct{}, len(statuses))
	for _, status := range statuses {
		if status.TerminalComplete {
			terminal = append(terminal, status)
			terminalCallIDs[status.CallID] = struct{}{}
		} else {
			active[status.CallID] = true
		}
	}
	activeRecords := make([]Record, 0, len(records))
	for _, record := range records {
		if active[record.Call.CallID] {
			activeRecords = append(activeRecords, record)
		}
	}
	sort.Slice(terminal, func(i, j int) bool { return terminal[i].LastSequence < terminal[j].LastSequence })
	terminalDigest := ""
	for _, status := range terminal {
		terminalDigest = advanceTerminalDigest(terminalDigest, status.CallID)
	}
	return ledgerCheckpointPayload{
		Schema: checkpointSchema, RepositoryIdentity: s.storage.RepositoryIdentity(),
		Head: *head, LastRecord: records[len(records)-1],
		ActiveRecords: activeRecords, TerminalCallCount: uint64(len(terminal)),
		TerminalCallDigest: terminalDigest,
	}, statuses, terminalCallIDs, nil
}

func (s *Store) advanceCheckpoint(
	current ledgerCheckpointPayload,
	terminalCallIDs map[string]struct{},
	sealed []Record,
) (ledgerCheckpointPayload, []CallStatus, []string, error) {
	for _, record := range sealed {
		if _, terminal := terminalCallIDs[record.Call.CallID]; terminal {
			return ledgerCheckpointPayload{}, nil, nil, fmt.Errorf("action ledger call %s has an event after its terminal event", record.Call.CallID)
		}
		next, err := advanceChainHead(current.Head, record)
		if err != nil {
			return ledgerCheckpointPayload{}, nil, nil, err
		}
		current.Head = next
	}
	activeRecords := append(append([]Record(nil), current.ActiveRecords...), sealed...)
	statuses, err := BuildCallStatuses(activeRecords)
	if err != nil {
		return ledgerCheckpointPayload{}, nil, nil, err
	}
	completed := make([]CallStatus, 0, 1)
	completedCallIDs := make([]string, 0, 1)
	for _, status := range statuses {
		if status.TerminalComplete {
			completed = append(completed, status)
			completedCallIDs = append(completedCallIDs, status.CallID)
		}
	}
	if len(completed) > 0 {
		sort.Slice(completed, func(i, j int) bool { return completed[i].LastSequence < completed[j].LastSequence })
		for _, status := range completed {
			current.TerminalCallCount++
			current.TerminalCallDigest = advanceTerminalDigest(current.TerminalCallDigest, status.CallID)
		}
		activeRecords = slices.DeleteFunc(activeRecords, func(record Record) bool {
			return slices.Contains(completedCallIDs, record.Call.CallID)
		})
	}
	current.LastRecord = sealed[len(sealed)-1]
	current.ActiveRecords = activeRecords
	current.Files = nil
	return current, statuses, completedCallIDs, nil
}

// A blocked pre-decision can complete a call without budgets, but its budget
// reservation and denial may still follow. Revalidate retained evidence rather
// than treating the compact terminal index as the lifecycle authority.
func (s *Store) checkpointWithTerminalBudget(sealed []Record) (ledgerCheckpointPayload, []CallStatus, map[string]struct{}, error) {
	records, head, _, err := s.loadVerifiedLocked()
	if err != nil {
		return ledgerCheckpointPayload{}, nil, nil, err
	}
	accepted := make(map[string]bool)
	for _, record := range append(slices.Clip(records), sealed...) {
		accepted[record.Call.CallID] = accepted[record.Call.CallID] || record.Event == EventRequestAccepted
	}
	if head == nil {
		return ledgerCheckpointPayload{}, nil, nil, fmt.Errorf("terminal budget continuation lacks a detached head")
	}
	next := *head
	for _, record := range sealed {
		if !accepted[record.Call.CallID] {
			return ledgerCheckpointPayload{}, nil, nil, fmt.Errorf("terminal budget continuation lacks retained request acceptance")
		}
		if next, err = advanceChainHead(next, record); err != nil {
			return ledgerCheckpointPayload{}, nil, nil, err
		}
	}
	return s.checkpointFromRecords(append(records, sealed...), &next)
}

func advanceTerminalDigest(previous, callID string) string {
	digest := sha256.New()
	_, _ = digest.Write([]byte(previous))
	_, _ = digest.Write([]byte{0})
	_, _ = digest.Write([]byte(callID))
	return hex.EncodeToString(digest.Sum(nil))
}

func (s *Store) fastCheckpointLocked() (ledgerCheckpointPayload, map[string]struct{}, bool) {
	if s.checkpoint == nil {
		return ledgerCheckpointPayload{}, nil, false
	}
	if err := s.storage.ValidateJSONLFile(s.checkpointPath, maxCheckpointBytes); err != nil {
		return ledgerCheckpointPayload{}, nil, false
	}
	generation, err := actionstate.FileGeneration(s.checkpointPath)
	if err != nil || generation != s.checkpoint.checkpointGeneration {
		return ledgerCheckpointPayload{}, nil, false
	}
	currentFiles, err := s.currentLedgerFileCheckpoints()
	if err != nil || len(currentFiles) != len(s.checkpoint.payload.Files) {
		return ledgerCheckpointPayload{}, nil, false
	}
	for index, expected := range s.checkpoint.payload.Files {
		if currentFiles[index] != expected {
			return ledgerCheckpointPayload{}, nil, false
		}
	}
	payload := s.checkpoint.payload
	payload.Files = append([]ledgerFileCheckpoint(nil), payload.Files...)
	payload.ActiveRecords = append([]Record(nil), payload.ActiveRecords...)
	return payload, s.checkpoint.terminalCallIDs, true
}

// adoptCheckpointLocked follows a chain that another gateway of this
// repository continued. The other writer's checkpoint is authenticated with the
// identity key and binds the exact generation of every ledger file, so the
// history before the known tail is as it left it. Only the records after that
// tail need verification. Everything else, such as a rotation in between,
// returns false and leads to the full verification.
func (s *Store) adoptCheckpointLocked() (ledgerCheckpointPayload, map[string]struct{}, bool) {
	refused := func() (ledgerCheckpointPayload, map[string]struct{}, bool) {
		return ledgerCheckpointPayload{}, nil, false
	}
	if s.checkpoint == nil {
		return refused()
	}
	known := s.checkpoint.payload
	body, err := s.storage.ReadPrivateFile(checkpointFileName, maxCheckpointBytes)
	if err != nil {
		return refused()
	}
	written, err := s.authenticCheckpoint(body)
	if err != nil || written.Head.LastSequence <= known.Head.LastSequence {
		return refused()
	}
	files, err := s.currentLedgerFileCheckpoints()
	if err != nil || !slices.Equal(files, written.Files) || len(files) != len(known.Files) {
		return refused()
	}
	var knownLiveSize int64
	for index, file := range files {
		switch file.Name {
		case liveFileName:
			knownLiveSize = known.Files[index].Size
		case headFileName:
		default:
			if known.Files[index] != file {
				return refused()
			}
		}
	}
	live, err := s.storage.ReadPrivateFile(liveFileName, MaxLiveBytes)
	if err != nil || knownLiveSize <= 0 || int64(len(live)) <= knownLiveSize ||
		live[knownLiveSize-1] != '\n' || live[len(live)-1] != '\n' {
		return refused()
	}
	// The other writer trusts the change time of the file. What this store knows
	// of it is compared itself.
	prefix := sha256.Sum256(live[:knownLiveSize])
	if s.checkpoint.live == nil || s.checkpoint.liveSize != knownLiveSize || !bytes.Equal(prefix[:], s.checkpoint.live.Sum(nil)) {
		return refused()
	}
	added := make([]Record, 0, 8)
	for _, line := range bytes.Split(live[knownLiveSize:len(live)-1], []byte{'\n'}) {
		record, err := Decode(line)
		if err != nil || record.Call.RepositoryIdentity != s.storage.RepositoryIdentity() {
			return refused()
		}
		added = append(added, record)
	}
	if err := s.validateRecordKeyGeneration(added); err != nil {
		return refused()
	}
	payload, _, completedCallIDs, err := s.advanceCheckpoint(known, s.checkpoint.terminalCallIDs, added)
	if err != nil || payload.Head != written.Head {
		return refused()
	}
	generation, err := actionstate.FileGeneration(s.checkpointPath)
	if err != nil {
		return refused()
	}
	payload.Files = files
	for _, callID := range completedCallIDs {
		s.checkpoint.terminalCallIDs[callID] = struct{}{}
	}
	_, _ = s.checkpoint.live.Write(live[knownLiveSize:])
	s.checkpoint = &ledgerCheckpointCache{
		payload: payload, checkpointGeneration: generation, terminalCallIDs: s.checkpoint.terminalCallIDs,
		live: s.checkpoint.live, liveSize: int64(len(live)),
	}
	return s.fastCheckpointLocked()
}

func (s *Store) authenticCheckpoint(body []byte) (ledgerCheckpointPayload, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var envelope ledgerCheckpointEnvelope
	if err := decoder.Decode(&envelope); err != nil {
		return ledgerCheckpointPayload{}, err
	}
	payload, err := json.Marshal(envelope.Payload)
	if err != nil {
		return ledgerCheckpointPayload{}, err
	}
	err = s.storage.WithIdentity(func(key *actionstate.IdentityKey) error {
		if envelope.Payload.Schema != checkpointSchema || envelope.Payload.KeyID != key.ID() ||
			envelope.Payload.RepositoryIdentity != s.storage.RepositoryIdentity() ||
			envelope.Identity != key.Identity(action.DomainLedger, []byte(checkpointSchema), payload) {
			return fmt.Errorf("action ledger checkpoint authentication failed")
		}
		return nil
	})
	return envelope.Payload, err
}

func (s *Store) publishCheckpointLocked(
	payload ledgerCheckpointPayload,
	terminalCallIDs map[string]struct{},
	completedCallIDs []string,
) error {
	files, err := s.currentLedgerFileCheckpoints()
	if err != nil {
		return err
	}
	payload.Files = files
	body, err := s.encodeCheckpoint(payload)
	if err != nil {
		return err
	}
	if err := s.storage.PublishPrivateFileOrdered(checkpointFileName, body); err != nil {
		return fmt.Errorf("publish action ledger checkpoint: %w", err)
	}
	generation, err := actionstate.FileGeneration(s.checkpointPath)
	if err != nil {
		return fmt.Errorf("observe action ledger checkpoint generation: %w", err)
	}
	if terminalCallIDs == nil {
		terminalCallIDs = make(map[string]struct{})
	}
	for _, callID := range completedCallIDs {
		terminalCallIDs[callID] = struct{}{}
	}
	live, liveSize, err := s.extendLiveHash(s.checkpoint, files)
	if err != nil {
		return err
	}
	s.checkpoint = &ledgerCheckpointCache{
		payload: payload, checkpointGeneration: generation, terminalCallIDs: terminalCallIDs,
		live: live, liveSize: liveSize,
	}
	return nil
}

func (s *Store) currentLedgerFileCheckpoints() ([]ledgerFileCheckpoint, error) {
	paths, err := jsonl.PathsOldestFirst(s.livePath, s.policy.MaxArchives)
	if err != nil {
		return nil, err
	}
	paths = append(paths, s.headPath)
	files := make([]ledgerFileCheckpoint, 0, len(paths))
	for _, path := range paths {
		name := filepath.Base(path)
		checkpoint, err := s.fileCheckpoint(path, name)
		if err != nil {
			return nil, err
		}
		files = append(files, checkpoint)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

func (s *Store) fileCheckpoint(path, name string) (ledgerFileCheckpoint, error) {
	maximum := s.policy.MaxBytes
	if name == headFileName {
		maximum = maxHeadBytes
	}
	if err := s.storage.ValidateJSONLFile(path, maximum); err != nil {
		return ledgerFileCheckpoint{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return ledgerFileCheckpoint{}, err
	}
	generation, err := actionstate.FileGeneration(path)
	if err != nil {
		return ledgerFileCheckpoint{}, err
	}
	return ledgerFileCheckpoint{Name: name, Generation: generation, Size: info.Size()}, nil
}

func (s *Store) encodeCheckpoint(payload ledgerCheckpointPayload) ([]byte, error) {
	payload.Schema = checkpointSchema
	payload.RepositoryIdentity = s.storage.RepositoryIdentity()
	var identity string
	if err := s.storage.WithIdentity(func(key *actionstate.IdentityKey) error {
		payload.KeyID = key.ID()
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		identity = key.Identity(action.DomainLedger, []byte(checkpointSchema), body)
		return nil
	}); err != nil {
		return nil, err
	}
	body, err := json.Marshal(ledgerCheckpointEnvelope{Payload: payload, Identity: identity})
	if err != nil {
		return nil, err
	}
	body = append(body, '\n')
	if len(body) > maxCheckpointBytes {
		return nil, fmt.Errorf("action ledger checkpoint exceeds %d bytes", maxCheckpointBytes)
	}
	return body, nil
}
