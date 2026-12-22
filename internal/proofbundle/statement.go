package proofbundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/completiongate"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

const (
	// StatementType and TestResultType identify the supported in-toto formats.
	StatementType  = "https://in-toto.io/Statement/v1"
	TestResultType = "https://in-toto.io/attestation/test-result/v0.1"

	ResultPassed = "PASSED"
	ResultWarned = "WARNED"
	ResultFailed = "FAILED"

	policyLockName = ".reconc/policy.lock.json"
	buildName      = "reconc"

	maxExecutableBytes = 256 << 20
)

// ErrNotCommitted means that the repository state has no public identity.
var ErrNotCommitted = errors.New("an in-toto statement needs a clean, committed repository")

// Statement is an in-toto Statement v1 with the test result predicate.
type Statement struct {
	Type          string               `json:"_type"`
	Subject       []ResourceDescriptor `json:"subject"`
	PredicateType string               `json:"predicateType"`
	Predicate     TestResult           `json:"predicate"`
}

// ResourceDescriptor holds the used fields of the in-toto type.
type ResourceDescriptor struct {
	Name        string            `json:"name"`
	Digest      map[string]string `json:"digest"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// TestResult is the in-toto test result predicate v0.1.
type TestResult struct {
	Result        string               `json:"result"`
	Configuration []ResourceDescriptor `json:"configuration"`
	PassedTests   []string             `json:"passedTests"`
	WarnedTests   []string             `json:"warnedTests"`
	FailedTests   []string             `json:"failedTests"`
}

// GenerateStatement evaluates the committed state of repo like Generate.
func GenerateStatement(repo, version string) (*Statement, error) {
	bundle, report, snapshot, err := generate(repo, version)
	if err != nil {
		return nil, err
	}
	if err := requireCommitted(bundle.Candidate, snapshot); err != nil {
		return nil, err
	}
	result, err := testResult(report.RepoRoot, report.OK, report.PolicyReport, report.Checks)
	if err != nil {
		return nil, err
	}
	return newStatement(bundle.Candidate, snapshot, version, result)
}

// StatementForRange states the policy decision about a range of commits that
// ends in the present commit. No agent session is involved.
func StatementForRange(state agentsession.CompletionStateSnapshot, version string, report *runtime.CheckReport) (*Statement, error) {
	candidate := Candidate{
		GitAvailable: state.GitAvailable, WorktreeTrusted: state.WorktreeTrusted,
		PolicyLockHash: state.PolicyLockHash, DirtyPaths: sanitizePaths(state.RepoRoot, state.DirtyPaths),
	}
	var snapshot commandproof.Snapshot
	if state.GitAvailable {
		var err error
		if snapshot, err = commandproof.CaptureCurrent(state.RepoRoot); err != nil {
			return nil, fmt.Errorf("read the present commit: %w", err)
		}
		if snapshot.Head != candidateCommit(state.GitHead) {
			return nil, errors.New("git HEAD changed during the evaluation; retry")
		}
	}
	if err := requireCommitted(candidate, snapshot); err != nil {
		return nil, err
	}
	result, err := testResult(state.RepoRoot, report.Decision != runtime.DecisionBlock, report, nil)
	if err != nil {
		return nil, err
	}
	return newStatement(candidate, snapshot, version, result)
}

func requireCommitted(candidate Candidate, snapshot commandproof.Snapshot) error {
	switch {
	case !candidate.GitAvailable:
		return fmt.Errorf("%w: this is no Git repository", ErrNotCommitted)
	case !validGitObjectID(snapshot.Head):
		return fmt.Errorf("%w: there is no commit yet", ErrNotCommitted)
	case len(candidate.DirtyPaths) > 0:
		return fmt.Errorf("%w: %d changed path(s), first %s", ErrNotCommitted, len(candidate.DirtyPaths), candidate.DirtyPaths[0])
	case !candidate.WorktreeTrusted || !validGitObjectID(snapshot.IndexTree):
		return fmt.Errorf("%w: the worktree could not be read completely", ErrNotCommitted)
	}
	return nil
}

// newStatement needs a clean candidate, whose index is the tree of the commit.
func newStatement(candidate Candidate, snapshot commandproof.Snapshot, version string, result TestResult) (*Statement, error) {
	build, err := buildDescriptor(buildIdentity(version))
	if err != nil {
		return nil, err
	}
	result.Configuration = []ResourceDescriptor{
		{Name: policyLockName, Digest: map[string]string{"sha256": candidate.PolicyLockHash}},
		build,
	}
	return &Statement{
		Type: StatementType,
		Subject: []ResourceDescriptor{
			{Name: "commit", Digest: map[string]string{"gitCommit": snapshot.Head}},
			{Name: "tree", Digest: map[string]string{"gitTree": snapshot.IndexTree}},
		},
		PredicateType: TestResultType, Predicate: result,
	}, nil
}

// buildDescriptor names the source digest of a release build. Another build
// has none; then the digest is that of the running program.
func buildDescriptor(build Build) (ResourceDescriptor, error) {
	digest, of := build.SourceDigest, "source"
	if !validDigest(digest) {
		var err error
		if digest, err = executableDigest(); err != nil {
			return ResourceDescriptor{}, fmt.Errorf("identify the running Reconc build: %w", err)
		}
		of = "executable"
	}
	return ResourceDescriptor{Name: buildName, Digest: map[string]string{"sha256": digest}, Annotations: map[string]string{
		"digestOf": of, "goarch": build.GOARCH, "goos": build.GOOS, "version": sanitizeText("", build.Version),
	}}, nil
}

func executableDigest() (string, error) {
	name, err := os.Executable()
	if err != nil {
		return "", err
	}
	if name, err = pathidentity.ResolveExisting(name); err != nil {
		return "", err
	}
	hash := sha256.New()
	err = boundedio.WithRegularFileSnapshot(name, maxExecutableBytes, func(file *os.File, _ os.FileInfo) error {
		_, copyErr := io.Copy(hash, file)
		return copyErr
	})
	return hex.EncodeToString(hash.Sum(nil)), err
}

// testResult lists a rule as passed only if the change triggered it. Failed
// checks that belong to no rule keep their check ID.
func testResult(root string, ok bool, policyReport *runtime.CheckReport, checks []completiongate.Check) (TestResult, error) {
	names := map[completiongate.Status]map[string]struct{}{
		completiongate.StatusPass: {}, completiongate.StatusWarn: {}, completiongate.StatusFail: {},
	}
	add := func(status completiongate.Status, name string) {
		names[status][sanitizeText(root, name)] = struct{}{}
	}
	rejected := map[string]struct{}{}
	if policyReport != nil {
		for _, violation := range policyReport.Violations {
			rejected[violation.RuleID] = struct{}{}
			status := completiongate.StatusWarn
			if violation.IsBlocking() {
				status = completiongate.StatusFail
			}
			add(status, violation.RuleID)
		}
		compiled, _, err := runtime.NewEvaluator().CurrentCompiledPolicyEvaluator(root)
		if err != nil {
			return TestResult{}, fmt.Errorf("read the compiled policy: %w", err)
		}
		triggered, err := compiled.TriggeredRuleIDs(root, policyReport.Inputs)
		if err != nil {
			return TestResult{}, fmt.Errorf("find the triggered rules: %w", err)
		}
		for _, rule := range triggered {
			if _, found := rejected[rule]; !found {
				add(completiongate.StatusPass, rule)
			}
		}
	}
	for _, check := range checks {
		if rule, found := strings.CutPrefix(check.ID, completiongate.ChallengeCheckPrefix); found {
			add(check.Status, "challenge:"+rule)
			continue
		}
		if check.Status != completiongate.StatusFail {
			continue
		}
		rule, found := strings.CutPrefix(check.ID, "policy/unresolved/")
		if !found {
			rule, found = strings.CutPrefix(check.ID, "policy/current/")
		}
		if found {
			add(completiongate.StatusFail, rule)
			continue
		}
		add(completiongate.StatusFail, check.ID)
	}
	result := TestResult{
		Result:      ResultPassed,
		FailedTests: slices.Sorted(maps.Keys(names[completiongate.StatusFail])),
	}
	for name := range names[completiongate.StatusFail] {
		delete(names[completiongate.StatusWarn], name)
		delete(names[completiongate.StatusPass], name)
	}
	result.WarnedTests = slices.Sorted(maps.Keys(names[completiongate.StatusWarn]))
	result.PassedTests = slices.Sorted(maps.Keys(names[completiongate.StatusPass]))
	switch {
	case !ok:
		result.Result = ResultFailed
	case len(result.WarnedTests) > 0:
		result.Result = ResultWarned
	}
	for _, list := range []*[]string{&result.PassedTests, &result.WarnedTests, &result.FailedTests} {
		if *list == nil {
			*list = []string{}
		}
	}
	return result, nil
}

// MarshalStatement renders deterministic JSON.
func MarshalStatement(statement *Statement) ([]byte, error) {
	if err := verifyStatement(statement); err != nil {
		return nil, err
	}
	body, err := json.MarshalIndent(statement, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal in-toto statement: %w", err)
	}
	if len(body) >= MaxBytes {
		return nil, fmt.Errorf("in-toto statement exceeds %d bytes", MaxBytes)
	}
	return append(body, '\n'), nil
}

// IsStatement reports whether body is an object with the in-toto type field.
func IsStatement(body []byte) bool {
	object, err := decodeRawObject(body)
	return err == nil && object["_type"] != nil
}

// DecodeStatement strictly decodes a statement of this package. It has no
// digest of its own: only a signature or the repository reveals a change.
func DecodeStatement(body []byte) (*Statement, error) {
	if len(body) > MaxBytes {
		return nil, fmt.Errorf("%w: input exceeds %d bytes", ErrMalformedInput, MaxBytes)
	}
	if !utf8.Valid(body) {
		return nil, fmt.Errorf("%w: input is not valid UTF-8", ErrMalformedInput)
	}
	if err := validateJSONKeys(body); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformedInput, err)
	}
	var header struct {
		Type          string `json:"_type"`
		PredicateType string `json:"predicateType"`
	}
	if err := json.Unmarshal(body, &header); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformedInput, err)
	}
	if header.Type != StatementType || header.PredicateType != TestResultType {
		return nil, fmt.Errorf("%w: statement %q with predicate %q", ErrUnsupportedContract, header.Type, header.PredicateType)
	}
	var statement Statement
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&statement); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformedInput, err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: multiple JSON values are not allowed", ErrMalformedInput)
	}
	if err := verifyStatement(&statement); err != nil {
		return nil, err
	}
	return &statement, nil
}

func verifyStatement(statement *Statement) error {
	if statement == nil || statement.Type != StatementType || statement.PredicateType != TestResultType {
		return invalidProof("statement type is not supported")
	}
	subject, predicate := statement.Subject, statement.Predicate
	if len(subject) != 2 || !describes(subject[0], "commit", "gitCommit", validGitObjectID) || !describes(subject[1], "tree", "gitTree", validGitObjectID) {
		return invalidProof("statement subject must be one Git commit and its tree")
	}
	configuration := predicate.Configuration
	if len(configuration) != 2 || !describes(configuration[0], policyLockName, "sha256", validDigest) || !describes(configuration[1], buildName, "sha256", validDigest) {
		return invalidProof("statement configuration must be the policy lock and the Reconc build")
	}
	seen := map[string]struct{}{}
	for _, list := range [][]string{predicate.PassedTests, predicate.WarnedTests, predicate.FailedTests} {
		if list == nil || !slices.IsSorted(list) {
			return invalidProof("statement tests must be sorted lists")
		}
		for _, name := range list {
			if _, found := seen[name]; found || strings.TrimSpace(name) == "" || !boundedProofText(name) {
				return invalidProof("statement tests must have distinct names")
			}
			seen[name] = struct{}{}
		}
	}
	want := ResultPassed
	switch {
	case len(predicate.FailedTests) > 0:
		want = ResultFailed
	case len(predicate.WarnedTests) > 0:
		want = ResultWarned
	}
	if predicate.Result != want {
		return invalidProof("statement result contradicts its tests")
	}
	return nil
}

func describes(resource ResourceDescriptor, name, algorithm string, valid func(string) bool) bool {
	return resource.Name == name && len(resource.Digest) == 1 && valid(resource.Digest[algorithm])
}

// VerifyStatementRepository compares a statement with the present state of
// repo. A build of another version or platform is not comparable and is
// returned as a note instead of a mismatch.
func VerifyStatementRepository(statement *Statement, repo, version string) (binding RepositoryBinding, note string, err error) {
	if err := verifyStatement(statement); err != nil {
		return RepositoryBinding{}, "", err
	}
	current, err := GenerateStatement(repo, version)
	if errors.Is(err, ErrNotCommitted) {
		return RepositoryBinding{Mismatches: []string{"subject"}}, err.Error(), nil
	}
	if err != nil {
		return RepositoryBinding{}, "", err
	}
	mismatches := []string{}
	compare := func(name string, match bool) {
		if !match {
			mismatches = append(mismatches, name)
		}
	}
	compare("subject.commit", maps.Equal(statement.Subject[0].Digest, current.Subject[0].Digest))
	compare("subject.tree", maps.Equal(statement.Subject[1].Digest, current.Subject[1].Digest))
	received, local := statement.Predicate, current.Predicate
	compare("configuration.policy_lock", maps.Equal(received.Configuration[0].Digest, local.Configuration[0].Digest))
	if maps.Equal(received.Configuration[1].Annotations, local.Configuration[1].Annotations) {
		compare("configuration.reconc", maps.Equal(received.Configuration[1].Digest, local.Configuration[1].Digest))
	} else {
		note = "the statement names another Reconc build, whose digest cannot be compared here"
	}
	compare("result", received.Result == local.Result)
	compare("passed_tests", slices.Equal(received.PassedTests, local.PassedTests))
	compare("warned_tests", slices.Equal(received.WarnedTests, local.WarnedTests))
	compare("failed_tests", slices.Equal(received.FailedTests, local.FailedTests))
	return RepositoryBinding{Match: len(mismatches) == 0, Mismatches: mismatches}, note, nil
}
