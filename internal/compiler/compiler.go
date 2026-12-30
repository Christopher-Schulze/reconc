// Package compiler is the third stage of the reconc pipeline.
//
// CompileRepoPolicy loads sources, parses them into a typed
// ParsedPolicy, computes a SHA-256 source digest over a canonicalized
// source bundle, and writes ".reconc/policy.lock.json" with sorted
// keys and explicit $schema / format_version fields.
//
// The lockfile is byte-stable for the same inputs: sorted keys,
// indent-2, trailing newline. Two compiles of identical sources
// produce identical bytes (and identical digests).
package compiler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/customruntime"
	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/jsonhash"
	"reconc.dev/reconc/internal/parser"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/schema"
	"reconc.dev/reconc/internal/shellcommand"
	"reconc.dev/reconc/internal/templates"
)

// LockfileFormatVersion is bumped whenever the lockfile contract changes in a
// non-additive way. Version 7 adds the completion requirement of a challenge
// and additional test paths to require_command_success rules.
const LockfileFormatVersion = "7"

// MaxLockfileBytes is the one compiler/runtime/diff admission boundary. The
// compiler must never publish bytes that its consumers refuse to read.
const MaxLockfileBytes int64 = 16 << 20

// PortableRepoRoot is the only repository identity serialized into current
// lockfiles. Runtime binds it to the discovered checkout and verifies semantic
// identity through source_digest.
const PortableRepoRoot = "."

// LegacyLockfileSchemaV1 is accepted only during the format-1 migration.
const LegacyLockfileSchemaV1 = schema.LegacyPolicyLockURL

// DefaultLockfileSchema is the canonical JSON-schema URL recorded in every
// lockfile by default. Deployments can override the base via
// $RECONC_SCHEMA_BASE_URL; the reader still accepts this default.
const DefaultLockfileSchema = schema.PolicyLockURL

// LockfileSchema resolves the $schema URL to write into new lockfiles.
// Honors $RECONC_SCHEMA_BASE_URL (W24). Falls back to
// DefaultLockfileSchema when no override is set.
func LockfileSchema() string {
	return schema.Resolve(schema.PolicyLock)
}

// LockfileRelativePath is the compatibility name for the canonical discovery
// path. It remains a compile-time alias so publication and readers cannot
// drift to separate literals.
const LockfileRelativePath = ingest.LockfilePath

// CompiledPolicy is the summary of a successful compile run plus the
// metadata needed to surface the result to the user.
type CompiledPolicy struct {
	RepoRoot        string                  `json:"repo_root"`
	LockfilePath    string                  `json:"lockfile_path"`
	CompilerVersion string                  `json:"compiler_version"`
	FormatVersion   string                  `json:"format_version"`
	SourceDigest    string                  `json:"source_digest"`
	DefaultMode     policy.Mode             `json:"default_mode"`
	RuleCount       int                     `json:"rule_count"`
	ActionToolCount int                     `json:"action_tool_count"`
	ActionRuleCount int                     `json:"action_rule_count"`
	MCPToolCount    int                     `json:"mcp_tool_count"`
	SourceCount     int                     `json:"source_count"`
	SourcePaths     []string                `json:"source_paths"`
	CustomRuntimes  []customruntime.Summary `json:"custom_runtimes"`
	Warnings        []string                `json:"warnings"`
	// Conflicts lists static rule-pair inconsistencies detected at
	// compile time (duplicates, deny-vs-require contradictions, etc).
	// Empty slice when the ruleset is clean. Never nil.
	Conflicts []Conflict             `json:"conflicts"`
	Discovery ingest.DiscoveryResult `json:"discovery"`
}

// CompiledSource is the privacy-preserving source provenance serialized into
// a policy lock. Raw policy and instruction bodies never cross this boundary.
type CompiledSource struct {
	Kind          policy.SourceKind `json:"kind"`
	Path          string            `json:"path"`
	ContentSHA256 string            `json:"content_sha256"`
	BlockID       string            `json:"block_id,omitempty"`
	LineStart     int               `json:"line_start,omitempty"`
}

// CompileRepoPolicy is the public entrypoint. It runs the full
// pipeline (discover -> load -> parse -> serialize) and writes the
// lockfile under .reconc/policy.lock.json.
//
// Errors propagate as their typed values from the underlying layers
// (PolicySourceError from ingest, RuleValidationError from parser).
// File system writes wrap the underlying error in a generic error
// (the lockfile-write step is too narrow to warrant its own type).
//
// The compilerVersion string is recorded in the lockfile and surfaced
// in the returned CompiledPolicy so callers can show "compiled with
// reconc X.Y.Z" diagnostics.
func CompileRepoPolicy(repoStartPath, compilerVersion string) (compiled *CompiledPolicy, err error) {
	context, err := ingest.NewSourceLoadContext(repoStartPath)
	if err != nil {
		return nil, err
	}
	return compileRepoPolicyWithDiscovery(context.Discovery, compilerVersion, func() (*ingest.SourceBundle, error) {
		return ingest.LoadPolicySourcesWithContext(context)
	})
}

func compileRepoPolicyWithDiscovery(discovery ingest.DiscoveryResult, compilerVersion string, load func() (*ingest.SourceBundle, error)) (compiled *CompiledPolicy, err error) {
	if !discovery.Discovered {
		_, loadErr := load()
		if loadErr != nil {
			return nil, loadErr
		}
		return nil, &rerrors.PolicySourceError{Message: "policy source load completed without error after discovery reported no policy markers; retry from the repository root"}
	}
	release, err := AcquireCompileLock(discovery.RepoRoot)
	if err != nil {
		return nil, err
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			compiled = nil
			err = errors.Join(err, fmt.Errorf("release compile lock: %w", releaseErr))
		}
	}()
	bundle, err := load()
	if err != nil {
		return nil, err
	}
	if bundle == nil || bundle.RepoRoot != discovery.RepoRoot {
		return nil, errors.New("repository policy root changed while acquiring the compile lock; retry refresh")
	}
	if err := refuseNewerLockfile(bundle.RepoRoot); err != nil {
		return nil, err
	}
	compiled, body, err := renderPolicyBundle(bundle, compilerVersion)
	if err != nil {
		return nil, err
	}
	if err := writeLockfile(compiled.RepoRoot, body); err != nil {
		return nil, err
	}
	return compiled, nil
}

// RenderRepoPolicy runs the complete policy compiler without taking the
// publication lock or writing the generated lockfile. Callers use the exact
// returned bytes when they need to include policy compilation in a larger
// transaction whose journal and publication boundary they own.
func RenderRepoPolicy(repoStartPath, compilerVersion string) (*CompiledPolicy, []byte, error) {
	bundle, err := ingest.LoadPolicySources(repoStartPath)
	if err != nil {
		return nil, nil, err
	}
	if err := refuseNewerLockfile(bundle.RepoRoot); err != nil {
		return nil, nil, err
	}
	return renderPolicyBundle(bundle, compilerVersion)
}

func renderPolicyBundle(bundle *ingest.SourceBundle, compilerVersion string) (*CompiledPolicy, []byte, error) {
	parsed, err := parser.ParseRuleDocuments(bundle)
	if err != nil {
		return nil, nil, parser.AtActionEntry(bundle.Sources, err)
	}
	if missing := bundle.MissingIncludes(); len(missing) > 0 {
		problem := " does not exist; restore it or remove it from include"
		if info, err := os.Stat(filepath.Join(bundle.RepoRoot, filepath.FromSlash(missing[0]))); err == nil && info.IsDir() {
			problem = " is a directory; include the files in it, as in " + path.Join(missing[0], "*.yml")
		}
		return nil, nil, &rerrors.PolicySourceError{Message: "included policy file " + missing[0] + problem}
	}
	if err := parser.AdmitRules(parsed.Rules); err != nil {
		return nil, nil, err
	}
	actions, err := compileCanonicalActions(parsed)
	if err != nil {
		return nil, nil, parser.AtActionEntry(bundle.Sources, err)
	}
	actionPlan := actions.Plan()
	customRuntimes, err := compileCustomRuntimes(bundle, actionPlan)
	if err != nil {
		return nil, nil, err
	}

	root := bundle.RepoRoot
	provenance, err := compileSourceProvenanceWithTemplates(bundle, parsed.TemplateDependencies)
	if err != nil {
		return nil, nil, &rerrors.LockfileError{Message: "compute source digest", Cause: err}
	}

	// Normalize discovery for the post-compile world: the lockfile
	// will exist immediately after this run, and the "lockfile not
	// found" warning would otherwise be stale. Compute once and
	// thread it through both the lockfile JSON and the returned
	// CompiledPolicy so they agree (which keeps the lockfile bytes
	// stable across re-compiles).
	compiledDiscovery := bundle.Discovery.AfterCompiledLockfilePublication()

	conflicts := DetectConflicts(parsed.Rules)
	if conflicts == nil {
		conflicts = []Conflict{}
	}

	// Surface deprecated rules as warnings so compile output always
	// reminds the author they're sitting on legacy rules. Warnings
	// don't fail the compile; removal is user-driven.
	for _, r := range parsed.Rules {
		if !r.Deprecated {
			continue
		}
		w := "rule '" + r.ID + "' is deprecated"
		if r.DeprecatedSince != "" {
			w += " (since " + r.DeprecatedSince + ")"
		}
		if r.DeprecatedReplacedBy != "" {
			w += "; replaced by '" + r.DeprecatedReplacedBy + "'"
		}
		if r.DeprecatedReason != "" {
			w += ": " + r.DeprecatedReason
		}
		compiledDiscovery.Warnings = append(compiledDiscovery.Warnings, w)
	}
	compiledDiscovery.Warnings = append(compiledDiscovery.Warnings, braceVariableWarnings(parsed.Rules)...)
	compiledDiscovery.Warnings = append(compiledDiscovery.Warnings, ineffectiveFieldWarnings(parsed.Rules)...)

	payload := buildLockPayload(bundle, parsed, actionPlan, provenance, compilerVersion, compiledDiscovery, customRuntimes)
	if _, present := payload["lock_digest"]; present {
		return nil, nil, &rerrors.LockfileError{Message: "lockfile payload contains a premature lock digest"}
	}
	canonicalPayload, formattedSize, err := canonicalLockPayloadForEncoding(payload)
	if err != nil {
		return nil, nil, &rerrors.LockfileError{Message: "normalize lockfile payload", Cause: err}
	}
	body, err := encodeCanonicalLockfileWithSize(canonicalPayload, digestCanonicalJSON(canonicalPayload), formattedSize)
	if err != nil {
		return nil, nil, err
	}
	if err := templates.ValidateCurrentDependencies(parsed.TemplateDependencies); err != nil {
		return nil, nil, fmt.Errorf("template inputs changed while rendering policy: %w", err)
	}

	return &CompiledPolicy{
		RepoRoot:        root,
		LockfilePath:    ingest.LockfilePath,
		CompilerVersion: compilerVersion,
		FormatVersion:   LockfileFormatVersion,
		SourceDigest:    provenance.digest,
		DefaultMode:     parsed.DefaultMode,
		RuleCount:       len(parsed.Rules),
		ActionToolCount: len(actionPlan.Tools),
		ActionRuleCount: len(actionPlan.Rules),
		MCPToolCount:    hostMCPToolCount(actionPlan),
		SourceCount:     len(bundle.Sources),
		SourcePaths:     sourcePathsOf(bundle.Sources),
		CustomRuntimes:  customRuntimes,
		// Files that are no source stay out of the lockfile, whose bytes depend on
		// the sources alone.
		Warnings:  slices.Concat(compiledDiscovery.Warnings, bundle.UnreadPolicy(), misleadingPathWarnings(root, parsed.Rules), looseAlternativeWarnings(parsed.Rules)),
		Conflicts: conflicts,
		Discovery: compiledDiscovery,
	}, body, nil
}

// ComputeSourceDigest hashes a canonicalized JSON view of the source
// bundle. Canonicalization uses sorted keys and the compact separator
// form so byte-identical inputs produce byte-identical digests across
// platforms.
//
// Exported so the runtime evaluator can verify a lockfile's
// source_digest against the current source state during freshness
// validation.
func ComputeSourceDigest(bundle *ingest.SourceBundle) (string, error) {
	return ComputeSourceDigestWithContext(context.Background(), bundle)
}

// ComputeSourceDigestWithContext hashes a bounded source snapshot while
// honoring cancellation between dependency resolution and source records.
func ComputeSourceDigestWithContext(ctx context.Context, bundle *ingest.SourceBundle) (string, error) {
	if ctx == nil {
		return "", context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return computeSourceDigestWithContext(ctx, bundle)
}

func computeSourceDigestWithContext(ctx context.Context, bundle *ingest.SourceBundle) (string, error) {
	provenance, err := compileSourceProvenanceWithContext(ctx, bundle)
	if err != nil {
		return "", err
	}
	return provenance.digest, nil
}

type sourceProvenance struct {
	records []interface{}
	digest  string
}

func compileSourceProvenanceWithContext(ctx context.Context, bundle *ingest.SourceBundle) (sourceProvenance, error) {
	dependencies, err := parser.ResolveTemplateDependenciesWithContext(ctx, bundle)
	if err != nil {
		return sourceProvenance{}, err
	}
	return compileSourceProvenanceWithTemplatesContext(ctx, bundle, dependencies)
}

func compileSourceProvenanceWithTemplates(bundle *ingest.SourceBundle, dependencies []templates.Dependency) (sourceProvenance, error) {
	return compileSourceProvenanceWithTemplatesContext(context.Background(), bundle, dependencies)
}

func compileSourceProvenanceWithTemplatesContext(ctx context.Context, bundle *ingest.SourceBundle, dependencies []templates.Dependency) (sourceProvenance, error) {
	if ctx == nil {
		return sourceProvenance{}, context.Canceled
	}
	sources := make([]interface{}, 0, len(bundle.Sources))
	for _, source := range bundle.Sources {
		if err := ctx.Err(); err != nil {
			return sourceProvenance{}, err
		}
		sources = append(sources, sourceToMap(source))
	}
	digest, err := computeSourceDigestWithTemplatesContext(ctx, sources, dependencies)
	if err != nil {
		return sourceProvenance{}, err
	}
	return sourceProvenance{records: sources, digest: digest}, nil
}

func computeSourceDigestWithTemplates(sources []interface{}, dependencies []templates.Dependency) (string, error) {
	return computeSourceDigestWithTemplatesContext(context.Background(), sources, dependencies)
}

func computeSourceDigestWithTemplatesContext(ctx context.Context, sources []interface{}, dependencies []templates.Dependency) (string, error) {
	if ctx == nil {
		return "", context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	digest, err := computeSerializedSourceDigest(sources)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(dependencies) > 0 {
		if err := templates.ValidateDependencies(dependencies); err != nil {
			return "", err
		}
		body, err := encodeCanonicalJSON(map[string]interface{}{
			"source_digest": digest, "template_dependencies": dependencies,
		})
		if err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		digest = digestCanonicalJSON(body)
	}
	return digest, nil
}

func computeSerializedSourceDigest(sources []interface{}) (string, error) {
	canonical := map[string]interface{}{
		"source_precedence": stringifyKinds(policy.SourcePrecedence()),
		"sources":           sources,
	}
	return jsonhash.SHA256(canonical)
}

// stringifyKinds turns a []SourceKind into a []string so it serializes
// as a clean JSON array of plain strings rather than any custom kind
// type wrapping.
func stringifyKinds(kinds []policy.SourceKind) []string {
	out := make([]string, len(kinds))
	for i, k := range kinds {
		out[i] = string(k)
	}
	return out
}

// encodeCanonicalJSON encodes digest input as compact JSON. json.Marshal sorts
// string-keyed maps deterministically and returns any encoding error directly;
// this wrapper performs no additional whitespace transformation.
func encodeCanonicalJSON(v interface{}) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// normalizeLockPayload freezes custom marshalers and typed numeric fields into
// the exact generic JSON tree that the runtime decoder later verifies. Digest
// computation and emitted bytes therefore share one representation.
func normalizeLockPayload(payload map[string]interface{}) (map[string]interface{}, error) {
	normalized, err := normalizeJSONValue(payload)
	if err != nil {
		return nil, err
	}
	object, ok := normalized.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("normalized lockfile is not an object")
	}
	return object, nil
}

func canonicalLockPayloadForEncoding(payload map[string]interface{}) ([]byte, int, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	return canonicalizeJSONObjectsIfNeeded(data)
}

func normalizeJSONValue(value interface{}) (interface{}, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return decodeNormalizedJSON(data)
}

func decodeNormalizedJSON(data []byte) (interface{}, error) {
	var normalized interface{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&normalized); err != nil {
		return nil, err
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("normalized value contains trailing JSON")
	}
	return normalized, nil
}

func canonicalizeJSONObjectsIfNeeded(data []byte) ([]byte, int, error) {
	ordered, formattedSize, err := inspectCanonicalJSON(data)
	if err != nil {
		return nil, 0, err
	}
	if ordered {
		return data, formattedSize, nil
	}
	canonical := jsontext.Value(append([]byte(nil), data...))
	if err := canonical.Format(jsontext.ReorderRawObjects(true), jsontext.EscapeForHTML(true)); err != nil {
		return nil, 0, err
	}
	return canonical, formattedSize, nil
}

func inspectCanonicalJSON(data []byte) (bool, int, error) {
	type frame struct {
		kind      byte
		expectKey bool
		previous  []byte
	}
	stack := make([]frame, 0, 16)
	ordered := true
	formattedSize := len(data)
	for index := 0; index < len(data); index++ {
		switch data[index] {
		case '{':
			stack = append(stack, frame{kind: '{', expectKey: true})
			if index+1 < len(data) && data[index+1] != '}' {
				formattedSize += 1 + 2*len(stack)
			}
		case '[':
			stack = append(stack, frame{kind: '['})
			if index+1 < len(data) && data[index+1] != ']' {
				formattedSize += 1 + 2*len(stack)
			}
		case '}', ']':
			if len(stack) == 0 || (data[index] == '}' && stack[len(stack)-1].kind != '{') || (data[index] == ']' && stack[len(stack)-1].kind != '[') {
				return false, 0, fmt.Errorf("JSON container is unbalanced")
			}
			opening := stack[len(stack)-1].kind
			stack = stack[:len(stack)-1]
			if index == 0 || data[index-1] != opening {
				formattedSize += 1 + 2*len(stack)
			}
		case ',':
			formattedSize += 1 + 2*len(stack)
			if len(stack) > 0 && stack[len(stack)-1].kind == '{' {
				stack[len(stack)-1].expectKey = true
			}
		case ':':
			formattedSize++
		case '"':
			end, simple, err := scanJSONString(data, index)
			if err != nil {
				return false, 0, err
			}
			if len(stack) > 0 && stack[len(stack)-1].kind == '{' && stack[len(stack)-1].expectKey {
				if !simple {
					ordered = false
				}
				key := data[index+1 : end]
				frame := &stack[len(stack)-1]
				if frame.previous != nil && bytes.Compare(key, frame.previous) <= 0 {
					ordered = false
				}
				frame.previous = key
				frame.expectKey = false
			}
			index = end
		}
	}
	if len(stack) != 0 {
		return false, 0, fmt.Errorf("JSON container is not closed")
	}
	return ordered, formattedSize, nil
}

func scanJSONString(data []byte, start int) (end int, simple bool, err error) {
	simple = true
	for index := start + 1; index < len(data); index++ {
		switch data[index] {
		case '"':
			return index, simple, nil
		case '\\':
			simple = false
			index++
			if index >= len(data) {
				return 0, false, fmt.Errorf("JSON string escape is truncated")
			}
		default:
			if data[index] >= 0x80 {
				simple = false
			}
		}
	}
	return 0, false, fmt.Errorf("JSON string is not closed")
}

// ComputeLockDigest returns the canonical SHA-256 digest of the complete
// lockfile payload except for the lock_digest field itself. It binds embedded
// rules and discovery metadata in addition to the independently verified
// policy-source digest.
func ComputeLockDigest(payload map[string]interface{}) (string, error) {
	canonical := make(map[string]interface{}, len(payload))
	for key, value := range payload {
		if key != "lock_digest" {
			canonical[key] = value
		}
	}
	data, err := encodeCanonicalJSON(canonical)
	if err != nil {
		return "", err
	}
	return digestCanonicalJSON(data), nil
}

func digestCanonicalJSON(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// ValidateEmbeddedRules binds the rules, the action plan, and the default mode
// of a lockfile back to the parsed policy sources. A valid self-digest alone
// would accept a lockfile whose rules somebody edited. With moved, the line of an
// inline block that a rule names may be an older one. The digest of a custom
// runtime is compared where that runtime is used.
func ValidateEmbeddedRules(payload map[string]interface{}, parsed *parser.ParsedPolicy, moved bool) error {
	expected := make([]interface{}, 0, len(parsed.Rules))
	for _, rule := range parsed.Rules {
		expected = append(expected, ruleToMap(rule))
	}
	expectedData, err := encodeCanonicalJSON(expected)
	if err != nil {
		return &rerrors.LockfileError{Message: "encode rules parsed from current policy sources", Cause: err}
	}
	actualData, err := encodeCanonicalJSON(payload["rules"])
	if err != nil {
		return &rerrors.LockfileError{Message: "encode embedded lockfile rules", Cause: err}
	}
	if !bytes.Equal(actualData, expectedData) && !(moved && equalRulesOnOtherLines(actualData, expectedData)) {
		return &rerrors.LockfileError{Message: "compiled lockfile rules do not match the current policy sources"}
	}
	expectedActions, err := compileCanonicalActions(parsed)
	if err != nil {
		return &rerrors.LockfileError{Message: "compile actions parsed from current policy sources", Cause: err}
	}
	actualActions, present := payload["actions"]
	if !present {
		return &rerrors.LockfileError{Message: "compiled lockfile action plan does not match the current policy sources"}
	}
	expectedActionsValue, err := normalizeJSONValue(expectedActions.Plan())
	if err != nil {
		return &rerrors.LockfileError{Message: "normalize action plan parsed from current policy sources", Cause: err}
	}
	expectedActionsData, err := encodeCanonicalJSON(expectedActionsValue)
	if err != nil {
		return &rerrors.LockfileError{Message: "encode action plan parsed from current policy sources", Cause: err}
	}
	actualActionsData, err := encodeCanonicalJSON(actualActions)
	if err != nil {
		return &rerrors.LockfileError{Message: "encode embedded lockfile action plan", Cause: err}
	}
	if !bytes.Equal(actualActionsData, expectedActionsData) {
		return &rerrors.LockfileError{Message: "compiled lockfile action plan does not match the current policy sources"}
	}
	if mode, _ := payload["default_mode"].(string); mode != string(parsed.DefaultMode) {
		return &rerrors.LockfileError{Message: "compiled lockfile default_mode does not match the current policy sources"}
	}
	return nil
}

// equalRulesOnOtherLines compares two rule lists apart from the line of the
// inline block that each rule names.
func equalRulesOnOtherLines(one, other []byte) bool {
	withoutLines := func(data []byte) []map[string]json.RawMessage {
		var rules []map[string]json.RawMessage
		if json.Unmarshal(data, &rules) != nil {
			return nil
		}
		for _, rule := range rules {
			delete(rule, "source_block_id")
		}
		return rules
	}
	rules, others := withoutLines(one), withoutLines(other)
	return rules != nil && slices.EqualFunc(rules, others, func(rule, other map[string]json.RawMessage) bool {
		return maps.EqualFunc(rule, other, func(value, other json.RawMessage) bool { return bytes.Equal(value, other) })
	})
}

// buildLockPayload assembles the full lockfile object that gets
// written to disk. Field order doesn't matter for output (the writer
// uses sort_keys), but inclusion does.
//
// The discovery argument is the POST-compile-normalized discovery
// (lockfile path set, missing-lockfile warning stripped) so that
// re-compiles produce byte-identical lockfiles.
func buildLockPayload(
	bundle *ingest.SourceBundle,
	parsed *parser.ParsedPolicy,
	actions action.Plan,
	provenance sourceProvenance,
	compilerVersion string,
	discovery ingest.DiscoveryResult,
	customRuntimes []customruntime.Summary,
) map[string]interface{} {
	rulesOut := make([]interface{}, 0, len(parsed.Rules))
	for _, r := range parsed.Rules {
		rulesOut = append(rulesOut, ruleToMap(r))
	}

	payload := map[string]interface{}{
		"$schema":           LockfileSchema(),
		"compiler_version":  compilerVersion,
		"format_version":    LockfileFormatVersion,
		"repo_root":         PortableRepoRoot,
		"default_mode":      string(parsed.DefaultMode),
		"rule_count":        len(parsed.Rules),
		"source_count":      len(bundle.Sources),
		"source_digest":     provenance.digest,
		"source_precedence": stringifyKinds(policy.SourcePrecedence()),
		"discovery":         discoveryToMap(discovery),
		"sources":           provenance.records,
		"rules":             rulesOut,
		"actions":           actions,
	}
	if len(parsed.TemplateDependencies) > 0 {
		payload["template_dependencies"] = parsed.TemplateDependencies
	}
	if len(customRuntimes) > 0 {
		out := make([]interface{}, 0, len(customRuntimes))
		for _, summary := range customRuntimes {
			degradedRoutes := append([]string{}, summary.DegradedRoutes...)
			out = append(out, map[string]interface{}{
				"name": summary.Name, "runtime": summary.Runtime,
				"manifest_digest": summary.ManifestDigest, "route_count": summary.RouteCount,
				"degraded_routes": degradedRoutes,
			})
		}
		payload["custom_runtimes"] = out
	}
	return payload
}

func compileCustomRuntimes(bundle *ingest.SourceBundle, actions action.Plan) ([]customruntime.Summary, error) {
	summaries := []customruntime.Summary{}
	configured := map[string]struct{}{}
	for _, source := range bundle.Sources {
		if source.Kind != policy.SourceCustomRuntime {
			continue
		}
		manifest, err := customruntime.DecodeManifest([]byte(source.Content))
		if err != nil {
			return nil, &rerrors.PolicySourceError{Message: "invalid custom runtime " + source.Path, Cause: err}
		}
		if filepath.Base(source.Path) != manifest.Name+".json" {
			return nil, &rerrors.PolicySourceError{Message: fmt.Sprintf("custom runtime %s must be named %s.json", source.Path, manifest.Name)}
		}
		if _, duplicate := configured[manifest.Runtime()]; duplicate {
			return nil, &rerrors.PolicySourceError{Message: "duplicate custom runtime identity " + manifest.Runtime()}
		}
		configured[manifest.Runtime()] = struct{}{}
		summary, err := manifest.Summary()
		if err != nil {
			return nil, &rerrors.PolicySourceError{Message: "encode custom runtime identity " + source.Path, Cause: err}
		}
		summaries = append(summaries, summary)
	}
	for _, tool := range actions.Tools {
		if tool.Transport == action.TransportHostMCP {
			platform := string(tool.Platform)
			if strings.HasPrefix(platform, "custom:") {
				if _, ok := configured[platform]; !ok {
					return nil, &rerrors.PolicySourceError{Message: "action tool references unconfigured custom runtime " + platform}
				}
			}
		}
	}
	return summaries, nil
}

func hostMCPToolCount(plan action.Plan) int {
	count := 0
	for _, tool := range plan.Tools {
		if tool.Transport == action.TransportHostMCP {
			count++
		}
	}
	return count
}

// ruleToMap converts a Rule to the generic object used by the canonical lock
// payload. It omits empty optional fields so absent values do not become JSON
// null or change an otherwise identical rule's serialized identity.
func ruleToMap(r policy.Rule) map[string]interface{} {
	m := map[string]interface{}{
		"id":      r.ID,
		"kind":    string(r.Kind),
		"message": r.Message,
	}
	if r.Mode != "" {
		m["mode"] = string(r.Mode)
	}
	if len(r.Paths) > 0 {
		m["paths"] = r.Paths
	}
	if len(r.ExcludePaths) > 0 {
		m["exclude_paths"] = r.ExcludePaths
	}
	if len(r.BeforePaths) > 0 {
		m["before_paths"] = r.BeforePaths
	}
	if len(r.WhenPaths) > 0 {
		m["when_paths"] = r.WhenPaths
	}
	if len(r.Commands) > 0 {
		m["commands"] = r.Commands
	}
	if len(r.Claims) > 0 {
		m["claims"] = r.Claims
	}
	if r.CommandMatch != "" {
		m["command_match"] = string(r.CommandMatch)
	}
	if r.Handoff {
		m["handoff"] = true
	}
	if r.Challenge != nil {
		m["challenge"] = map[string]interface{}{"mode": string(r.Challenge.Mode), "accept": r.Challenge.Accept}
	}
	if len(r.TestPaths) > 0 {
		m["test_paths"] = r.TestPaths
	}
	if r.Cover != "" {
		m["cover"] = string(r.Cover)
	}
	if len(r.RequiredFiles) > 0 {
		out := make([]interface{}, len(r.RequiredFiles))
		for i, rf := range r.RequiredFiles {
			entry := map[string]interface{}{"path": rf.Path}
			if rf.MaxAgeHours > 0 {
				entry["max_age_hours"] = rf.MaxAgeHours
			}
			if rf.Optional {
				entry["optional"] = true
			}
			out[i] = entry
		}
		m["required_files"] = out
	}
	if len(r.Evidence) > 0 {
		out := make([]interface{}, len(r.Evidence))
		for i, e := range r.Evidence {
			entry := map[string]interface{}{"file": e.File}
			if e.MustExist {
				entry["must_exist"] = true
			}
			if len(e.MustContain) > 0 {
				entry["must_contain"] = e.MustContain
			}
			if e.MustNotContain != "" {
				entry["must_not_contain"] = e.MustNotContain
			}
			if e.MaxLineCount > 0 {
				entry["max_line_count"] = e.MaxLineCount
			}
			if e.Optional {
				entry["optional"] = true
			}
			out[i] = entry
		}
		m["evidence"] = out
	}
	if len(r.Checks) > 0 {
		out := make([]interface{}, len(r.Checks))
		for i, c := range r.Checks {
			out[i] = checkToMap(c)
		}
		m["checks"] = out
	}
	if r.Script != "" {
		m["script"] = r.Script
	}
	if len(r.Args) > 0 {
		m["args"] = r.Args
	}
	if r.TimeoutSec > 0 {
		m["timeout_sec"] = r.TimeoutSec
	}
	if r.KillTimeoutSec > 0 {
		m["kill_timeout_sec"] = r.KillTimeoutSec
	}
	if len(r.CacheInputs) > 0 {
		m["cache_inputs"] = r.CacheInputs
	}
	if r.RecipeContract != "" {
		m["recipe_contract"] = string(r.RecipeContract)
	}
	if len(r.Assurance) > 0 {
		out := make([]interface{}, len(r.Assurance))
		for i, gate := range r.Assurance {
			out[i] = assuranceGateToMap(gate)
		}
		m["assurance"] = out
	}
	if r.SourcePath != "" {
		m["source_path"] = r.SourcePath
	}
	if r.SourceBlockID != "" {
		m["source_block_id"] = r.SourceBlockID
	}
	// W31 deprecation fields -- only serialised when the rule is
	// actually deprecated (keeps clean rules' lockfile entries
	// unchanged and preserves byte-stability).
	if r.Deprecated {
		m["deprecated"] = true
		if r.DeprecatedReason != "" {
			m["deprecated_reason"] = r.DeprecatedReason
		}
		if r.DeprecatedSince != "" {
			m["deprecated_since"] = r.DeprecatedSince
		}
		if r.DeprecatedReplacedBy != "" {
			m["deprecated_replaced_by"] = r.DeprecatedReplacedBy
		}
	}
	// W17 monorepo scope fields -- only emitted when the rule was
	// declared inside a `scopes:` block. Global rules look exactly
	// the same as before, preserving lockfile byte stability for
	// non-monorepo repos.
	if len(r.ScopePaths) > 0 {
		m["scope_paths"] = r.ScopePaths
	}
	if r.ScopeID != "" {
		m["scope_id"] = r.ScopeID
	}
	return m
}

func assuranceGateToMap(g policy.AssuranceGate) map[string]interface{} {
	m := map[string]interface{}{"id": g.ID, "type": string(g.Type)}
	putStrings := func(key string, values []string) {
		if len(values) > 0 {
			m[key] = values
		}
	}
	putStrings("applicable_if", g.ApplicableIf)
	putStrings("scan_paths", g.ScanPaths)
	putStrings("exclude_paths", g.ExcludePaths)
	if len(g.Exemptions) > 0 {
		items := make([]interface{}, len(g.Exemptions))
		for i, exemption := range g.Exemptions {
			items[i] = map[string]interface{}{"path": exemption.Path, "reason": exemption.Reason}
		}
		m["exemptions"] = items
	}
	putStrings("allowed_root_entries", g.AllowedRootEntries)
	putStrings("required_root_entries", g.RequiredRootEntries)
	putStrings("forbidden_root_entries", g.ForbiddenRootEntries)
	putStrings("reserved_dirs", g.ReservedDirs)
	if g.AllowHiddenEntries {
		m["allow_hidden_entries"] = true
	}
	putStrings("allowed_extensions", g.AllowedExtensions)
	putStrings("manifest_paths", g.ManifestPaths)
	putStrings("manifest_markers", g.ManifestMarkers)
	putStrings("dependency_sections", g.DependencySections)
	putStrings("allowed_version_prefixes", g.AllowedVersionPrefixes)
	if g.PackageManager != "" {
		m["package_manager"] = g.PackageManager
	}
	putStrings("site_patterns", g.SitePatterns)
	putStrings("guard_markers", g.GuardMarkers)
	if g.MarkerWindowLines > 0 {
		m["marker_window_lines"] = g.MarkerWindowLines
	}
	putStrings("commands", g.Commands)
	if g.CommandPolicy != "" {
		m["command_policy"] = g.CommandPolicy
	}
	if g.ProofFile != "" {
		m["proof_file"] = g.ProofFile
	}
	if g.MinSamples > 0 {
		m["min_samples"] = g.MinSamples
	}
	if g.MaxAgeHours > 0 {
		m["max_age_hours"] = g.MaxAgeHours
	}
	return m
}

// checkToMap serializes one composite-rule sub-check, omitting fields
// that aren't relevant for its kind (omitempty contract).
func checkToMap(c policy.Check) map[string]interface{} {
	m := map[string]interface{}{"kind": string(c.Kind)}
	if c.Path != "" {
		m["path"] = c.Path
	}
	if c.MaxAgeHours > 0 {
		m["max_age_hours"] = c.MaxAgeHours
	}
	if c.File != "" {
		m["file"] = c.File
	}
	if c.MustExist {
		m["must_exist"] = true
	}
	if len(c.MustContain) > 0 {
		m["must_contain"] = c.MustContain
	}
	if c.MustNotContain != "" {
		m["must_not_contain"] = c.MustNotContain
	}
	if c.MaxLineCount > 0 {
		m["max_line_count"] = c.MaxLineCount
	}
	if c.Script != "" {
		m["script"] = c.Script
	}
	if len(c.Args) > 0 {
		m["args"] = c.Args
	}
	if c.TimeoutSec > 0 {
		m["timeout_sec"] = c.TimeoutSec
	}
	if len(c.CacheInputs) > 0 {
		m["cache_inputs"] = c.CacheInputs
	}
	if len(c.Paths) > 0 {
		m["paths"] = c.Paths
	}
	if len(c.Commands) > 0 {
		m["commands"] = c.Commands
	}
	if len(c.Claims) > 0 {
		m["claims"] = c.Claims
	}
	if c.CommandMatch != "" {
		m["command_match"] = string(c.CommandMatch)
	}
	if c.Optional {
		m["optional"] = true
	}
	return m
}

// sourceToMap converts private source input into public provenance.
func sourceToMap(s policy.PolicySource) map[string]interface{} {
	// Git for Windows checks text out with CRLF, and that is the same policy.
	contentDigest := sha256.Sum256([]byte(strings.ReplaceAll(s.Content, "\r\n", "\n")))
	m := map[string]interface{}{
		"kind":           string(s.Kind),
		"path":           s.Path,
		"content_sha256": hex.EncodeToString(contentDigest[:]),
	}
	if s.BlockID != "" {
		m["block_id"] = s.BlockID
	}
	if s.LineStart != 0 {
		m["line_start"] = s.LineStart
	}
	return m
}

// discoveryToMap renders the discovery result with pointer fields expanded
// (nil -> absent key) for a stable lockfile shape.
func discoveryToMap(d ingest.DiscoveryResult) map[string]interface{} {
	m := map[string]interface{}{
		"start_path":        PortableRepoRoot,
		"repo_root":         PortableRepoRoot,
		"discovered":        d.Discovered,
		"config_candidates": d.ConfigCandidates,
		"policy_paths":      d.PolicyPaths,
		"warnings":          d.Warnings,
	}
	if d.ClaudePath != nil {
		m["claude_path"] = *d.ClaudePath
	}
	if d.AgentsPath != nil {
		m["agents_path"] = *d.AgentsPath
	}
	if d.StartMDPath != nil {
		m["start_md_path"] = *d.StartMDPath
	}
	if d.ConfigPath != nil {
		m["config_path"] = *d.ConfigPath
	}
	if d.LockfilePath != nil {
		m["lockfile_path"] = *d.LockfilePath
	}
	return m
}

// ValidateLockfileEnvelope verifies current lockfile metadata independent of
// policy contents. Callers must migrate the payload before invoking it.
func ValidateLockfileEnvelope(payload map[string]interface{}) error {
	formatVersion, _ := payload["format_version"].(string)
	if formatVersion != LockfileFormatVersion {
		return &rerrors.LockfileError{Message: "compiled lockfile format_version does not match this checker; re-run `reconc refresh`"}
	}
	schemaURL, _ := payload["$schema"].(string)
	if !schema.AcceptsVersion(schema.PolicyLock, LockfileFormatVersion, schemaURL) {
		return &rerrors.LockfileError{Message: "compiled lockfile schema does not match this checker; re-run `reconc refresh`"}
	}
	if root, _ := payload["repo_root"].(string); root != PortableRepoRoot {
		return &rerrors.LockfileError{Message: "compiled lockfile repo_root must use the portable '.' marker; re-run `reconc refresh`"}
	}
	discovery, ok := payload["discovery"].(map[string]interface{})
	if !ok {
		return &rerrors.LockfileError{Message: "compiled lockfile discovery must contain an object; re-run `reconc refresh`"}
	}
	for _, field := range []string{"repo_root", "start_path"} {
		if value, _ := discovery[field].(string); value != PortableRepoRoot {
			return &rerrors.LockfileError{Message: "compiled lockfile discovery." + field + " must use the portable '.' marker; re-run `reconc refresh`"}
		}
	}
	if err := validateCompiledSources(payload); err != nil {
		return err
	}
	storedDigest, _ := payload["lock_digest"].(string)
	decodedDigest, err := hex.DecodeString(storedDigest)
	if err != nil || len(decodedDigest) != sha256.Size {
		return &rerrors.LockfileError{Message: "compiled lockfile lock_digest is missing or invalid; re-run `reconc refresh`"}
	}
	computedDigest, err := ComputeLockDigest(payload)
	if err != nil {
		return &rerrors.LockfileError{Message: "compute compiled lockfile digest", Cause: err}
	}
	if storedDigest != computedDigest {
		return &rerrors.LockfileError{Message: "compiled lockfile payload digest does not match its contents; re-run `reconc refresh`"}
	}
	return nil
}

func validateCompiledSources(payload map[string]interface{}) error {
	raw, ok := payload["sources"].([]interface{})
	if !ok {
		return &rerrors.LockfileError{Message: "compiled lockfile sources must contain a list; re-run `reconc refresh`"}
	}
	for index, item := range raw {
		source, ok := item.(map[string]interface{})
		if !ok {
			return &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile sources[%d] must contain an object; re-run `reconc refresh`", index)}
		}
		kind, _ := source["kind"].(string)
		if !sourceKindValid(policy.SourceKind(kind)) {
			return &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile sources[%d].kind is invalid; re-run `reconc refresh`", index)}
		}
		sourcePath, _ := source["path"].(string)
		if !portableSourcePath(sourcePath) {
			return &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile sources[%d].path must be portable; re-run `reconc refresh`", index)}
		}
		digest, _ := source["content_sha256"].(string)
		decoded, err := hex.DecodeString(digest)
		if err != nil || len(decoded) != sha256.Size {
			return &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile sources[%d].content_sha256 is invalid; re-run `reconc refresh`", index)}
		}
		if _, leaked := source["content"]; leaked {
			return &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile sources[%d] contains a raw source body; re-run `reconc refresh`", index)}
		}
	}
	return nil
}

func portableSourcePath(value string) bool {
	cleaned := strings.TrimSpace(value)
	if cleaned == "" || cleaned != value || strings.Contains(cleaned, `\`) ||
		pathidentity.Rooted(cleaned) || pathidentity.EscapesLexically(cleaned) {
		return false
	}
	return cleaned != "." && path.Clean(cleaned) == cleaned
}

func sourceKindValid(kind policy.SourceKind) bool {
	return policy.SourceRank(kind) >= 0
}

func encodeCanonicalLockfileWithSize(canonical []byte, digest string, formattedSize int) ([]byte, error) {
	offset, member, err := canonicalStringFieldInsertion(canonical, "lock_digest", digest)
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "add lockfile digest", Cause: err}
	}
	formatted, err := indentCanonicalJSONWithField(canonical, offset, member, formattedSize)
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "format lockfile", Cause: err}
	}
	formatted = append(formatted, '\n')
	if int64(len(formatted)) > MaxLockfileBytes {
		return nil, &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile exceeds %d bytes", MaxLockfileBytes)}
	}
	return formatted, nil
}

func indentCanonicalJSONWithField(compact []byte, offset int, member []byte, formattedSize int) ([]byte, error) {
	nameEnd, _, err := scanJSONString(member, 0)
	if err != nil || nameEnd+1 >= len(member) || member[nameEnd+1] != ':' {
		return nil, fmt.Errorf("canonical JSON member is malformed")
	}
	appendMember := func(destination []byte) []byte {
		destination = append(destination, member[:nameEnd+2]...)
		destination = append(destination, ' ')
		return append(destination, member[nameEnd+2:]...)
	}
	empty := len(compact) == 2 && offset == 1
	if empty {
		formattedSize += len(member) + 4
	} else {
		formattedSize += len(member) + 5
	}
	formatted := make([]byte, 0, formattedSize)
	stack := make([]byte, 0, 16)
	inString := false
	escaped := false
	appendIndent := func(depth int) {
		for range depth {
			formatted = append(formatted, ' ', ' ')
		}
	}
	for index, char := range compact {
		if index == offset {
			switch {
			case empty:
				formatted = append(formatted, '\n', ' ', ' ')
				formatted = appendMember(formatted)
				formatted = append(formatted, '\n')
			case offset == 1:
				formatted = appendMember(formatted)
				formatted = append(formatted, ',', '\n', ' ', ' ')
			default:
				formatted = append(formatted, ',', '\n', ' ', ' ')
				formatted = appendMember(formatted)
			}
		}
		if inString {
			formatted = append(formatted, char)
			if escaped {
				escaped = false
				continue
			}
			if char == '\\' {
				escaped = true
			} else if char == '"' {
				inString = false
			}
			continue
		}
		switch char {
		case '"':
			inString = true
			formatted = append(formatted, char)
		case '{', '[':
			stack = append(stack, char)
			formatted = append(formatted, char)
			if index+1 < len(compact) && !((char == '{' && compact[index+1] == '}') || (char == '[' && compact[index+1] == ']')) {
				formatted = append(formatted, '\n')
				appendIndent(len(stack))
			}
		case '}', ']':
			opening := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if index == 0 || compact[index-1] != opening {
				formatted = append(formatted, '\n')
				appendIndent(len(stack))
			}
			formatted = append(formatted, char)
		case ',':
			formatted = append(formatted, ',', '\n')
			appendIndent(len(stack))
		case ':':
			formatted = append(formatted, ':', ' ')
		default:
			formatted = append(formatted, char)
		}
	}
	return formatted, nil
}

func canonicalStringFieldInsertion(canonical []byte, name, value string) (int, []byte, error) {
	decoder := jsontext.NewDecoder(bytes.NewReader(canonical))
	opening, err := decoder.ReadToken()
	if err != nil || opening.Kind() != jsontext.KindBeginObject {
		return 0, nil, fmt.Errorf("canonical lockfile payload must be an object")
	}
	member, err := json.Marshal(name)
	if err != nil {
		return 0, nil, err
	}
	encodedValue, err := json.Marshal(value)
	if err != nil {
		return 0, nil, err
	}
	member = append(member, ':')
	member = append(member, encodedValue...)
	previousEnd := int(decoder.InputOffset())
	for decoder.PeekKind() != jsontext.KindEndObject {
		key, err := decoder.ReadToken()
		if err != nil {
			return 0, nil, err
		}
		if key.Kind() != jsontext.KindString {
			return 0, nil, fmt.Errorf("canonical lockfile object key is not a string")
		}
		if key.String() == name {
			return 0, nil, fmt.Errorf("canonical lockfile payload already contains %s", name)
		}
		if key.String() > name {
			return previousEnd, member, nil
		}
		if err := decoder.SkipValue(); err != nil {
			return 0, nil, err
		}
		previousEnd = int(decoder.InputOffset())
	}
	return previousEnd, member, nil
}

func writeLockfile(repoRoot string, body []byte) error {
	full := filepath.Join(repoRoot, ingest.LockfilePath)
	if _, err := atomicfile.WritePrivateIfChanged(full, body, 0o644); err != nil {
		return &rerrors.LockfileError{Message: "write lockfile", Cause: err}
	}
	return nil
}

// templateCaptureKinds are the rule kinds whose glob fields compile
// {var} patterns into template captures. Every other kind matches globs
// through doublestar, where {task_id} is a one-element brace group
// matching the LITERAL text "task_id" - almost never what the author
// meant.
var templateCaptureKinds = map[policy.Kind]struct{}{
	policy.KindRequireFreshFile: {},
	policy.KindRequireEvidence:  {},
	policy.KindRequireScript:    {},
	policy.KindAllOf:            {},
	policy.KindAnyOf:            {},
	policy.KindNot:              {},
	policy.KindCoupleChange:     {},
}

// braceVariableWarnings flags {identifier} brace groups in glob fields
// of kinds without template capture, so a misauthored rule fails loud
// at compile time instead of silently matching one literal path.
func braceVariableWarnings(rules []policy.Rule) []string {
	type globField struct {
		name     string
		patterns []string
	}
	warnings := []string{}
	for _, r := range rules {
		fields := []globField{{"scope_paths", r.ScopePaths}}
		if _, captures := templateCaptureKinds[r.Kind]; !captures {
			fields = append(fields,
				globField{"when_paths", r.WhenPaths},
				globField{"paths", r.Paths},
				globField{"exclude_paths", r.ExcludePaths},
				globField{"before_paths", r.BeforePaths},
			)
		}
		warnings = append(warnings, uncapturedCheckPathWarnings(r)...)
		for _, field := range fields {
			for _, pattern := range field.patterns {
				variables, err := templates.Variables(pattern)
				if err != nil {
					warnings = append(warnings, fmt.Sprintf(
						"rule '%s': %s pattern %q has invalid template syntax: %v",
						r.ID, field.name, pattern, err))
					continue
				}
				if len(variables) > 0 {
					match := pattern[variables[0].Start:variables[0].End]
					warnings = append(warnings, fmt.Sprintf(
						"rule '%s': %s pattern %q uses %s, but kind %s does not capture template variables; doublestar matches it as the literal text %q",
						r.ID, field.name, pattern, match, r.Kind, strings.Trim(match, "{}")))
				}
			}
		}
	}
	return warnings
}

// ineffectiveFieldWarnings flags fields that the published schemas admit but
// the evaluation of the kind never reads.
func ineffectiveFieldWarnings(rules []policy.Rule) []string {
	warnings := []string{}
	for _, r := range rules {
		warnings = append(warnings, narrowForbidWarnings(r)...)
		if r.Kind == policy.KindDenyWrite && len(r.WhenPaths) > 0 {
			warnings = append(warnings, fmt.Sprintf(
				"rule '%s': when_paths has no effect on deny_write, which always denies its paths; remove it, or use kind all_of with these when_paths and a deny_write check",
				r.ID))
		}
		for index, check := range r.Checks {
			if check.Optional && check.Kind != policy.KindRequireFreshFile && check.Kind != policy.KindRequireEvidence {
				warnings = append(warnings, fmt.Sprintf(
					"rule '%s': check %d %s is not optional; optional applies only to require_fresh_file and require_evidence",
					r.ID, index+1, check.Kind))
			}
		}
	}
	return warnings
}

// narrowForbidWarnings flags forbidden commands that let through what their author
// most likely meant. An explicit command_match says that the narrow reading is meant.
func narrowForbidWarnings(r policy.Rule) []string {
	warnings := []string{}
	flag := func(commands []string, given bool) {
		for _, command := range commands {
			words := strings.Fields(command)
			switch {
			case len(words) > 1 && words[len(words)-1] == "*":
				warnings = append(warnings, fmt.Sprintf(
					"rule '%s': the * in %q stands for itself; write %q with command_match: prefix to forbid it with every argument",
					r.ID, command, strings.Join(words[:len(words)-1], " ")))
			case !given && !shellcommand.StartsOthers(command):
				warnings = append(warnings, fmt.Sprintf(
					"rule '%s': forbids only exactly %q, so %q passes; add command_match: prefix to forbid it with every argument, or command_match: exact to keep it",
					r.ID, command, command+" ..."))
			}
		}
	}
	if r.Kind == policy.KindForbidCommand {
		flag(r.Commands, r.CommandMatchGiven)
	}
	for _, check := range r.Checks {
		if check.Kind == policy.KindForbidCommand {
			flag(check.Commands, check.CommandMatchGiven)
		}
	}
	return warnings
}

// uncapturedCheckPathWarnings flags composite sub-check path variables that
// the rule's when_paths never capture; at runtime such a check fails closed.
func uncapturedCheckPathWarnings(r policy.Rule) []string {
	if len(r.Checks) == 0 {
		return nil
	}
	captured := map[string]bool{}
	for _, pattern := range r.WhenPaths {
		variables, err := templates.Variables(pattern)
		if err != nil {
			continue
		}
		for _, variable := range variables {
			captured[variable.Name] = true
		}
	}
	warnings := []string{}
	for index, check := range r.Checks {
		for _, pattern := range check.Paths {
			variables, err := templates.Variables(pattern)
			if err != nil {
				continue
			}
			for _, variable := range variables {
				if !captured[variable.Name] {
					warnings = append(warnings, fmt.Sprintf(
						"rule '%s': check %d %s path %q uses {%s}, which when_paths does not capture; the check fails closed",
						r.ID, index+1, check.Kind, pattern, variable.Name))
				}
			}
		}
	}
	return warnings
}

// sourcePathsOf returns the path strings of every source in the bundle.
// Used for surfacing "what got compiled" in the CompiledPolicy.
func sourcePathsOf(sources []policy.PolicySource) []string {
	out := make([]string, len(sources))
	for i, s := range sources {
		out[i] = s.Path
	}
	return out
}
