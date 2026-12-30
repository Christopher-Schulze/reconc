// Package proofbundle renders portable, deterministic completion evidence.
package proofbundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"reconc.dev/reconc/buildprovenance"
	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/completiongate"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/policyproof"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/schema"
	"reconc.dev/reconc/internal/shellcommand"
)

const (
	FormatVersion        = "1"
	MaxBytes             = 1 << 20
	maxItems             = 256
	maxTextBytes         = 4096
	commandAnalysisDepth = 16
)

var (
	secretAssignment = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|auth[_-]?token|token|secret|password|passwd|authorization)\s*[:=]\s*(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;,)\]}]+)`)
	})
	bearerSecret = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)\bbearer\s+(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;,)\]}]+)`)
	})
	knownToken = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)\b(?:github_pat_|gh[pousr]_|glpat-|xox[baprs]-|xapp-|sk-(?:live_|test_|proj_)?|AIza|npm_|pypi-)[A-Za-z0-9_.-]{8,}\b`)
	})
	jwtToken = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	})
	awsAccessKey = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`) })
)

type Build struct {
	Version          string `json:"version"`
	ProvenanceFormat string `json:"provenance_format"`
	SourceDigest     string `json:"source_digest"`
	GOOS             string `json:"goos"`
	GOARCH           string `json:"goarch"`
}

type Task struct {
	Configured bool   `json:"configured"`
	ID         string `json:"id,omitempty"`
	State      string `json:"state"`
}

type Candidate struct {
	Fingerprint      string   `json:"fingerprint"`
	PolicyLockHash   string   `json:"policy_lock_hash"`
	GitAvailable     bool     `json:"git_available"`
	GitHead          string   `json:"git_head,omitempty"`
	GitIndexHash     string   `json:"git_index_hash,omitempty"`
	WorktreeHash     string   `json:"worktree_hash,omitempty"`
	WorktreeTrusted  bool     `json:"worktree_trusted"`
	DirtyPaths       []string `json:"dirty_paths"`
	PolicyReportHash string   `json:"policy_report_hash,omitempty"`
}

type Check struct {
	ID     string                `json:"id"`
	Status completiongate.Status `json:"status"`
	Detail string                `json:"detail"`
}

type CommandProof struct {
	Command string `json:"command"`
	// CommandHash is a stable SHA-256 grouping key for the sanitized executable
	// or domain-separated uncertainty identity. It is deliberately not a
	// commitment to the full command or any of its arguments, so it cannot be
	// used as an offline argument-guessing oracle.
	CommandHash    string `json:"command_hash"`
	ExecutionMode  string `json:"execution_mode"`
	Outcome        string `json:"outcome"`
	ExitCode       int    `json:"exit_code"`
	Head           string `json:"head"`
	IndexTree      string `json:"index_tree"`
	ReceiptDigest  string `json:"receipt_digest"`
	CandidateBound bool   `json:"candidate_bound"`
	Fresh          bool   `json:"fresh"`
}

type Violation struct {
	RuleID            string   `json:"rule_id"`
	Kind              string   `json:"kind"`
	Mode              string   `json:"mode"`
	Message           string   `json:"message"`
	RecommendedAction string   `json:"recommended_action,omitempty"`
	MatchedPaths      []string `json:"matched_paths"`
	RequiredPaths     []string `json:"required_paths"`
	RequiredCommands  []string `json:"required_commands"`
	RequiredClaims    []string `json:"required_claims"`
}

type Evidence struct {
	RequiredCommands []string       `json:"required_commands"`
	RequiredPaths    []string       `json:"required_paths"`
	RequiredClaims   []string       `json:"required_claims"`
	SatisfiedChecks  []string       `json:"satisfied_checks"`
	CommandProofs    []CommandProof `json:"command_proofs"`
}

type SupersededBlock struct {
	CandidateFingerprint string      `json:"candidate_fingerprint"`
	PolicyReportHash     string      `json:"policy_report_hash"`
	Violations           []Violation `json:"violations"`
}

// Bundle is the public proof contract. It intentionally excludes raw session
// events, environment data, absolute paths, and command arguments.
type Bundle struct {
	Schema           string            `json:"$schema"`
	FormatVersion    string            `json:"format_version"`
	OK               bool              `json:"ok"`
	Decision         string            `json:"decision"`
	RepoRoot         string            `json:"repo_root"`
	Build            Build             `json:"build"`
	Task             Task              `json:"task"`
	Candidate        Candidate         `json:"candidate"`
	Checks           []Check           `json:"checks"`
	Evidence         Evidence          `json:"evidence"`
	Violations       []Violation       `json:"violations"`
	SupersededBlocks []SupersededBlock `json:"superseded_blocks"`
	NextAction       string            `json:"next_action,omitempty"`
	CompletionDigest string            `json:"completion_digest"`
	Digest           string            `json:"digest"`
}

// Generate evaluates current state without persisting or changing repository
// data, then converts it to the portable public contract.
func Generate(repo, version string) (*Bundle, error) {
	bundle, _, _, err := generate(repo, version)
	return bundle, err
}

func generate(repo, version string) (*Bundle, *completiongate.Report, commandproof.Snapshot, error) {
	var snapshot commandproof.Snapshot
	report, err := completiongate.Evaluate(repo, completiongate.Options{})
	if err != nil {
		return nil, nil, snapshot, fmt.Errorf("evaluate completion evidence: %w", err)
	}
	root := filepath.Clean(report.RepoRoot)
	bundle := &Bundle{
		Schema: schema.Resolve(schema.ProofBundle), FormatVersion: FormatVersion,
		OK: report.OK, Decision: report.Decision, RepoRoot: ".",
		Build: buildIdentity(version), Task: taskIdentity(report),
		Candidate: candidateIdentity(root, report.Candidate),
		Checks:    []Check{}, Evidence: Evidence{RequiredCommands: []string{}, RequiredPaths: []string{}, RequiredClaims: []string{}, SatisfiedChecks: []string{}, CommandProofs: []CommandProof{}},
		Violations: []Violation{}, SupersededBlocks: []SupersededBlock{},
		NextAction: sanitizeText(root, report.NextAction), CompletionDigest: report.Digest,
	}
	for _, check := range report.Checks {
		bundle.Checks = append(bundle.Checks, Check{ID: sanitizeText(root, check.ID), Status: check.Status, Detail: sanitizeText(root, check.Detail)})
		if check.Status == completiongate.StatusPass {
			bundle.Evidence.SatisfiedChecks = append(bundle.Evidence.SatisfiedChecks, sanitizeText(root, check.ID))
		}
	}
	if report.PolicyReport != nil {
		bundle.Violations = violations(root, report.PolicyReport.Violations)
		bundle.Evidence.RequiredCommands = requiredValues(bundle.Violations, func(v Violation) []string { return v.RequiredCommands })
		bundle.Evidence.RequiredPaths = requiredValues(bundle.Violations, func(v Violation) []string { return v.RequiredPaths })
		bundle.Evidence.RequiredClaims = requiredValues(bundle.Violations, func(v Violation) []string { return v.RequiredClaims })
	}
	if report.Candidate.GitAvailable {
		before, captureErr := commandproof.CaptureCurrent(root)
		if captureErr != nil {
			return nil, nil, snapshot, fmt.Errorf("capture command-proof candidate: %w", captureErr)
		}
		if before.Head != candidateCommit(report.Candidate.GitHead) {
			return nil, nil, snapshot, errors.New("git HEAD changed after completion evaluation; retry")
		}
		proofs, loadErr := commandproof.LoadCurrentSuccesses(root, time.Now())
		if loadErr != nil {
			return nil, nil, snapshot, fmt.Errorf("load current command proofs: %w", loadErr)
		}
		after, captureErr := commandproof.CaptureCurrent(root)
		if captureErr != nil {
			return nil, nil, snapshot, fmt.Errorf("confirm command-proof candidate: %w", captureErr)
		}
		if after != before {
			return nil, nil, snapshot, errors.New("git HEAD or staged index changed while exporting proof; retry")
		}
		snapshot = before
		bundle.Evidence.CommandProofs = commandProofs(proofs, before, report.Candidate)
	}
	latest, found, loadErr := policyproof.LoadLatest(root)
	if loadErr != nil {
		return nil, nil, snapshot, fmt.Errorf("load latest policy decision: %w", loadErr)
	}
	if found && latest.CandidateFingerprint != report.Candidate.Fingerprint && latest.Report != nil && latest.Report.Decision == runtime.DecisionBlock {
		bundle.SupersededBlocks = append(bundle.SupersededBlocks, SupersededBlock{
			CandidateFingerprint: latest.CandidateFingerprint,
			PolicyReportHash:     latest.PolicyReportHash,
			Violations:           violations(root, latest.Report.Violations),
		})
	}
	stable, stateErr := agentsession.CaptureCompletionState(root)
	if stateErr != nil {
		return nil, nil, snapshot, fmt.Errorf("confirm completion candidate: %w", stateErr)
	}
	if stable.Fingerprint != report.Candidate.Fingerprint {
		return nil, nil, snapshot, errors.New("repository, policy, or active-session state changed while exporting proof; retry")
	}
	sortBundle(bundle)
	if err := verifyContract(bundle, false); err != nil {
		return nil, nil, snapshot, err
	}
	canonical, err := canonicalBytes(bundle)
	if err != nil {
		return nil, nil, snapshot, fmt.Errorf("calculate proof bundle digest: %w", err)
	}
	bundle.Digest = hashBytes(canonical)
	body, err := marshalIndented(bundle)
	if err != nil {
		return nil, nil, snapshot, err
	}
	if len(body) > MaxBytes {
		return nil, nil, snapshot, fmt.Errorf("proof bundle exceeds %d bytes", MaxBytes)
	}
	return bundle, report, snapshot, nil
}

func buildIdentity(version string) Build {
	result := Build{Version: strings.TrimSpace(version), ProvenanceFormat: buildprovenance.MarkerPrefix, SourceDigest: "unavailable", GOOS: "unavailable", GOARCH: "unavailable"}
	if provenance, err := buildprovenance.EmbeddedProvenance(); err == nil {
		result.Version = provenance.Version
		result.SourceDigest = provenance.SourceDigest
		result.GOOS = provenance.GOOS
		result.GOARCH = provenance.GOARCH
	}
	return result
}

func taskIdentity(report *completiongate.Report) Task {
	if report.TaskID != "" {
		return Task{Configured: true, ID: report.TaskID, State: "active"}
	}
	for _, check := range report.Checks {
		if strings.HasPrefix(check.ID, "task/") {
			state := "terminal"
			if check.ID == "task/lifecycle" {
				return Task{Configured: false, State: "absent"}
			}
			if check.Status == completiongate.StatusFail {
				state = "invalid"
			}
			return Task{Configured: true, State: state}
		}
	}
	return Task{Configured: false, State: "absent"}
}

func candidateIdentity(root string, value completiongate.CandidateBinding) Candidate {
	return Candidate{
		Fingerprint: value.Fingerprint, PolicyLockHash: value.PolicyLockHash,
		GitAvailable: value.GitAvailable, GitHead: sanitizeText(root, candidateCommit(value.GitHead)), GitIndexHash: sanitizeText(root, value.GitIndexHash),
		WorktreeHash: sanitizeText(root, value.WorktreeHash), WorktreeTrusted: value.WorktreeTrusted,
		DirtyPaths: sanitizePaths(root, value.DirtyPaths), PolicyReportHash: sanitizeText(root, value.PolicyReportHash),
	}
}

func violations(root string, values []runtime.Violation) []Violation {
	result := make([]Violation, 0, min(len(values), maxItems))
	for _, value := range values {
		if len(result) == maxItems {
			break
		}
		result = append(result, Violation{
			RuleID: sanitizeText(root, value.RuleID), Kind: string(value.Kind), Mode: string(value.Mode),
			Message: sanitizeText(root, value.Message), RecommendedAction: sanitizeText(root, value.RecommendedAction),
			MatchedPaths: sanitizePaths(root, value.MatchedPaths), RequiredPaths: sanitizePaths(root, value.RequiredPaths),
			RequiredCommands: sanitizeCommands(value.RequiredCommands), RequiredClaims: sanitizeValues(root, value.RequiredClaims),
		})
	}
	return result
}

func commandProofs(values []commandreceipt.Proof, snapshot commandproof.Snapshot, candidate completiongate.CandidateBinding) []CommandProof {
	result := make([]CommandProof, 0, min(len(values), maxItems))
	for _, value := range values {
		if len(result) == maxItems {
			break
		}
		description := describeCommand(value.Command)
		result = append(result, CommandProof{
			Command: description.summary, CommandHash: hashString(description.identity), ExecutionMode: sanitizeText("", value.ExecutionMode),
			Outcome: value.Outcome, ExitCode: value.ExitCode, Head: value.Head, IndexTree: value.IndexTree,
			ReceiptDigest:  value.Digest,
			CandidateBound: value.Head == snapshot.Head && value.IndexTree == snapshot.IndexTree && value.Head == candidateCommit(candidate.GitHead),
			Fresh:          true,
		})
	}
	return result
}

func candidateCommit(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "detached:") {
		return strings.TrimSpace(strings.TrimPrefix(value, "detached:"))
	}
	parts := strings.Split(value, "\n")
	last := strings.TrimSpace(parts[len(parts)-1])
	if last == "missing" {
		return "UNBORN"
	}
	if strings.HasPrefix(value, "error:") {
		return sanitizeText("", value)
	}
	return last
}

func summarizeCommand(command string) string {
	return describeCommand(command).summary
}

func commandIdentity(command string) string {
	if identity, ok := uncertaintySummaryIdentity(strings.TrimSpace(command)); ok {
		return identity
	}
	if command == "<empty>" {
		return command
	}
	if legacyEnvironmentSummary(command) {
		return "<environment-prefixed-command>"
	}
	return describeCommand(command).identity
}

func commandExecutableName(value string) string {
	value = strings.ReplaceAll(value, `\`, "/")
	name := path.Base(value)
	if name == "" {
		return "<empty>"
	}
	return name
}

type commandDescription struct {
	summary  string
	identity string
}

func describeCommand(command string) commandDescription {
	if strings.TrimSpace(command) == "" {
		return uncertainCommand("empty")
	}
	invocations, reason := shellcommand.InvocationsWithReason(command, commandAnalysisDepth)
	if reason != shellcommand.IncompleteNone {
		return uncertainCommand(string(reason))
	}
	invocations = shellcommand.DirectInvocations(invocations)
	if len(invocations) == 0 {
		return uncertainCommand("no_executable")
	}
	if len(invocations) != 1 {
		return uncertainCommand("compound")
	}
	invocation := invocations[0]
	if len(invocation.Words) == 0 || len(invocation.DynamicWords) == 0 || invocation.DynamicWords[0] {
		return uncertainCommand("analysis_state")
	}
	rawName := commandExecutableName(invocation.Words[0])
	if strings.TrimSpace(rawName) != rawName {
		return uncertainCommand("ambiguous_executable")
	}
	name := sanitizeText("", rawName)
	summary := quoteSummaryExecutable(name)
	if len(invocation.Words) > 1 {
		summary += " [arguments redacted]"
	}
	if len(summary) > maxTextBytes+len("...[bounded]") {
		return uncertainCommand("ambiguous_executable")
	}
	if roundTrip, ok := parsedSingleExecutableIdentity(summary); !ok || roundTrip != name {
		return uncertainCommand("ambiguous_executable")
	}
	return commandDescription{summary: summary, identity: name}
}

func parsedSingleExecutableIdentity(command string) (string, bool) {
	invocations, reason := shellcommand.InvocationsWithReason(command, commandAnalysisDepth)
	if reason != shellcommand.IncompleteNone || len(invocations) != 1 || len(invocations[0].Words) == 0 ||
		len(invocations[0].DynamicWords) == 0 || invocations[0].DynamicWords[0] {
		return "", false
	}
	name := commandExecutableName(invocations[0].Words[0])
	if strings.TrimSpace(name) != name {
		return "", false
	}
	return sanitizeText("", name), true
}

func uncertainCommand(reason string) commandDescription {
	reason, summary := uncertaintySummary(reason)
	return commandDescription{summary: summary, identity: "\x00proof-command-uncertain\x00" + reason}
}

func uncertaintySummary(reason string) (string, string) {
	switch reason {
	case "empty":
		return reason, "<empty command>"
	case "no_executable":
		return reason, "<no executable>"
	case "compound":
		return reason, "<compound command>"
	case "ambiguous_executable":
		return reason, "<ambiguous executable>"
	case string(shellcommand.IncompleteDynamicCommand):
		return reason, "<dynamic executable>"
	case string(shellcommand.IncompleteUnparsable), string(shellcommand.IncompleteHiddenText):
		return string(shellcommand.IncompleteUnparsable), "<unparsable command>"
	case string(shellcommand.IncompleteTooLarge):
		return reason, "<command too large>"
	case string(shellcommand.IncompleteNestingDepth):
		return reason, "<command nesting limit>"
	default:
		return "analysis_state", "<command analysis failure>"
	}
}

func uncertaintySummaryIdentity(summary string) (string, bool) {
	for _, reason := range []string{
		"empty", "no_executable", "compound", "ambiguous_executable", string(shellcommand.IncompleteDynamicCommand),
		string(shellcommand.IncompleteUnparsable), string(shellcommand.IncompleteTooLarge),
		string(shellcommand.IncompleteNestingDepth), "analysis_state",
	} {
		canonicalReason, canonicalSummary := uncertaintySummary(reason)
		if summary == canonicalSummary {
			return "\x00proof-command-uncertain\x00" + canonicalReason, true
		}
	}
	return "", false
}

func legacyEnvironmentSummary(command string) bool {
	fields := strings.Fields(command)
	return len(fields) > 0 && !strings.HasPrefix(fields[0], "'") && !strings.HasPrefix(fields[0], "\"") &&
		strings.ContainsRune(fields[0], '=') &&
		(len(fields) == 1 || strings.HasSuffix(command, " [arguments redacted]"))
}

func quoteSummaryExecutable(name string) string {
	if name != "" && strings.IndexFunc(name, func(value rune) bool {
		return !(unicode.IsLetter(value) || unicode.IsDigit(value) || strings.ContainsRune("_@%+:,./-", value))
	}) < 0 {
		return name
	}
	return "'" + strings.ReplaceAll(name, "'", "'\"'\"'") + "'"
}

func requiredValues(values []Violation, pick func(Violation) []string) []string {
	var result []string
	for _, value := range values {
		result = append(result, pick(value)...)
	}
	return stableUnique(result)
}

func sanitizeCommands(values []string) []string {
	result := make([]string, 0, min(len(values), maxItems))
	for _, value := range values {
		result = append(result, summarizeCommand(value))
	}
	return stableUnique(result)
}

func sanitizePaths(root string, values []string) []string {
	result := make([]string, 0, min(len(values), maxItems))
	for _, value := range values {
		if len(result) == maxItems {
			break
		}
		value = sanitizeProofPath(root, value)
		if value == "" {
			continue
		}
		value = filepath.ToSlash(sanitizeText(root, value))
		if !portableProofPath(value) {
			value = proofExternalPath
		}
		result = append(result, value)
	}
	return stableUnique(result)
}

func sanitizeValues(root string, values []string) []string {
	result := make([]string, 0, min(len(values), maxItems))
	for _, value := range values {
		result = append(result, sanitizeText(root, value))
	}
	return stableUnique(result)
}

func sanitizeText(root, value string) string {
	value = strings.ToValidUTF8(strings.TrimSpace(value), "\uFFFD")
	if cleanRoot := canonicalSanitizationRoot(root); cleanRoot != "" {
		value = replaceBoundaryToken(value, cleanRoot, ".")
		if slashRoot := filepath.ToSlash(cleanRoot); slashRoot != cleanRoot {
			value = replaceBoundaryToken(value, slashRoot, ".")
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		value = replaceBoundaryToken(value, filepath.Clean(home), "<home>")
	}
	redactedIdentity := ""
	for _, environment := range []string{"USER", "USERNAME"} {
		identity := strings.TrimSpace(os.Getenv(environment))
		if !validOperatorIdentity(identity) || strings.EqualFold(identity, redactedIdentity) {
			continue
		}
		redactedIdentity = identity
		value = replaceBoundaryTokenFold(value, identity, "<user>")
	}
	value = secretAssignment().ReplaceAllString(value, "$1=<redacted>")
	value = bearerSecret().ReplaceAllString(value, "Bearer <redacted>")
	value = knownToken().ReplaceAllString(value, "<redacted>")
	value = jwtToken().ReplaceAllString(value, "<redacted>")
	value = awsAccessKey().ReplaceAllString(value, "<redacted>")
	value = redactAbsolutePathSpans(value)
	return boundText(value)
}

func validOperatorIdentity(value string) bool {
	if value == "" || len(value) > 256 || value == "." || value == ".." {
		return false
	}
	hasLetterOrDigit := false
	for _, runeValue := range value {
		if !isTokenRune(runeValue) {
			return false
		}
		hasLetterOrDigit = hasLetterOrDigit || unicode.IsLetter(runeValue) || unicode.IsDigit(runeValue)
	}
	return hasLetterOrDigit
}

func canonicalSanitizationRoot(root string) string {
	if strings.TrimSpace(root) == "" {
		return ""
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	if resolved, resolveErr := pathidentity.ResolveExisting(absolute); resolveErr == nil {
		absolute = resolved
	}
	absolute = filepath.Clean(absolute)
	if absolute == string(filepath.Separator) {
		return ""
	}
	return absolute
}

func replaceBoundaryToken(value, target, replacement string) string {
	if value == "" || target == "" {
		return value
	}
	var output strings.Builder
	output.Grow(len(value))
	searchFrom := 0
	for searchFrom < len(value) {
		relative := strings.Index(value[searchFrom:], target)
		if relative < 0 {
			output.WriteString(value[searchFrom:])
			break
		}
		start := searchFrom + relative
		end := start + len(target)
		if tokenBoundaryBefore(value, start) && tokenBoundaryAfter(value, end) {
			output.WriteString(value[searchFrom:start])
			output.WriteString(replacement)
			searchFrom = end
			continue
		}
		output.WriteString(value[searchFrom : start+len(target[:1])])
		searchFrom = start + len(target[:1])
	}
	return output.String()
}

func replaceBoundaryTokenFold(value, target, replacement string) string {
	if value == "" || target == "" {
		return value
	}
	var output strings.Builder
	output.Grow(len(value))
	lastWritten := 0
	tokenStart := -1
	for index, runeValue := range value {
		if isTokenRune(runeValue) {
			if tokenStart < 0 {
				tokenStart = index
			}
			continue
		}
		if tokenStart >= 0 && strings.EqualFold(value[tokenStart:index], target) {
			output.WriteString(value[lastWritten:tokenStart])
			output.WriteString(replacement)
			lastWritten = index
		}
		tokenStart = -1
	}
	if tokenStart >= 0 && strings.EqualFold(value[tokenStart:], target) {
		output.WriteString(value[lastWritten:tokenStart])
		output.WriteString(replacement)
		lastWritten = len(value)
	}
	output.WriteString(value[lastWritten:])
	return output.String()
}

func tokenBoundaryBefore(value string, index int) bool {
	if index == 0 {
		return true
	}
	runeValue, _ := utf8.DecodeLastRuneInString(value[:index])
	return !isTokenRune(runeValue)
}

func tokenBoundaryAfter(value string, index int) bool {
	if index == len(value) {
		return true
	}
	runeValue, _ := utf8.DecodeRuneInString(value[index:])
	return !isTokenRune(runeValue)
}

func isTokenRune(value rune) bool {
	return unicode.IsLetter(value) || unicode.IsDigit(value) || value == '_' || value == '-' || value == '.'
}

func boundText(value string) string {
	if len(value) <= maxTextBytes {
		return value
	}
	boundary := maxTextBytes
	for boundary > 0 && !utf8.ValidString(value[:boundary]) {
		boundary--
	}
	return value[:boundary] + "...[bounded]"
}

func stableUnique(values []string) []string {
	seen := make(map[string]bool, len(values))
	result := make([]string, 0, min(len(values), maxItems))
	for _, value := range values {
		if value == "" || seen[value] || len(result) == maxItems {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func sortBundle(bundle *Bundle) {
	bundle.Evidence.SatisfiedChecks = stableUnique(bundle.Evidence.SatisfiedChecks)
	sort.Slice(bundle.Checks, func(i, j int) bool { return bundle.Checks[i].ID < bundle.Checks[j].ID })
	sort.Slice(bundle.Violations, func(i, j int) bool { return bundle.Violations[i].RuleID < bundle.Violations[j].RuleID })
	sort.Slice(bundle.Evidence.CommandProofs, func(i, j int) bool {
		if bundle.Evidence.CommandProofs[i].CommandHash == bundle.Evidence.CommandProofs[j].CommandHash {
			return bundle.Evidence.CommandProofs[i].ReceiptDigest < bundle.Evidence.CommandProofs[j].ReceiptDigest
		}
		return bundle.Evidence.CommandProofs[i].CommandHash < bundle.Evidence.CommandProofs[j].CommandHash
	})
	sort.Slice(bundle.SupersededBlocks, func(i, j int) bool {
		return bundle.SupersededBlocks[i].CandidateFingerprint < bundle.SupersededBlocks[j].CandidateFingerprint
	})
	for index := range bundle.SupersededBlocks {
		sort.Slice(bundle.SupersededBlocks[index].Violations, func(i, j int) bool {
			return bundle.SupersededBlocks[index].Violations[i].RuleID < bundle.SupersededBlocks[index].Violations[j].RuleID
		})
	}
}

func hashString(value string) string {
	return hashBytes([]byte(value))
}

func hashBytes(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func digest(bundle *Bundle) (string, error) {
	body, err := canonicalBytes(bundle)
	if err != nil {
		return "", err
	}
	return hashBytes(body), nil
}

func canonicalBytes(bundle *Bundle) ([]byte, error) {
	copyBundle := *bundle
	copyBundle.Digest = ""
	body, err := json.Marshal(copyBundle)
	if err != nil {
		return nil, fmt.Errorf("marshal proof bundle digest: %w", err)
	}
	return body, nil
}

// Verify checks the public contract and its self-digest.
func Verify(bundle *Bundle) error {
	return verifyContract(bundle, true)
}

func verifyContract(bundle *Bundle, checkDigest bool) error {
	if bundle == nil {
		return invalidProof("is nil")
	}
	if !schema.AcceptsFormat(schema.ProofBundle, bundle.Schema, bundle.FormatVersion) || bundle.RepoRoot != "." {
		return ErrUnsupportedContract
	}
	if err := verifyBundleCollections(bundle); err != nil {
		return err
	}
	if err := verifyBundleIdentity(bundle, checkDigest); err != nil {
		return err
	}
	if err := verifyTaskIdentity(bundle.Task); err != nil {
		return err
	}
	if err := verifyChecks(bundle.Checks); err != nil {
		return err
	}
	if err := verifyCommandProofs(bundle.Evidence.CommandProofs); err != nil {
		return err
	}
	if err := verifyViolations("violations", bundle.Violations); err != nil {
		return err
	}
	if err := verifySupersededBlocks(bundle.SupersededBlocks); err != nil {
		return err
	}
	if err := verifyDecision(bundle); err != nil {
		return err
	}
	if checkDigest {
		expected, err := digest(bundle)
		if err != nil {
			return invalidProof(err.Error())
		}
		if expected == "" || !equalDigest(expected, bundle.Digest) {
			return invalidProof("digest mismatch")
		}
	}
	return nil
}

// MarshalJSON returns canonical indented JSON with one trailing newline.
func MarshalJSON(bundle *Bundle) ([]byte, error) {
	if err := Verify(bundle); err != nil {
		return nil, err
	}
	return marshalIndented(bundle)
}

func marshalIndented(bundle *Bundle) ([]byte, error) {
	body, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal proof bundle: %w", err)
	}
	body = append(body, '\n')
	if len(body) > MaxBytes {
		return nil, fmt.Errorf("proof bundle exceeds %d bytes", MaxBytes)
	}
	return body, nil
}

// RenderMarkdown renders the same typed fields as a standalone review report.
func RenderMarkdown(writer io.Writer, bundle *Bundle) error {
	if err := Verify(bundle); err != nil {
		return err
	}
	var output bytes.Buffer
	fmt.Fprintln(&output, "# Reconc Proof Bundle")
	fmt.Fprintf(&output, "\nSchema `%s`, format `%s`.  \nDecision: **%s**  \nBundle digest: `%s`\n", bundle.Schema, bundle.FormatVersion, strings.ToUpper(bundle.Decision), bundle.Digest)
	fmt.Fprintf(&output, "Completion report: `%s`.\n", bundle.CompletionDigest)
	fmt.Fprintf(&output, "\n## Build\n\nVersion `%s`, target `%s/%s`, source `%s`, provenance `%s`.\n", bundle.Build.Version, bundle.Build.GOOS, bundle.Build.GOARCH, bundle.Build.SourceDigest, bundle.Build.ProvenanceFormat)
	fmt.Fprintf(&output, "\n## TASK\n\nConfigured: `%t`; state: `%s`", bundle.Task.Configured, bundle.Task.State)
	if bundle.Task.ID != "" {
		fmt.Fprintf(&output, "; ID: `%s`", bundle.Task.ID)
	}
	fmt.Fprintln(&output, ".")
	fmt.Fprintln(&output, "\n## Candidate")
	fmt.Fprintf(&output, "\nFingerprint `%s`; policy `%s`; Git available `%t`; worktree trusted `%t`.\n", bundle.Candidate.Fingerprint, bundle.Candidate.PolicyLockHash, bundle.Candidate.GitAvailable, bundle.Candidate.WorktreeTrusted)
	for _, field := range []struct{ label, value string }{
		{"HEAD", bundle.Candidate.GitHead},
		{"Index", bundle.Candidate.GitIndexHash},
		{"Worktree", bundle.Candidate.WorktreeHash},
		{"Policy report", bundle.Candidate.PolicyReportHash},
	} {
		if field.value != "" {
			fmt.Fprintf(&output, "\n- %s: `%s`", field.label, field.value)
		}
	}
	fmt.Fprintln(&output)
	renderValues(&output, "Dirty paths", bundle.Candidate.DirtyPaths)
	fmt.Fprintln(&output, "\n## Checks\n\n| Check | Status | Detail |\n|---|---|---|")
	for _, check := range bundle.Checks {
		fmt.Fprintf(&output, "| `%s` | %s | %s |\n", markdown(check.ID), check.Status, markdown(check.Detail))
	}
	fmt.Fprintln(&output, "\n## Evidence")
	// The bundle lists what open violations still ask for.
	renderValues(&output, "Commands still missing", bundle.Evidence.RequiredCommands)
	renderValues(&output, "Paths still missing", bundle.Evidence.RequiredPaths)
	renderValues(&output, "Claims still missing", bundle.Evidence.RequiredClaims)
	renderValues(&output, "Satisfied checks", bundle.Evidence.SatisfiedChecks)
	if len(bundle.Evidence.CommandProofs) == 0 {
		fmt.Fprintln(&output, "\nNo command proof receipts for the staged content; `reconc exec --staged` writes them.")
	} else {
		fmt.Fprintln(&output, "\n| Command | Outcome | Candidate bound | Fresh | HEAD | Index tree | Receipt |\n|---|---|---:|---:|---|---|---|")
		for _, proof := range bundle.Evidence.CommandProofs {
			fmt.Fprintf(&output, "| `%s` (`%s`) | %s/%s (%d) | %t | %t | `%s` | `%s` | `%s` |\n", markdown(proof.Command), proof.CommandHash, proof.ExecutionMode, proof.Outcome, proof.ExitCode, proof.CandidateBound, proof.Fresh, proof.Head, proof.IndexTree, proof.ReceiptDigest)
		}
	}
	renderViolations(&output, "Violations", bundle.Violations)
	if len(bundle.SupersededBlocks) > 0 {
		fmt.Fprintln(&output, "\n## Superseded Blocks")
		for _, block := range bundle.SupersededBlocks {
			fmt.Fprintf(&output, "\nCandidate `%s`, policy report `%s`.\n", block.CandidateFingerprint, block.PolicyReportHash)
			renderViolations(&output, "Block details", block.Violations)
		}
	}
	if bundle.NextAction != "" {
		fmt.Fprintf(&output, "\n## Next Action\n\n%s\n", bundle.NextAction)
	}
	if output.Len() > MaxBytes {
		return fmt.Errorf("proof bundle Markdown exceeds %d bytes", MaxBytes)
	}
	_, err := writer.Write(output.Bytes())
	return err
}

func renderValues(writer io.Writer, label string, values []string) {
	fmt.Fprintf(writer, "\n%s:", label)
	if len(values) == 0 {
		fmt.Fprintln(writer, " none.")
		return
	}
	fmt.Fprintln(writer)
	for _, value := range values {
		fmt.Fprintf(writer, "- `%s`\n", markdown(value))
	}
}

func renderViolations(writer io.Writer, title string, values []Violation) {
	fmt.Fprintf(writer, "\n## %s\n", title)
	if len(values) == 0 {
		fmt.Fprintln(writer, "\nNone.")
		return
	}
	for _, value := range values {
		fmt.Fprintf(writer, "\n### `%s`\n\nKind `%s`, mode `%s`. %s\n", markdown(value.RuleID), value.Kind, value.Mode, markdown(value.Message))
		if value.RecommendedAction != "" {
			fmt.Fprintf(writer, "\nRemediation: %s\n", markdown(value.RecommendedAction))
		}
		renderValues(writer, "Matched paths", value.MatchedPaths)
		renderValues(writer, "Required paths", value.RequiredPaths)
		renderValues(writer, "Required commands", value.RequiredCommands)
		renderValues(writer, "Required claims", value.RequiredClaims)
	}
}

func markdown(value string) string {
	value = strings.ReplaceAll(value, "|", "\\|")
	value = strings.ReplaceAll(value, "`", "'")
	value = strings.ReplaceAll(value, "\n", " ")
	return value
}

func equalDigest(left, right string) bool {
	leftBytes, leftErr := hex.DecodeString(left)
	rightBytes, rightErr := hex.DecodeString(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftBytes, rightBytes)
}

func validDigest(value string) bool {
	return validHexBytes(value, sha256.Size)
}

func validHexBytes(value string, size int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == size && value == strings.ToLower(value)
}
