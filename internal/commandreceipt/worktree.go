package commandreceipt

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"reconc.dev/reconc/internal/jsonhash"
	"reconc.dev/reconc/internal/strictjson"
	"reconc.dev/reconc/internal/workstate"
)

const (
	WorktreeSchema  = "reconc.worktree-proof/v1"
	WorktreeScope   = "worktree"
	WorktreeMaxSize = 2 << 20
)

// WorktreeProof is one ended command bound to the exact worktree content
// it ran on. ChangedDuringRun names paths that changed while it ran; they are
// not proven by this receipt.
type WorktreeProof struct {
	Schema           string          `json:"schema"`
	Scope            string          `json:"scope"`
	RepoRoot         string          `json:"repo_root"`
	State            workstate.State `json:"state"`
	ChangedDuringRun []string        `json:"changed_during_run,omitempty"`
	Command          string          `json:"command"`
	Outcome          string          `json:"outcome"`
	Failures         []string        `json:"failures,omitempty"`
	StartedAt        time.Time       `json:"started_at"`
	CompletedAt      time.Time       `json:"completed_at"`
	Digest           string          `json:"digest"`
}

// Seal validates the proof and sets its digest.
func (proof WorktreeProof) Seal() (WorktreeProof, error) {
	proof.Schema, proof.Scope, proof.Digest = WorktreeSchema, WorktreeScope, ""
	if err := proof.validate(); err != nil {
		return WorktreeProof{}, err
	}
	digest, err := proof.computeDigest()
	if err != nil {
		return WorktreeProof{}, err
	}
	proof.Digest = digest
	return proof, nil
}

// DecodeWorktree validates one complete receipt, its digest, age and filename.
func DecodeWorktree(data []byte, name string, now time.Time, maxAge time.Duration) (WorktreeProof, error) {
	var proof WorktreeProof
	if err := strictjson.Unmarshal(data, &proof); err != nil {
		return WorktreeProof{}, err
	}
	if err := proof.validate(); err != nil {
		return WorktreeProof{}, err
	}
	if proof.CompletedAt.After(now.Add(time.Minute)) {
		return WorktreeProof{}, errors.New("worktree proof completion is in the future")
	}
	if maxAge > 0 && now.Sub(proof.CompletedAt) > maxAge {
		return WorktreeProof{}, errors.New("worktree proof expired")
	}
	sealed := storedDigestHolds(data, proof.Digest)
	if !sealed {
		digest, err := proof.computeDigest()
		if err != nil {
			return WorktreeProof{}, err
		}
		sealed = equalDigest(proof.Digest, digest)
	}
	identity, err := proof.Identity()
	if err != nil {
		return WorktreeProof{}, err
	}
	if !sealed || name != identity+".json" {
		return WorktreeProof{}, errors.New("worktree proof digest or filename mismatch")
	}
	return proof, nil
}

// storedDigestHolds verifies the digest over the stored bytes: it is the last
// field and covers the encoding in which it is empty. Any other encoding is
// judged by its marshalled content.
func storedDigestHolds(data []byte, digest string) bool {
	covered, found := bytes.CutSuffix(data, []byte(digest+`"}`))
	if !found || len(digest) != hex.EncodedLen(sha256.Size) {
		return false
	}
	hash := sha256.New()
	_, _ = hash.Write(covered)
	_, _ = hash.Write([]byte(`"}`))
	return hex.EncodeToString(hash.Sum(nil)) == digest
}

func (proof WorktreeProof) validate() error {
	switch {
	case proof.Schema != WorktreeSchema || proof.Scope != WorktreeScope:
		return errors.New("unsupported worktree proof contract")
	case proof.RepoRoot == "":
		return errors.New("worktree proof has no repository")
	case proof.State.Head == "" || proof.State.Paths == nil || len(proof.State.Paths) > workstate.MaxPaths:
		return errors.New("worktree proof state is invalid")
	case strings.TrimSpace(proof.Command) == "":
		return errors.New("worktree proof command is empty")
	case proof.Outcome != "success" && proof.Outcome != "failure":
		return errors.New("worktree proof outcome is invalid")
	case proof.StartedAt.IsZero() || proof.CompletedAt.Before(proof.StartedAt):
		return errors.New("worktree proof timestamps are invalid")
	}
	return nil
}

func (proof WorktreeProof) computeDigest() (string, error) {
	proof.Digest = ""
	digest, err := jsonhash.SHA256(proof)
	if err != nil {
		return "", fmt.Errorf("marshal worktree proof digest: %w", err)
	}
	return digest, nil
}

// Identity names one command on one exact worktree content, whatever its
// outcome.
func (proof WorktreeProof) Identity() (string, error) {
	state, err := proof.State.Digest()
	if err != nil {
		return "", err
	}
	fields := append([]string{WorktreeSchema, proof.RepoRoot, state, proof.Command}, proof.ChangedDuringRun...)
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	return hex.EncodeToString(sum[:]), nil
}
