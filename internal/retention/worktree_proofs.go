package retention

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/commandreceipt"
)

const (
	worktreeProofsName = "worktree-proofs"
	// WorktreeStartPrefix marks the observation of a command that still runs.
	WorktreeStartPrefix = "start-"
)

// newestWorktreeProofs names the last receipt of each command. It alone can
// prove that the command passed on content nobody has changed since, however
// often another command ran afterwards. Half the class budget holds them, so
// a pass can always make room.
func newestWorktreeProofs(directory string, policy ClassPolicy, now time.Time, report *Report) map[string]bool {
	entries, err := boundedio.ReadDirNoSymlink(directory, maxRetentionDirectoryEntries)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			report.Errors = append(report.Errors, fmt.Sprintf("read %s: %v", directory, err))
		}
		return nil
	}
	type receipt struct {
		Command     string    `json:"command"`
		CompletedAt time.Time `json:"completed_at"`
		name        string
		size        int64
	}
	newest, protected := map[string]receipt{}, map[string]bool{}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), WorktreeStartPrefix) {
			// The command may still run, and its receipt needs this observation.
			info, err := entry.Info()
			protected[entry.Name()] = err == nil && now.Sub(info.ModTime()) <= policy.MaxAge
			continue
		}
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		body, err := boundedio.ReadRegularFile(filepath.Join(directory, entry.Name()), commandreceipt.WorktreeMaxSize)
		found := receipt{name: entry.Name(), size: int64(len(body))}
		if err != nil || json.Unmarshal(body, &found) != nil || found.Command == "" ||
			policy.MaxAge > 0 && now.Sub(found.CompletedAt) > policy.MaxAge {
			continue // It cannot become evidence and stays reclaimable.
		}
		if known, seen := newest[found.Command]; !seen || found.CompletedAt.After(known.CompletedAt) {
			newest[found.Command] = found
		}
	}
	ordered := make([]receipt, 0, len(newest))
	for _, one := range newest {
		ordered = append(ordered, one)
	}
	slices.SortFunc(ordered, func(a, b receipt) int {
		return cmp.Or(b.CompletedAt.Compare(a.CompletedAt), strings.Compare(a.name, b.name))
	})
	kept, size := 0, int64(0)
	for _, one := range ordered {
		if kept >= policy.MaxFiles/2 || size+one.size > policy.MaxBytes/2 {
			break
		}
		protected[one.name] = true
		kept++
		size += one.size
	}
	return protected
}

// BoundWorktreeProofs applies the class limits when a session stored twice as
// much as they allow. A pass runs only at the start or end of a session, while
// every evaluation reads all receipts.
func BoundWorktreeProofs(directory string, now time.Time) error {
	policy := DefaultPolicy().WorktreeProofs
	entries, err := boundedio.ReadDirNoSymlink(directory, maxRetentionDirectoryEntries)
	if err != nil {
		return err
	}
	size := int64(0)
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil {
			size += info.Size()
		}
	}
	if len(entries) <= 2*policy.MaxFiles && size <= 2*policy.MaxBytes {
		return nil
	}
	var report Report
	pruneClass(worktreeProofsName, directory, policy, now, false, newestWorktreeProofs(directory, policy, now, &report), nil, &report)
	if len(report.Errors) > 0 {
		return errors.New(strings.Join(report.Errors, "; "))
	}
	return nil
}
