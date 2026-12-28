package commandproof

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/privatefs"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/workstate"
)

// worktreeStartPrefix separates start records from receipts in one directory,
// so both share one retention class.
const worktreeStartPrefix = retention.WorktreeStartPrefix

// MaxReceiptFiles bounds the entries one receipt directory may hold.
const MaxReceiptFiles = maxProofFiles

// ErrWorktreeProofTooLarge means that the changed paths do not fit in a receipt.
var ErrWorktreeProofTooLarge = errors.New("worktree proof is too large")

// WorktreeStart is the content observed before a host runs a command. The post
// event of the same call turns it into a receipt or discards it.
type WorktreeStart struct {
	Command string `json:"command"`
	// Located is the command spelled from the repository root.
	Located   string          `json:"located"`
	Epoch     uint64          `json:"epoch"`
	State     workstate.State `json:"state"`
	StartedAt time.Time       `json:"started_at"`
	// Ambiguous marks a key that a second start reused before the first ended.
	Ambiguous bool `json:"ambiguous,omitempty"`
}

// WorktreeProofDir is the private directory of worktree receipts. repoRoot is
// the canonical repository root.
func WorktreeProofDir(repoRoot string) string {
	return filepath.Join(retention.ProjectDir(retention.ResolveStateRoot(), repoRoot), "worktree-proofs")
}

// SaveWorktreeStart records the content before one host command.
func SaveWorktreeStart(repoRoot, key string, start WorktreeStart) error {
	data, err := json.Marshal(start)
	if err != nil {
		return fmt.Errorf("marshal worktree start: %w", err)
	}
	// The record ends with its command, which no power failure survives, so it
	// is not synced: a sync would delay every test command before it starts.
	return writeWorktreeFile(repoRoot, worktreeStartPrefix+key+".json", data, privatefs.WritePrivateCacheIfChanged)
}

// LoadWorktreeStart returns the start record of key when one exists.
func LoadWorktreeStart(repoRoot, key string) (WorktreeStart, bool, error) {
	data, err := boundedio.ReadRegularFile(worktreeStartPath(repoRoot, key), commandreceipt.WorktreeMaxSize)
	if errors.Is(err, os.ErrNotExist) {
		return WorktreeStart{}, false, nil
	}
	if err != nil {
		return WorktreeStart{}, false, fmt.Errorf("read worktree start: %w", err)
	}
	var start WorktreeStart
	if err := json.Unmarshal(data, &start); err != nil {
		return WorktreeStart{}, false, fmt.Errorf("decode worktree start: %w", err)
	}
	return start, true, nil
}

// RemoveWorktreeStart discards the start record of key.
func RemoveWorktreeStart(repoRoot, key string) error {
	if err := os.Remove(worktreeStartPath(repoRoot, key)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove worktree start: %w", err)
	}
	return nil
}

func worktreeStartPath(repoRoot, key string) string {
	return filepath.Join(WorktreeProofDir(repoRoot), worktreeStartPrefix+key+".json")
}

// StoreWorktreeProof publishes one ended command with the content it ran on.
// A later run on the same content replaces the earlier one.
func StoreWorktreeProof(proof commandreceipt.WorktreeProof) error {
	proof.Command = strings.TrimSpace(proof.Command)
	sealed, err := proof.Seal()
	if err != nil {
		return err
	}
	identity, err := sealed.Identity()
	if err != nil {
		return err
	}
	data, err := json.Marshal(sealed)
	if err != nil {
		return fmt.Errorf("marshal worktree proof: %w", err)
	}
	unlock, err := lockProofs(filepath.Dir(WorktreeProofDir(proof.RepoRoot)), "worktree-proofs.lock")
	if err != nil {
		return fmt.Errorf("lock worktree proofs: %w", err)
	}
	name := identity + ".json"
	// Two runs on the same content can end together. The later one decides. A
	// larger distance means that the clock was set back in between.
	if stored, readErr := boundedio.ReadRegularFile(filepath.Join(WorktreeProofDir(proof.RepoRoot), name), commandreceipt.WorktreeMaxSize); readErr == nil {
		if other, decodeErr := commandreceipt.DecodeWorktree(stored, name, time.Now().UTC(), 0); decodeErr == nil && other.CompletedAt.After(sealed.CompletedAt) && other.CompletedAt.Sub(sealed.CompletedAt) < 2*time.Second {
			return unlock()
		}
	}
	// A failure that is lost with the power would leave an earlier success of the
	// same content in place, so a receipt is on the disk when this returns.
	if err := writeWorktreeFile(proof.RepoRoot, name, data, privatefs.WritePrivateIfChanged); err != nil {
		return errors.Join(err, unlock())
	}
	// The result is stored. Clean-up that fails here is repeated by the next run
	// and by every retention pass.
	_ = retention.BoundWorktreeProofs(WorktreeProofDir(proof.RepoRoot), time.Now())
	return unlock()
}

func writeWorktreeFile(repoRoot, name string, data []byte, publish func(string, []byte, os.FileMode) (atomicfile.PublicationResult, error)) error {
	if len(data) > commandreceipt.WorktreeMaxSize {
		return fmt.Errorf("%w: more than %d bytes", ErrWorktreeProofTooLarge, commandreceipt.WorktreeMaxSize)
	}
	dir := WorktreeProofDir(repoRoot)
	if err := privatefs.RepairDirectory(dir); err != nil {
		return fmt.Errorf("secure worktree proof directory: %w", err)
	}
	if _, err := publish(filepath.Join(dir, name), data, 0o600); err != nil {
		return fmt.Errorf("write worktree proof: %w", err)
	}
	return nil
}

// LoadWorktreeProofs returns every unexpired, untampered worktree receipt of
// the repository in order of completion. The caller decides which content is still current.
// Invalid receipts never become policy evidence.
func LoadWorktreeProofs(repoRoot string, now time.Time) ([]commandreceipt.WorktreeProof, error) {
	dir := WorktreeProofDir(repoRoot)
	entries, err := boundedio.ReadDirNoSymlink(dir, maxProofFiles)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read worktree proofs: %w", err)
	}
	maxAge := retention.DefaultPolicy().WorktreeProofs.MaxAge
	var proofs []commandreceipt.WorktreeProof
	for _, entry := range entries {
		if !proofReceiptEntry(entry) || strings.HasPrefix(entry.Name(), worktreeStartPrefix) {
			continue
		}
		data, readErr := boundedio.ReadRegularFile(filepath.Join(dir, entry.Name()), commandreceipt.WorktreeMaxSize)
		if readErr != nil {
			continue
		}
		proof, decodeErr := commandreceipt.DecodeWorktree(data, entry.Name(), now.UTC(), maxAge)
		if decodeErr != nil || proof.RepoRoot != repoRoot {
			continue
		}
		proofs = append(proofs, proof)
	}
	sort.SliceStable(proofs, func(i, j int) bool { return proofs[i].CompletedAt.Before(proofs[j].CompletedAt) })
	return proofs, nil
}
