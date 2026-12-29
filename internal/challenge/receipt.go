package challenge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"reconc.dev/reconc/internal/workstate"
)

const (
	// ReceiptSchema names the receipt contract.
	ReceiptSchema = "reconc.challenge-receipt/v1"
	// MaxReceiptSize bounds one encoded receipt.
	MaxReceiptSize = 2 << 20
	// ProcedureRevision separates answers produced by different decision rules.
	ProcedureRevision = 4
)

// Receipt is one completed challenge bound to the exact content it judged. It
// holds no source text and no command output.
type Receipt struct {
	Schema   string `json:"schema"`
	RepoRoot string `json:"repo_root"`
	// Base is the object ID of the old version, or workstate.Unborn.
	Base string `json:"base"`
	// BaseSource says how Base was chosen.
	BaseSource string          `json:"base_source"`
	State      workstate.State `json:"state"`
	// ContentDigest identifies State.
	ContentDigest     string      `json:"content_digest"`
	RuleID            string      `json:"rule_id"`
	RuleDigest        string      `json:"rule_digest"`
	Command           string      `json:"command"`
	BuildCheck        string      `json:"build_check"`
	Procedure         int         `json:"procedure,omitempty"`
	CustomBuild       bool        `json:"custom_build,omitempty"`
	BuildFailureCodes []int       `json:"build_failure_codes,omitempty"`
	Detailed          bool        `json:"detailed,omitempty"`
	Cells             Cells       `json:"cells"`
	Canary            CanaryState `json:"canary"`
	Result            Result      `json:"result"`
	Also              []Result    `json:"also"`
	Reason            Reason      `json:"reason,omitempty"`
	Unclassified      bool        `json:"unclassified,omitempty"`
	// Files names the changed files by role.
	Files        FileGroups `json:"files"`
	ChangedLines int        `json:"changed_lines"`
	// Detail is present when the change was split into parts.
	Detail *Detail `json:"detail,omitempty"`
	// OldTestsNotBuilding names previous test files that do not build with the
	// new code.
	OldTestsNotBuilding []string `json:"old_tests_not_building,omitempty"`
	// OldBehavior is present when the old code may have failed only because it
	// lacks names of the new one.
	OldBehavior *OldBehavior `json:"old_behavior,omitempty"`
	// Interfering names paths of the real repository that changed during the
	// runs.
	Interfering []string  `json:"interfering,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Digest      string    `json:"digest"`
}

// The automatic choices of a base. An explicit base is recorded as written,
// which is always a revision and never one of these.
const (
	SessionStart    = "the start of this session"
	LastCommit      = "the last commit"
	UpstreamBranch  = "the upstream branch"
	ParentCommit    = "the parent commit"
	EmptyRepository = "the empty repository"
)

// AnswersSince reports whether the receipt compared with the base a completion
// asks about: the commit the session started on, or an automatic base where
// that is unknown or no longer an ancestor. An explicit base could be chosen to
// get a better answer, so it counts only if it is the start of the session.
func (receipt Receipt) AnswersSince(startHead, head string) bool {
	if receipt.Procedure != ProcedureRevision || receipt.CustomBuild {
		return false
	}
	automatic := slices.Contains([]string{SessionStart, LastCommit, UpstreamBranch, ParentCommit, EmptyRepository}, receipt.BaseSource)
	switch {
	case startHead == "":
		return automatic
	case receipt.Base == startHead:
		return true
	}
	return automatic && receipt.BaseSource != SessionStart && receipt.State.Head == head
}

// Finding identifies the result for the content the receipt judged. A repeated
// challenge with the same result has the same finding.
func (receipt Receipt) Finding() string {
	// Equivalent eligible sources of the same commit, and a more detailed
	// explanation of the same result, do not invalidate operator approval.
	receipt.BaseSource, receipt.Detailed = "", false
	return strings.TrimSuffix(receipt.Filename(), ".json") + ":" + string(receipt.Result)
}

// FileGroups lists the changed paths of a challenge.
type FileGroups struct {
	Code    []string `json:"code"`
	Tests   []string `json:"tests"`
	Mixed   []string `json:"mixed"`
	Support []string `json:"support"`
	Build   []string `json:"build,omitempty"`
	// OutsideRule counts changed files the rule does not cover.
	OutsideRule int `json:"outside_rule"`
}

// Seal validates the receipt and sets its digests.
func (receipt Receipt) Seal() (Receipt, error) {
	receipt.Schema, receipt.Digest = ReceiptSchema, ""
	content, err := receipt.State.Digest()
	if err != nil {
		return Receipt{}, err
	}
	receipt.ContentDigest = content
	if err := receipt.validate(); err != nil {
		return Receipt{}, err
	}
	receipt.Digest, err = receipt.computeDigest()
	return receipt, err
}

// DecodeReceipt validates one complete receipt, its digest, age and filename.
func DecodeReceipt(data []byte, name string, now time.Time, maxAge time.Duration) (Receipt, error) {
	var receipt Receipt
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&receipt); err != nil {
		return Receipt{}, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Receipt{}, errors.New("trailing challenge receipt data")
	}
	if err := receipt.validate(); err != nil {
		return Receipt{}, err
	}
	if receipt.CompletedAt.After(now.Add(time.Minute)) || maxAge > 0 && now.Sub(receipt.CompletedAt) > maxAge {
		return Receipt{}, errors.New("challenge receipt is expired or from the future")
	}
	content, err := receipt.State.Digest()
	if err != nil {
		return Receipt{}, err
	}
	digest, err := receipt.computeDigest()
	if err != nil {
		return Receipt{}, err
	}
	if content != receipt.ContentDigest || digest != receipt.Digest || name != receipt.Filename() {
		return Receipt{}, errors.New("challenge receipt digest or filename mismatch")
	}
	return receipt, nil
}

// Filename preserves the original encoding for unversioned receipts.
func (receipt Receipt) Filename() string {
	fields := []string{ReceiptSchema, receipt.RepoRoot, receipt.Base, receipt.ContentDigest, receipt.RuleID, receipt.RuleDigest, receipt.Command}
	if receipt.Procedure != 0 {
		fields = append(fields, strconv.Itoa(receipt.Procedure), receipt.BaseSource, receipt.BuildCheck,
			strconv.FormatBool(receipt.CustomBuild), strconv.FormatBool(receipt.Detailed))
		for _, code := range receipt.BuildFailureCodes {
			fields = append(fields, strconv.Itoa(code))
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	return hex.EncodeToString(sum[:]) + ".json"
}

func (receipt Receipt) validate() error {
	switch {
	case receipt.Schema != ReceiptSchema:
		return errors.New("unsupported challenge receipt contract")
	case receipt.Procedure < 0 || receipt.Procedure > 0 && (receipt.BaseSource == "" || (receipt.BuildCheck == "") != (len(receipt.BuildFailureCodes) == 0)):
		return errors.New("incomplete challenge question")
	case receipt.RepoRoot == "" || receipt.RuleID == "" || receipt.RuleDigest == "" || strings.TrimSpace(receipt.Command) == "":
		return errors.New("challenge receipt does not say what was asked")
	case !validObjectID(receipt.Base):
		return errors.New("challenge receipt base is invalid")
	case receipt.State.Head == "" || receipt.State.Paths == nil || len(receipt.State.Paths) > workstate.MaxPaths:
		return errors.New("challenge receipt state is invalid")
	case !slices.Contains(Results(), receipt.Result):
		return errors.New("challenge receipt result is invalid")
	case (receipt.Result == Inconclusive) != (receipt.Reason != "") || receipt.Reason != "" && !slices.Contains(reasons(), receipt.Reason):
		return errors.New("challenge receipt reason is invalid")
	case !slices.Contains([]CanaryState{CanaryNotRun, CanaryLoaded, CanaryNotLoaded}, receipt.Canary):
		return errors.New("challenge receipt canary is invalid")
	case receipt.StartedAt.IsZero() || receipt.CompletedAt.Before(receipt.StartedAt):
		return errors.New("challenge receipt timestamps are invalid")
	}
	if err := receipt.Detail.validate(receipt.ChangedLines); err != nil {
		return err
	}
	if err := receipt.OldBehavior.validate(receipt.ChangedLines); err != nil {
		return err
	}
	for _, also := range receipt.Also {
		if also != OldTestsDoNotBuild && !slices.Contains(Results(), also) {
			return errors.New("challenge receipt has an unknown further result")
		}
	}
	return nil
}

func (detail *Detail) validate(changedLines int) error {
	if detail == nil {
		return nil
	}
	if len(detail.Parts) > MaxParts || detail.CheckedLines > detail.CodeLines || detail.CodeLines > changedLines {
		return errors.New("challenge receipt detail is invalid")
	}
	for _, part := range detail.Parts {
		if !slices.Contains([]PartState{Noticed, PartUnnoticed, PartNotLoaded, NotCheckable, PartUnstable, NotTried}, part.State) ||
			!slices.Contains([]PartKind{PartFile, PartHunk, PartFunction, PartStatement}, part.Kind) {
			return errors.New("challenge receipt has an unknown part")
		}
	}
	return nil
}

func validObjectID(id string) bool {
	if id == workstate.Unborn {
		return true
	}
	_, err := hex.DecodeString(id)
	return err == nil && (len(id) == 40 || len(id) == 64)
}

func (receipt Receipt) computeDigest() (string, error) {
	receipt.Digest = ""
	data, err := json.Marshal(receipt)
	if err != nil {
		return "", fmt.Errorf("marshal challenge receipt digest: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
