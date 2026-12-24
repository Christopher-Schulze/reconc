package actionledger

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/actionstate"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/jsonl"
)

const (
	liveFileName        = "ledger.jsonl"
	lockFileName        = "ledger.lock"
	transactionFileName = "ledger-transaction.json"
	transactionBackup   = "ledger-transaction-backup"
	appendLockTimeout   = 10 * time.Second
	// maxTransactionRecords bounds the events of one transaction, and with it
	// the records recovery may add to the detached head at once.
	maxTransactionRecords = 16
	directoryReadTries    = 20
	directoryRetryDelay   = 5 * time.Millisecond
)

var errRecordAlreadyCommitted = errors.New("action ledger record is already committed")

type checkpointSynchronizationHooks struct {
	beforeAppendLock func()
}

type Store struct {
	storage        actionstate.PrivateProjectStorage
	directory      string
	livePath       string
	headPath       string
	checkpointPath string
	layout         jsonl.Layout
	policy         jsonl.Policy
	publishHead    func(string, []byte) error
	// appendMu serializes in-process append and recovery before either path
	// acquires the cross-process JSONL lock or accesses the checkpoint cache.
	appendMu        sync.Mutex
	checkpoint      *ledgerCheckpointCache
	checkpointHooks checkpointSynchronizationHooks
}

func OpenStore(storage actionstate.PrivateProjectStorage) (*Store, error) {
	if err := storage.Validate(); err != nil {
		return nil, fmt.Errorf("open action ledger storage: %w", err)
	}
	directory := storage.ActionDirectory()
	live := filepath.Join(directory, liveFileName)
	store := &Store{
		storage: storage, directory: directory, livePath: live,
		headPath:       filepath.Join(directory, headFileName),
		checkpointPath: filepath.Join(directory, checkpointFileName),
		layout: jsonl.Layout{
			LockPath:      filepath.Join(directory, lockFileName),
			JournalPath:   filepath.Join(directory, transactionFileName),
			BackupPrefix:  filepath.Join(directory, transactionBackup),
			DirectoryMode: 0o700, FileMode: 0o600, JournalMode: 0o600,
			LockTimeout: appendLockTimeout, Security: storage,
		},
		policy: jsonl.Policy{MaxBytes: MaxLiveBytes, MaxArchives: MaxArchives},
		// Head and checkpoint are published only inside transaction commits.
		publishHead: storage.PublishPrivateFileOrdered,
	}
	return store, nil
}

// ExistingState reports whether the private project contains material ledger
// state. It never creates a lock or repairs missing state.
func (s *Store) ExistingState(ctx context.Context) (bool, error) {
	if s == nil || ctx == nil {
		return false, ledgerError(action.ReasonLedgerUnavailable, "action ledger store is required", nil)
	}
	if err := s.storage.Validate(); err != nil {
		return false, ledgerError(action.ReasonLedgerUnavailable, "validate action ledger storage", err)
	}
	lock, err := s.validateExistingLock(ctx)
	if err != nil {
		return false, err
	}
	if lock {
		return s.existingStateLocked(ctx)
	}
	material, observedLock, err := s.inspectExistingState()
	if err != nil {
		if retryLock, lockErr := s.validateExistingLock(ctx); lockErr != nil {
			return false, lockErr
		} else if retryLock {
			return s.existingStateLocked(ctx)
		}
		return false, err
	}
	if observedLock {
		return s.existingStateLocked(ctx)
	}
	if material {
		return false, ledgerError(action.ReasonLedgerCorrupt, "action ledger material exists without its lock file", nil)
	}
	return false, nil
}

func (s *Store) existingStateLocked(ctx context.Context) (bool, error) {
	material := false
	err := jsonl.WithExistingLayoutLockContext(ctx, s.livePath, s.layout, func() error {
		var inspectErr error
		material, _, inspectErr = s.inspectExistingState()
		return inspectErr
	})
	if err != nil {
		var typed *Error
		if errors.As(err, &typed) {
			return false, err
		}
		return false, ledgerError(action.ReasonLedgerUnavailable, "inspect locked action ledger state", err)
	}
	return material, nil
}

func (s *Store) inspectExistingState() (material bool, lock bool, resultErr error) {
	entries, err := s.readActionDirectorySnapshot()
	if err != nil {
		return false, false, ledgerError(action.ReasonLedgerUnavailable, "inspect action ledger directory", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "ledger") {
			continue
		}
		if !allowedLedgerEntry(name, true, s.policy.MaxArchives) {
			return false, false, ledgerError(action.ReasonLedgerCorrupt, "unexpected action ledger entry "+name, nil)
		}
		if name == lockFileName {
			lock = true
			continue
		}
		material = true
	}
	return material, lock, nil
}

func (s *Store) readActionDirectorySnapshot() ([]os.DirEntry, error) {
	var err error
	for attempt := 0; attempt < directoryReadTries; attempt++ {
		var entries []os.DirEntry
		entries, err = boundedio.ReadDirNoSymlink(s.directory, 4096)
		if err == nil || !errors.Is(err, boundedio.ErrDirectorySnapshotChanged) {
			return entries, err
		}
		if attempt+1 < directoryReadTries {
			time.Sleep(directoryRetryDelay)
		}
	}
	return nil, err
}

func (s *Store) validateExistingLock(ctx context.Context) (bool, error) {
	info, err := os.Lstat(s.layout.LockPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, ledgerError(action.ReasonLedgerCorrupt, "action ledger lock must be a non-symlink regular file", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != s.layout.FileMode.Perm() {
		return false, ledgerError(action.ReasonLedgerCorrupt, fmt.Sprintf(
			"action ledger lock has mode %o; want %o", info.Mode().Perm(), s.layout.FileMode.Perm(),
		), nil)
	}
	securityErr := s.storage.ValidateJSONLFile(s.layout.LockPath, 4<<10)
	if securityErr == nil {
		return true, nil
	}
	waitErr := jsonl.WithExistingLayoutLockContext(ctx, s.livePath, s.layout, func() error {
		return nil
	})
	if waitErr == nil {
		return true, nil
	}
	if retryErr := s.storage.ValidateJSONLFile(s.layout.LockPath, 4<<10); retryErr == nil {
		return true, nil
	} else {
		return false, ledgerError(
			action.ReasonLedgerCorrupt, "validate private action ledger lock",
			errors.Join(securityErr, waitErr, retryErr),
		)
	}
}

// Append records one event and returns it sealed.
func (s *Store) Append(ctx context.Context, record Record) (Record, error) {
	sealed, err := s.AppendAll(ctx, []Record{record})
	if err != nil {
		return Record{}, err
	}
	return sealed[len(sealed)-1], nil
}

// AppendAll records consecutive events in one durable transaction: all of
// them become part of the chain, or none does. Events that no outside effect
// separates belong into one transaction, because each one costs its own
// journal, detached head, checkpoint, and full disk sync.
func (s *Store) AppendAll(ctx context.Context, records []Record) ([]Record, error) {
	if s == nil || ctx == nil {
		return nil, ledgerError(action.ReasonLedgerUnavailable, "action ledger store and context are required", nil)
	}
	if len(records) == 0 || len(records) > maxTransactionRecords {
		return nil, ledgerError(action.ReasonLedgerCorrupt, "action ledger transaction record count is invalid", nil)
	}
	if err := s.storage.Validate(); err != nil {
		return nil, ledgerError(action.ReasonLedgerUnavailable, "validate action ledger storage", err)
	}
	lock, err := s.validateExistingLock(ctx)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		if record.Call.RepositoryIdentity != s.storage.RepositoryIdentity() {
			return nil, ledgerError(action.ReasonLedgerCorrupt, "action ledger record repository identity does not match its storage", nil)
		}
	}
	if err := s.validateRecordKeyGeneration(records); err != nil {
		return nil, ledgerError(action.ReasonLedgerCorrupt, "validate action ledger identity generation", err)
	}
	if s.checkpointHooks.beforeAppendLock != nil {
		s.checkpointHooks.beforeAppendLock()
	}
	s.appendMu.Lock()
	defer s.appendMu.Unlock()
	if len(records) > 1 {
		// Recovery accepts a missing detached head only for a chain of exactly
		// one record, so the first event of a ledger is its own transaction.
		started := lock
		if started {
			_, headErr := os.Lstat(s.headPath)
			started = headErr == nil
		}
		if !started {
			first, err := s.appendLocked(ctx, records[:1])
			if err != nil {
				return nil, err
			}
			rest, err := s.appendLocked(ctx, records[1:])
			return append(first, rest...), err
		}
	}
	return s.appendLocked(ctx, records)
}

func (s *Store) appendLocked(ctx context.Context, records []Record) ([]Record, error) {
	var sealed []Record
	var nextCheckpoint ledgerCheckpointPayload
	var terminalCallIDs map[string]struct{}
	var completedCallIDs []string
	prepare := func() ([][]byte, error) {
		if err := s.validateStablePathsAfterRecovery(); err != nil {
			return nil, wrapLedgerError(action.ReasonLedgerUnavailable, "validate action ledger paths before append", err)
		}
		checkpoint, terminalIDs, err := s.loadAppendCheckpointLocked()
		if err != nil {
			return nil, wrapLedgerError(action.ReasonLedgerCorrupt, "verify action ledger before append", err)
		}
		terminalCallIDs = terminalIDs
		sequence := uint64(1)
		previous := ""
		if checkpoint.Schema != "" {
			last := checkpoint.LastRecord
			sequence = last.Sequence + 1
			previous = last.Digest
			if checkpoint.Head.LastSequence != last.Sequence || checkpoint.Head.LastDigest != last.Digest {
				return nil, ledgerError(action.ReasonLedgerCorrupt, "action ledger detached head does not match the retained tail", nil)
			}
			if len(records) == 1 && sameRecordInput(last, records[0]) {
				sealed = []Record{last}
				return nil, errRecordAlreadyCommitted
			}
		}
		bodies := make([][]byte, len(records))
		sealed = make([]Record, len(records))
		size := 0
		terminalBudget := false
		for index, record := range records {
			sealed[index], bodies[index], err = Seal(record, sequence, previous)
			if err != nil {
				return nil, ledgerError(action.ReasonLedgerCorrupt, "seal action ledger record", err)
			}
			sequence, previous = sequence+1, sealed[index].Digest
			size += len(bodies[index]) + 1
			_, terminal := terminalCallIDs[record.Call.CallID]
			terminalBudget = terminalBudget || terminal && record.Event == EventBudgetTransition
		}
		var statuses []CallStatus
		switch {
		case checkpoint.Schema == "":
			head := newChainHead(sealed[0])
			for _, record := range sealed[1:] {
				if head, err = advanceChainHead(head, record); err != nil {
					return nil, ledgerError(action.ReasonLedgerCorrupt, "advance action ledger detached head", err)
				}
			}
			nextCheckpoint, statuses, terminalCallIDs, err = s.checkpointFromRecords(sealed, &head)
		case terminalBudget:
			nextCheckpoint, statuses, terminalCallIDs, err = s.checkpointWithTerminalBudget(sealed)
		default:
			nextCheckpoint, statuses, completedCallIDs, err = s.advanceCheckpoint(checkpoint, terminalCallIDs, sealed)
		}
		if err != nil {
			return nil, ledgerError(action.ReasonLedgerCorrupt, "validate action ledger lifecycle before append", err)
		}
		if err := s.protectActiveCallsFromRotation(size, sealed[len(sealed)-1].Timestamp, nextCheckpoint.ActiveRecords, statuses); err != nil {
			return nil, err
		}
		return bodies, nil
	}
	commit := func() error {
		if nextCheckpoint.Schema == "" {
			return s.commitHeadLocked()
		}
		return s.commitCheckpointLocked(nextCheckpoint, terminalCallIDs, completedCallIDs)
	}
	if err := jsonl.AppendRecordsTransactionContextWithLayout(
		ctx, s.livePath, s.policy, s.layout, prepare, commit,
	); err != nil {
		if errors.Is(err, errRecordAlreadyCommitted) {
			return sealed, nil
		}
		var typed *Error
		if errors.As(err, &typed) {
			return nil, err
		}
		return nil, ledgerError(action.ReasonLedgerUnavailable, "append action ledger", err)
	}
	return sealed, nil
}

// abandonedCallAge is longer than any call can live: the action state admits a
// call identity only within this time of its issuance, and every approval wait
// and timeout of a call ends earlier. A call that is still open after it lost
// its gateway, so no event can follow that needs its retained beginning.
const abandonedCallAge = actionstate.CallIdentityAdmissionWindow + actionstate.CallIdentityClockSkew

func (s *Store) protectActiveCallsFromRotation(
	size int,
	now string,
	activeRecords []Record,
	statuses []CallStatus,
) error {
	info, err := os.Lstat(s.livePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ledgerError(action.ReasonLedgerUnavailable, "inspect live action ledger before rotation", err)
	}
	if info.Size()+int64(size) <= s.policy.MaxBytes {
		return nil
	}
	droppedThrough, err := s.oldestArchiveLastSequence()
	if err != nil || droppedThrough == 0 {
		return err
	}
	for _, status := range statuses {
		if !status.TerminalComplete && status.FirstSequence <= droppedThrough &&
			!abandonedCall(status.CallID, activeRecords, now) {
			return ledgerError(
				action.ReasonLedgerUnavailable,
				fmt.Sprintf("action ledger rotation would prune active call %s through sequence %d", status.CallID, droppedThrough),
				nil,
			)
		}
	}
	return nil
}

func abandonedCall(callID string, activeRecords []Record, now string) bool {
	appendedAt, err := time.Parse(time.RFC3339Nano, now)
	if err != nil {
		return false
	}
	for index := len(activeRecords) - 1; index >= 0; index-- {
		if activeRecords[index].Call.CallID == callID {
			last, err := time.Parse(time.RFC3339Nano, activeRecords[index].Timestamp)
			return err == nil && appendedAt.Sub(last) > abandonedCallAge
		}
	}
	return false
}

func (s *Store) oldestArchiveLastSequence() (uint64, error) {
	name := ledgerFileName(s.policy.MaxArchives)
	body, err := s.storage.ReadPrivateFile(name, MaxLiveBytes)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, ledgerError(action.ReasonLedgerUnavailable, "read oldest action ledger archive before rotation", err)
	}
	if len(body) == 0 || body[len(body)-1] != '\n' {
		return 0, ledgerError(action.ReasonLedgerCorrupt, "oldest action ledger archive has a partial tail", nil)
	}
	trimmed := body[:len(body)-1]
	if separator := bytes.LastIndexByte(trimmed, '\n'); separator >= 0 {
		trimmed = trimmed[separator+1:]
	}
	record, err := Decode(trimmed)
	if err != nil {
		return 0, ledgerError(action.ReasonLedgerCorrupt, "decode oldest action ledger archive tail", err)
	}
	return record.Sequence, nil
}

func sameRecordInput(sealed, candidate Record) bool {
	clearEnvelope := func(record *Record) {
		record.Schema = ""
		record.FormatVersion = ""
		record.ChainVersion = ""
		record.Sequence = 0
		record.PreviousDigest = ""
		record.Digest = ""
	}
	clearEnvelope(&sealed)
	clearEnvelope(&candidate)
	return reflect.DeepEqual(sealed, candidate)
}

func (s *Store) validateRecordKeyGeneration(records []Record) error {
	return s.storage.WithIdentity(func(key *actionstate.IdentityKey) error {
		for _, record := range records {
			if err := recordKeyGenerationError(key, record); err != nil {
				return err
			}
		}
		return nil
	})
}

// recordKeyGenerationError checks that every keyed identity of record was
// derived with key's generation.
func recordKeyGenerationError(key *actionstate.IdentityKey, record Record) error {
	identities := []string{
		record.Call.RequestIdentity, record.Call.RepositoryIdentity, record.Call.ServerFingerprint,
		record.Call.RunIdentity, record.Call.SessionIdentity, record.Call.ContextIdentity,
	}
	if record.Call.Tool.Mode == action.LedgerKeyedName {
		identities = append(identities, record.Call.Tool.Value)
	}
	for _, field := range record.SelectedFields {
		identities = append(identities, field.PointerIdentity, field.ValueIdentity)
	}
	if record.Budget != nil {
		identities = append(identities, record.Budget.StateVersion)
		if record.Budget.ReservationIdentity != "absent" {
			identities = append(identities, record.Budget.ReservationIdentity)
		}
	}
	if record.Dispatch != nil {
		if record.Dispatch.ReservationIdentity != "absent" {
			identities = append(identities, record.Dispatch.ReservationIdentity)
		}
	}
	for _, identity := range identities {
		if identity == "" {
			continue
		}
		keyID, valid := action.KeyedIdentityKeyID(identity)
		if !valid || keyID != key.ID() {
			return fmt.Errorf("action ledger record mixes identity-key generations")
		}
	}
	return nil
}

func (s *Store) Recover(ctx context.Context) error {
	if s == nil || ctx == nil {
		return ledgerError(action.ReasonLedgerUnavailable, "action ledger store and context are required", nil)
	}
	if err := s.storage.Validate(); err != nil {
		return ledgerError(action.ReasonLedgerUnavailable, "validate action ledger storage", err)
	}
	if _, err := s.validateExistingLock(ctx); err != nil {
		return err
	}
	s.appendMu.Lock()
	defer s.appendMu.Unlock()
	err := jsonl.ReadSnapshotContextWithLayout(
		ctx, s.livePath, s.layout, s.commitHeadLocked, s.validateStablePathsAfterRecovery,
	)
	if err == nil {
		return nil
	}
	var typed *Error
	if errors.As(err, &typed) {
		return err
	}
	return ledgerError(action.ReasonLedgerUnavailable, "recover action ledger", err)
}

func (s *Store) commitHeadLocked() error {
	records, err := s.loadRecordsLocked()
	if err != nil {
		return wrapLedgerError(action.ReasonLedgerCorrupt, "read retained action ledger for detached-head commit", err)
	}
	if len(records) == 0 {
		return ledgerError(action.ReasonLedgerCorrupt, "cannot commit a detached head without a retained record", nil)
	}
	last := records[len(records)-1]
	head, err := s.loadHead()
	if err != nil {
		return wrapLedgerError(action.ReasonLedgerCorrupt, "read detached head for commit", err)
	}
	if head != nil && head.LastSequence == last.Sequence && head.LastDigest == last.Digest {
		verifiedRecords, verifiedHead, _, verifyErr := s.loadVerifiedLocked()
		if verifyErr != nil {
			return wrapLedgerError(action.ReasonLedgerCorrupt, "verify retained action ledger for checkpoint rebuild", verifyErr)
		}
		return s.rebuildCheckpointLocked(verifiedRecords, verifiedHead)
	}
	var next chainHead
	if head == nil {
		if last.Sequence != 1 || len(records) != 1 {
			return ledgerError(action.ReasonLedgerCorrupt, "action ledger detached head is missing for an existing chain", nil)
		}
		next = newChainHead(last)
	} else {
		if last.Sequence <= head.LastSequence || last.Sequence-head.LastSequence > maxTransactionRecords ||
			last.Sequence-head.LastSequence > uint64(len(records)) {
			return ledgerError(action.ReasonLedgerCorrupt, "action ledger detached head does not precede the retained tail", nil)
		}
		next = *head
		for _, record := range records[uint64(len(records))-(last.Sequence-head.LastSequence):] {
			if next, err = advanceChainHead(next, record); err != nil {
				return ledgerError(action.ReasonLedgerCorrupt, "advance action ledger detached head", err)
			}
		}
	}
	body, err := encodeChainHead(next)
	if err != nil {
		return ledgerError(action.ReasonLedgerCorrupt, "encode action ledger detached head", err)
	}
	if s.publishHead == nil {
		return ledgerError(action.ReasonLedgerUnavailable, "action ledger detached-head publisher is unavailable", nil)
	}
	if err := s.publishHead(headFileName, body); err != nil {
		return ledgerError(action.ReasonLedgerUnavailable, "publish action ledger detached head", err)
	}
	verifiedRecords, verifiedHead, _, err := s.loadVerifiedLocked()
	if err != nil {
		return wrapLedgerError(action.ReasonLedgerCorrupt, "verify retained action ledger after detached-head commit", err)
	}
	return s.rebuildCheckpointLocked(verifiedRecords, verifiedHead)
}

func (s *Store) loadAppendCheckpointLocked() (
	ledgerCheckpointPayload,
	map[string]struct{},
	error,
) {
	if checkpoint, terminalCallIDs, ok := s.fastCheckpointLocked(); ok {
		return checkpoint, terminalCallIDs, nil
	}
	if checkpoint, terminalCallIDs, ok := s.adoptCheckpointLocked(); ok {
		return checkpoint, terminalCallIDs, nil
	}
	records, head, _, err := s.loadVerifiedLocked()
	if err != nil || len(records) == 0 {
		return ledgerCheckpointPayload{}, nil, err
	}
	checkpoint, _, terminalCallIDs, err := s.checkpointFromRecords(records, head)
	return checkpoint, terminalCallIDs, err
}

func (s *Store) commitCheckpointLocked(
	checkpoint ledgerCheckpointPayload,
	terminalCallIDs map[string]struct{},
	completedCallIDs []string,
) error {
	body, err := encodeChainHead(checkpoint.Head)
	if err != nil {
		return ledgerError(action.ReasonLedgerCorrupt, "encode action ledger detached head", err)
	}
	if s.publishHead == nil {
		return ledgerError(action.ReasonLedgerUnavailable, "action ledger detached-head publisher is unavailable", nil)
	}
	if err := s.publishHead(headFileName, body); err != nil {
		return ledgerError(action.ReasonLedgerUnavailable, "publish action ledger detached head", err)
	}
	if err := s.publishCheckpointLocked(checkpoint, terminalCallIDs, completedCallIDs); err != nil {
		return ledgerError(action.ReasonLedgerUnavailable, "publish action ledger checkpoint", err)
	}
	return nil
}

func (s *Store) rebuildCheckpointLocked(records []Record, head *chainHead) error {
	checkpoint, _, terminalCallIDs, err := s.checkpointFromRecords(records, head)
	if err != nil {
		return ledgerError(action.ReasonLedgerCorrupt, "build action ledger checkpoint", err)
	}
	if err := s.publishCheckpointLocked(checkpoint, terminalCallIDs, nil); err != nil {
		return ledgerError(action.ReasonLedgerUnavailable, "publish action ledger checkpoint", err)
	}
	return nil
}

func (s *Store) loadHead() (*chainHead, error) {
	body, err := s.storage.ReadPrivateFile(headFileName, maxHeadBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ledgerError(action.ReasonLedgerUnavailable, "read action ledger detached head", err)
	}
	head, err := decodeChainHead(body)
	if err != nil {
		return nil, ledgerError(action.ReasonLedgerCorrupt, "decode action ledger detached head", err)
	}
	if head.RepositoryIdentity != s.storage.RepositoryIdentity() {
		return nil, ledgerError(action.ReasonLedgerCorrupt, "action ledger detached head repository identity drifted", nil)
	}
	return &head, nil
}

func ledgerFileName(index int) string {
	if index == 0 {
		return liveFileName
	}
	return fmt.Sprintf("%s.%d", liveFileName, index)
}

func allowedLedgerEntry(name string, transactionFiles bool, maxArchives int) bool {
	switch name {
	case liveFileName, headFileName, checkpointFileName, lockFileName:
		return true
	case transactionFileName:
		return transactionFiles
	}
	if _, ok := boundedLedgerIndex(name, liveFileName+".", 1, maxArchives); ok {
		return true
	}
	_, ok := boundedLedgerIndex(name, transactionBackup+".", 0, maxArchives)
	return transactionFiles && ok
}

func boundedLedgerIndex(name, prefix string, minimum, maximum int) (int, bool) {
	if maximum < minimum || !strings.HasPrefix(name, prefix) {
		return 0, false
	}
	suffix := strings.TrimPrefix(name, prefix)
	if suffix == "" || len(suffix) > 1 && suffix[0] == '0' {
		return 0, false
	}
	value := 0
	for index := 0; index < len(suffix); index++ {
		character := suffix[index]
		if character < '0' || character > '9' {
			return 0, false
		}
		digit := int(character - '0')
		if value > (maximum-digit)/10 {
			return 0, false
		}
		value = value*10 + digit
	}
	return value, value >= minimum && value <= maximum
}
