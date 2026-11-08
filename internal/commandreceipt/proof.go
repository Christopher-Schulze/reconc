// Package commandreceipt owns the shared deterministic staged receipt contract.
package commandreceipt

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	Schema  = "reconc.command-proof/v1"
	Scope   = "staged-index"
	MaxSize = 16 * 1024
)

// Proof is a tamper-evident successful command receipt.
type Proof struct {
	Schema        string    `json:"schema"`
	Scope         string    `json:"scope"`
	RepoRoot      string    `json:"repo_root"`
	Head          string    `json:"head"`
	IndexTree     string    `json:"index_tree"`
	Command       string    `json:"command"`
	ExecutionMode string    `json:"execution_mode"`
	Outcome       string    `json:"outcome"`
	ExitCode      int       `json:"exit_code"`
	StartedAt     time.Time `json:"started_at"`
	CompletedAt   time.Time `json:"completed_at"`
	Digest        string    `json:"digest"`
}

type proofPayload struct {
	Schema        string    `json:"schema"`
	Scope         string    `json:"scope"`
	RepoRoot      string    `json:"repo_root"`
	Head          string    `json:"head"`
	IndexTree     string    `json:"index_tree"`
	Command       string    `json:"command"`
	ExecutionMode string    `json:"execution_mode"`
	Outcome       string    `json:"outcome"`
	ExitCode      int       `json:"exit_code"`
	StartedAt     time.Time `json:"started_at"`
	CompletedAt   time.Time `json:"completed_at"`
}

// Decode validates a complete receipt, its digest and canonical filename.
func Decode(data []byte, name string, now time.Time, maxAge time.Duration) (Proof, error) {
	var proof Proof
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&proof); err != nil {
		return Proof{}, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Proof{}, errors.New("trailing command proof data")
	}
	if err := proof.Validate(proof.RepoRoot, proof.Head, proof.IndexTree, now, maxAge); err != nil {
		return Proof{}, err
	}
	digest, err := proof.ComputeDigest()
	if err != nil {
		return Proof{}, err
	}
	if !equalDigest(proof.Digest, digest) || name != proof.Identity()+".json" {
		return Proof{}, errors.New("command proof digest or filename mismatch")
	}
	return proof, nil
}

// Validate checks the outcome, age and exact candidate supplied by the caller.
func (proof Proof) Validate(repoRoot, head, indexTree string, now time.Time, maxAge time.Duration) error {
	switch {
	case proof.Schema != Schema:
		return errors.New("unsupported command proof schema")
	case proof.Scope != Scope:
		return errors.New("unsupported command proof scope")
	case proof.RepoRoot != repoRoot || proof.Head != head || proof.IndexTree != indexTree:
		return errors.New("command proof does not match the current staged state")
	case strings.TrimSpace(proof.Command) == "":
		return errors.New("command proof command is empty")
	case proof.ExecutionMode != "direct" && proof.ExecutionMode != "shell":
		return errors.New("command proof execution mode is invalid")
	case proof.Outcome != "success" || proof.ExitCode != 0:
		return errors.New("command proof is not a successful execution")
	case proof.StartedAt.IsZero() || proof.CompletedAt.IsZero() || proof.CompletedAt.Before(proof.StartedAt):
		return errors.New("command proof timestamps are invalid")
	case proof.CompletedAt.After(now.Add(time.Minute)):
		return errors.New("command proof completion is in the future")
	case maxAge > 0 && now.Sub(proof.CompletedAt) > maxAge:
		return errors.New("command proof expired")
	}
	return nil
}

// ComputeDigest hashes the canonical payload without its digest field.
func (proof Proof) ComputeDigest() (string, error) {
	payload := proofPayload{
		Schema: proof.Schema, Scope: proof.Scope, RepoRoot: proof.RepoRoot,
		Head: proof.Head, IndexTree: proof.IndexTree, Command: proof.Command,
		ExecutionMode: proof.ExecutionMode, Outcome: proof.Outcome, ExitCode: proof.ExitCode,
		StartedAt: proof.StartedAt, CompletedAt: proof.CompletedAt,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal command proof digest: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// Identity names one command and execution mode on one staged candidate.
func (proof Proof) Identity() string {
	data := strings.Join([]string{proof.Schema, proof.Scope, proof.RepoRoot, proof.Head, proof.IndexTree, proof.Command, proof.ExecutionMode}, "\x00")
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func equalDigest(left, right string) bool {
	leftBytes, leftErr := hex.DecodeString(left)
	rightBytes, rightErr := hex.DecodeString(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftBytes, rightBytes)
}
