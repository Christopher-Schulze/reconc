// Package policyproof persists the latest explicit policy decision as a
// tamper-evident receipt in Reconc-owned state outside the repository.
package policyproof

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/filelock"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/privatefs"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/schema"
	"reconc.dev/reconc/internal/strictjson"
)

const (
	Schema        = "reconc.policy-decision/v1"
	FormatVersion = "1"
	maxProofBytes = 8 << 20
)

// Record binds one complete policy report to the exact repository/session
// candidate that produced it. Digest covers every field except itself.
type Record struct {
	Schema               string               `json:"schema"`
	FormatVersion        string               `json:"format_version"`
	Event                string               `json:"event"`
	RepoRoot             string               `json:"repo_root"`
	CandidateFingerprint string               `json:"candidate_fingerprint"`
	PolicyReportHash     string               `json:"policy_report_hash"`
	Report               *runtime.CheckReport `json:"report"`
	Digest               string               `json:"digest"`
}

type recordPayload struct {
	Schema               string          `json:"schema"`
	FormatVersion        string          `json:"format_version"`
	Event                string          `json:"event"`
	RepoRoot             string          `json:"repo_root"`
	CandidateFingerprint string          `json:"candidate_fingerprint"`
	PolicyReportHash     string          `json:"policy_report_hash"`
	Report               json.RawMessage `json:"report"`
}

// Store atomically replaces the unresolved blocking receipt after validating
// its complete in-memory shape. A non-blocking report durably clears any older
// block, so elapsed time and retention can never manufacture remediation.
func Store(repoRoot, event, candidateFingerprint string, report *runtime.CheckReport) error {
	record, err := newRecord(repoRoot, event, candidateFingerprint, report)
	if err != nil {
		return err
	}
	if record.Report.Decision != runtime.DecisionBlock {
		if _, err := os.Lstat(Path(repoRoot)); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return withDecisionLock(repoRoot, func() error { return clear(repoRoot) })
	}
	body, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("marshal policy decision proof: %w", err)
	}
	if len(body) >= maxProofBytes {
		if record, err = newRecord(repoRoot, event, candidateFingerprint, withExamplePaths(report)); err != nil {
			return err
		}
		if body, err = json.Marshal(record); err != nil {
			return fmt.Errorf("marshal policy decision proof: %w", err)
		}
	}
	body = append(body, '\n')
	if len(body) > maxProofBytes {
		return fmt.Errorf("policy decision proof exceeds %d bytes", maxProofBytes)
	}
	dir := filepath.Dir(Path(repoRoot))
	if err := privatefs.RepairDirectory(dir); err != nil {
		return fmt.Errorf("secure policy decision proof directory: %w", err)
	}
	return withDecisionLock(repoRoot, func() error {
		if _, err := privatefs.WritePrivateIfChanged(Path(repoRoot), body, 0o600); err != nil {
			return fmt.Errorf("write policy decision proof: %w", err)
		}
		return nil
	})
}

// withDecisionLock orders evaluations of one repository that end at the same
// moment. Each decision is complete, so the later one stays. Retention removes
// idle files from the locks directory, so this lock does not lie there.
func withDecisionLock(repoRoot string, publish func() error) error {
	project := filepath.Dir(filepath.Dir(Path(repoRoot)))
	lock, err := privatefs.OpenLock(filepath.Join(project, ".policy-decision.lock"))
	if err != nil {
		return fmt.Errorf("open policy decision lock: %w", err)
	}
	unlock, err := filelock.LockContext(context.Background(), lock, filelock.DefaultTimeout)
	if err != nil {
		return errors.Join(fmt.Errorf("lock policy decision: %w", err), lock.Close())
	}
	return errors.Join(publish(), unlock(), lock.Close())
}

// maxExamplePaths bounds each path list of a report that is too large to keep.
const maxExamplePaths = 64

// withExamplePaths returns the report with the first paths of every list. A
// mass change that violates many rules repeats all its paths for each of them.
// The unresolved block needs the rules and what to do, not each path.
func withExamplePaths(report *runtime.CheckReport) *runtime.CheckReport {
	first := func(values []string) []string { return values[:min(len(values), maxExamplePaths)] }
	short := *report
	short.Inputs.ReadPaths, short.Inputs.WritePaths = first(report.Inputs.ReadPaths), first(report.Inputs.WritePaths)
	short.Inputs.WriteEpochs = nil
	short.Violations = slices.Clone(report.Violations)
	for index := range short.Violations {
		short.Violations[index].MatchedPaths = first(short.Violations[index].MatchedPaths)
	}
	return &short
}

func clear(repoRoot string) error {
	path := Path(repoRoot)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect policy decision proof before clear: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("policy decision proof is not a regular file: %s", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("clear remediated policy decision proof: %w", err)
	}
	if err := syncProofDirectory(filepath.Dir(path)); err != nil {
		return fmt.Errorf("sync cleared policy decision proof: %w", err)
	}
	return nil
}

// LoadLatest validates the bounded receipt and every nested digest. A missing
// receipt is normal and returns (Record{}, false, nil); malformed or tampered
// bytes fail closed.
func LoadLatest(repoRoot string) (Record, bool, error) {
	path := Path(repoRoot)
	body, err := boundedio.ReadRegularFile(path, maxProofBytes)
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("read policy decision proof as a bounded regular file: %w", err)
	}
	if known, ok := lastRecord.matching(repoRoot, body); ok {
		return known, true, nil
	}
	var record Record
	if err := strictjson.Unmarshal(body, &record); err != nil {
		return Record{}, false, fmt.Errorf("decode policy decision proof: %w", err)
	}
	if err := validateRecord(record, repoRoot); err != nil {
		return Record{}, false, err
	}
	lastRecord.keep(repoRoot, body, record)
	return record.separate(), true, nil
}

// validatedRecord is the last receipt this process checked. One evaluation
// reads it at its start and at its end, and equal bytes need no second check.
type validatedRecord struct {
	mutex  sync.Mutex
	root   string
	body   []byte
	record Record
}

var lastRecord validatedRecord

func (last *validatedRecord) matching(root string, body []byte) (Record, bool) {
	last.mutex.Lock()
	defer last.mutex.Unlock()
	if last.root != root || len(last.body) == 0 || !bytes.Equal(last.body, body) {
		return Record{}, false
	}
	return last.record.separate(), true
}

func (last *validatedRecord) keep(root string, body []byte, record Record) {
	last.mutex.Lock()
	defer last.mutex.Unlock()
	last.root, last.body, last.record = root, body, record.separate()
}

// separate copies everything a caller could change, so the kept receipt stays
// as it was validated.
func (record Record) separate() Record {
	report := *record.Report
	report.Actions, report.RuleIDs = slices.Clone(report.Actions), slices.Clone(report.RuleIDs)
	inputs := &report.Inputs
	inputs.ReadPaths, inputs.WritePaths = slices.Clone(inputs.ReadPaths), slices.Clone(inputs.WritePaths)
	inputs.WriteEpochs = maps.Clone(inputs.WriteEpochs)
	inputs.Commands, inputs.Claims = slices.Clone(inputs.Commands), slices.Clone(inputs.Claims)
	inputs.CommandResults = slices.Clone(inputs.CommandResults)
	report.Violations = slices.Clone(report.Violations)
	for index := range report.Violations {
		one := &report.Violations[index]
		for _, list := range []*[]string{&one.MatchedPaths, &one.MatchedCommands, &one.MatchedClaims, &one.RequiredPaths, &one.RequiredCommands, &one.RequiredClaims} {
			*list = slices.Clone(*list)
		}
	}
	record.Report = &report
	return record
}

// Path returns the private Reconc-owned receipt location for repoRoot.
func Path(repoRoot string) string {
	root := filepath.Clean(repoRoot)
	if resolved, err := pathidentity.ResolveExisting(root); err == nil {
		root = resolved
	}
	project := retention.ProjectDir(retention.ResolveStateRoot(), root)
	return filepath.Join(project, "policy-decisions", "latest.json")
}

func newRecord(repoRoot, event, candidateFingerprint string, report *runtime.CheckReport) (Record, error) {
	reportRoot := ""
	if report != nil {
		reportRoot = filepath.Clean(report.RepoRoot)
	}
	reportBytes, err := marshalReport(report)
	if err != nil {
		return Record{}, fmt.Errorf("encode policy report identity: %w", err)
	}
	record := Record{
		Schema: Schema, FormatVersion: FormatVersion, Event: strings.TrimSpace(event),
		RepoRoot: reportRoot, CandidateFingerprint: candidateFingerprint,
		Report: report,
	}
	if report != nil {
		record.PolicyReportHash = hash(reportBytes)
	}
	if err := validateRecordShape(record); err != nil {
		return Record{}, err
	}
	if err := requireSameRepository(record.RepoRoot, repoRoot); err != nil {
		return Record{}, err
	}
	digest, err := recordDigestWithReportBytes(record, reportBytes)
	if err != nil {
		return Record{}, err
	}
	record.Digest = digest
	return record, nil
}

func validateRecord(record Record, repoRoot string) error {
	if err := validateRecordShape(record); err != nil {
		return err
	}
	if !validDigest(record.Digest) {
		return errors.New("policy decision proof digest is invalid")
	}
	if record.Report.Decision != runtime.DecisionBlock {
		return errors.New("stored policy decision proof is not an unresolved block")
	}
	if err := requireSameRepository(record.RepoRoot, repoRoot); err != nil {
		return err
	}
	reportBytes, err := marshalReport(record.Report)
	if err != nil {
		return fmt.Errorf("encode policy report identity: %w", err)
	}
	reportDigest := hash(reportBytes)
	if record.PolicyReportHash != reportDigest {
		return errors.New("policy decision proof report hash mismatch")
	}
	digest, err := recordDigestWithReportBytes(record, reportBytes)
	if err != nil {
		return err
	}
	if record.Digest != digest {
		return errors.New("policy decision proof digest mismatch")
	}
	return nil
}

func validateRecordShape(record Record) error {
	switch {
	case record.Schema != Schema:
		return errors.New("unsupported policy decision proof schema")
	case record.FormatVersion != FormatVersion:
		return errors.New("unsupported policy decision proof format version")
	case record.Event == "":
		return errors.New("policy decision proof event is empty")
	case strings.ContainsAny(record.Event, "\r\n") || len(record.Event) > 128:
		return errors.New("policy decision proof event must be one line and at most 128 bytes")
	case record.RepoRoot == "" || !filepath.IsAbs(record.RepoRoot):
		return errors.New("policy decision proof repository root is not absolute")
	case record.CandidateFingerprint == "":
		return errors.New("policy decision proof candidate fingerprint is empty")
	case !validDigest(record.CandidateFingerprint):
		return errors.New("policy decision proof candidate fingerprint is invalid")
	case record.Report == nil:
		return errors.New("policy decision proof report is missing")
	case filepath.Clean(record.Report.RepoRoot) != filepath.Clean(record.RepoRoot):
		return errors.New("policy decision proof report repository mismatch")
	case record.PolicyReportHash == "":
		return errors.New("policy decision proof report hash is empty")
	case !validDigest(record.PolicyReportHash):
		return errors.New("policy decision proof report hash is invalid")
	}
	return validatePolicyReport(record.Report)
}

func validatePolicyReport(report *runtime.CheckReport) error {
	if !schema.AcceptsFormat(schema.PolicyReport, report.Schema, report.FormatVersion) {
		return errors.New("policy decision proof report schema or format version is invalid")
	}
	derived := *report
	derived.Finalize()
	if derived.OK != report.OK || derived.Decision != report.Decision ||
		derived.ViolationCount != report.ViolationCount ||
		derived.BlockingViolationCount != report.BlockingViolationCount ||
		!slices.Equal(derived.Actions, report.Actions) ||
		!slices.Equal(derived.RuleIDs, report.RuleIDs) {
		return errors.New("policy decision proof report derived fields are inconsistent")
	}
	return nil
}

func requireSameRepository(left, right string) error {
	leftIdentity, leftErr := pathidentity.ResolveExisting(left)
	rightIdentity, rightErr := pathidentity.ResolveExisting(right)
	if leftErr != nil || rightErr != nil || leftIdentity != rightIdentity {
		return fmt.Errorf("policy decision proof repository %q does not match %q", left, right)
	}
	return nil
}

func marshalReport(report *runtime.CheckReport) ([]byte, error) {
	if report == nil {
		return nil, nil
	}
	body, err := json.Marshal(report)
	if err != nil {
		return nil, fmt.Errorf("marshal policy report identity: %w", err)
	}
	return body, nil
}

func recordDigestWithReportBytes(record Record, reportBytes []byte) (string, error) {
	payload := recordPayload{
		Schema: record.Schema, FormatVersion: record.FormatVersion, Event: record.Event,
		RepoRoot: record.RepoRoot, CandidateFingerprint: record.CandidateFingerprint,
		PolicyReportHash: record.PolicyReportHash, Report: json.RawMessage(reportBytes),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal policy decision proof digest: %w", err)
	}
	return hash(body), nil
}

func hash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for index := range value {
		if (value[index] < '0' || value[index] > '9') && (value[index] < 'a' || value[index] > 'f') {
			return false
		}
	}
	return true
}
