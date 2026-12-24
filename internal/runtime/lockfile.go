package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/compiler"
	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/parser"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/strictjson"
)

const maxLockfileBytes = compiler.MaxLockfileBytes

const (
	maxLockfileJSONDepth = action.MaxJSONDepth + 2*action.MaxConditionDepth + 16
	maxLockfileJSONItems = 1 << 20
)

// --- Lockfile loading + freshness ---

type decodedLockfile struct {
	payload     map[string]interface{}
	migrated    bool
	byteHash    [sha256.Size]byte
	rulesJSON   []byte
	actionsJSON []byte
	actions     *action.CompiledPlan
	envelope    *runtimeEnvelope
	rules       []policy.Rule
	// outdated marks a policy compiled in memory because the stored lockfile
	// no longer states what its unchanged sources compile to.
	outdated bool
	// newer marks an outdated lockfile that a newer Reconc wrote.
	newer bool
}

// PolicyLockfileSummary contains the bounded metadata needed by status
// surfaces after one complete lockfile validation. The decoded runtime plan
// remains private to the evaluator; callers must not retain it as a cache.
type PolicyLockfileSummary struct {
	RuleCount   int
	SourceCount int
	DefaultMode policy.Mode
	// Outdated reports that the policy is unchanged while the stored lockfile
	// is not the one this Reconc would write.
	Outdated bool
	// Newer reports that a newer Reconc wrote that lockfile.
	Newer bool
}

// ErrNotSetUp means that a repository has neither a policy nor a lockfile, so a
// refresh has nothing to compile.
var ErrNotSetUp = stderrors.New("this repository is not set up for Reconc; run `reconc init .`")

func lockfileRefreshRequired(err error) error {
	if stderrors.Is(err, ErrNotSetUp) || stderrors.Is(err, compiler.ErrNewerLockfile) {
		return err
	}
	var lockErr *rerrors.LockfileError
	if !stderrors.As(err, &lockErr) {
		return err
	}
	return &rerrors.LockfileError{
		Message: strings.TrimSuffix(lockErr.Message, "; re-run `reconc refresh`") + "; explicit refresh required; run `reconc refresh .`",
		Cause:   lockErr.Cause,
	}
}

func readLockfileBytes(root string) ([]byte, error) {
	lf, err := resolvePolicyFile(root, ingest.LockfilePath)
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile escapes the repository", Cause: err}
	}
	data, err := boundedio.ReadFile(lf, maxLockfileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			if !hasPolicySource(root) {
				return nil, ErrNotSetUp
			}
			return nil, &rerrors.LockfileError{Message: "compiled lockfile not found at " + ingest.LockfilePath}
		}
		return nil, &rerrors.LockfileError{Message: "read lockfile", Cause: err}
	}
	return data, nil
}

// hasPolicySource reports a configuration or policy fragment. An entry document
// such as AGENTS.md alone sets no rule.
func hasPolicySource(root string) bool {
	for _, name := range ingest.ConfigCandidates {
		if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
			return true
		}
	}
	info, err := os.Lstat(filepath.Join(root, "policies"))
	return err == nil && info.IsDir()
}

func decodeLockfile(data []byte) (*decodedLockfile, error) {
	if int64(len(data)) > maxLockfileBytes {
		return nil, &rerrors.LockfileError{Message: fmt.Sprintf("compiled lockfile exceeds %d bytes", maxLockfileBytes)}
	}
	if err := strictjson.Validate(data, strictjson.Limits{Depth: maxLockfileJSONDepth, Items: maxLockfileJSONItems}); err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile is not strict bounded JSON", Cause: classifyStrictLockfileJSONError(data, err)}
	}
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawFields); err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile is not strict JSON", Cause: classifyStrictLockfileJSONError(data, err)}
	}
	var formatVersion string
	if rawFormat, ok := rawFields["format_version"]; ok {
		_ = json.Unmarshal(rawFormat, &formatVersion)
	}
	if formatVersion == compiler.LockfileFormatVersion {
		return decodeCurrentLockfile(rawFields)
	}

	payload, err := decodeStrictLockfileJSON(data)
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile is not strict JSON", Cause: err}
	}
	// Route every non-current payload through the migration table before
	// validating the rest of the contract.
	migrated, applied, err := compiler.MigrateLockfile(payload)
	if err != nil {
		return nil, err
	}
	payload = migrated

	if err := compiler.ValidateLockfileEnvelope(payload); err != nil {
		return nil, err
	}

	defaultMode, _ := payload["default_mode"].(string)
	if !policy.Mode(defaultMode).Valid() {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile has invalid default_mode: " + defaultMode}
	}

	rulesRaw, ok := payload["rules"].([]interface{})
	if !ok {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile must contain a 'rules' list"}
	}
	ruleCountNum, _ := payload["rule_count"].(json.Number)
	expectedCount, err := ruleCountNum.Int64()
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile must contain an integer 'rule_count'"}
	}
	if int(expectedCount) != len(rulesRaw) {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile rule_count does not match the embedded rules"}
	}
	sources, ok := payload["sources"].([]interface{})
	if !ok {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile must contain a 'sources' list"}
	}
	sourceCountNum, ok := payload["source_count"].(json.Number)
	if !ok {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile must contain an integer 'source_count'"}
	}
	expectedSourceCount, err := sourceCountNum.Int64()
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile must contain an integer 'source_count'"}
	}
	if int(expectedSourceCount) != len(sources) {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile source_count does not match the embedded sources"}
	}
	rulesJSON, err := json.Marshal(payload["rules"])
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "encode compiled lockfile rules", Cause: err}
	}
	actionsJSON, err := json.Marshal(payload["actions"])
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "encode compiled lockfile action plan", Cause: err}
	}
	actions, err := decodeActionPlanJSON(actionsJSON)
	if err != nil {
		return nil, err
	}

	return &decodedLockfile{
		payload: payload, migrated: len(applied) > 0,
		rulesJSON: rulesJSON, actionsJSON: actionsJSON, actions: actions,
	}, nil
}

func decodeCurrentLockfile(rawFields map[string]json.RawMessage) (*decodedLockfile, error) {
	payload, err := decodeCurrentLockfilePayload(rawFields)
	if err != nil {
		return nil, &rerrors.LockfileError{Message: "decode current compiled lockfile fields", Cause: err}
	}
	if err := compiler.ValidateLockfileEnvelope(payload); err != nil {
		return nil, err
	}
	rulesJSON, rulesOK := payload["rules"].(json.RawMessage)
	actionsJSON, actionsOK := payload["actions"].(json.RawMessage)
	if !rulesOK || !actionsOK {
		return nil, &rerrors.LockfileError{Message: "current compiled lockfile is missing canonical rules or actions"}
	}
	envelope, err := decodeRuntimeEnvelopeWithParts(payload, rulesJSON, actionsJSON)
	if err != nil {
		return nil, err
	}
	rules, err := decodeRuntimeRulesTyped(envelope.Rules, false, envelope.RuleCount)
	if err != nil {
		return nil, err
	}
	if envelope.RuleCount < 0 || len(rules) != envelope.RuleCount {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile rule_count does not match the embedded rules"}
	}
	if envelope.SourceCount < 0 || len(envelope.Sources) != envelope.SourceCount {
		return nil, &rerrors.LockfileError{Message: "compiled lockfile source_count does not match the embedded sources"}
	}
	actions, err := decodeActionPlanJSON(envelope.Actions)
	if err != nil {
		return nil, err
	}
	return &decodedLockfile{
		payload: payload, rulesJSON: envelope.Rules, actionsJSON: envelope.Actions,
		actions: actions, envelope: envelope, rules: rules,
	}, nil
}

func decodeCurrentLockfilePayload(rawFields map[string]json.RawMessage) (map[string]interface{}, error) {
	payload := make(map[string]interface{}, len(rawFields))
	for name, raw := range rawFields {
		if name == "rules" || name == "actions" {
			formatted := jsontext.Value(append([]byte(nil), raw...))
			if err := formatted.Format(jsontext.ReorderRawObjects(true), jsontext.EscapeForHTML(true)); err != nil {
				return nil, fmt.Errorf("format %s: %w", name, err)
			}
			payload[name] = json.RawMessage(formatted)
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value interface{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode %s: %w", name, err)
		}
		payload[name] = value
	}
	return payload, nil
}

func decodeStrictLockfileJSON(data []byte) (map[string]interface{}, error) {
	decoder := jsontext.NewDecoder(bytes.NewReader(data))
	value, err := decodeStrictJSONValue(decoder, 1)
	if err != nil {
		return nil, classifyStrictLockfileJSONError(data, err)
	}
	if trailing, err := decoder.ReadToken(); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple JSON values are not allowed")
		}
		return nil, classifyStrictLockfileJSONError(data, err)
	} else if trailing.Kind() != jsontext.KindInvalid {
		return nil, fmt.Errorf("multiple JSON values are not allowed")
	}
	payload, ok := value.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("root value must be an object")
	}
	return payload, nil
}

func classifyStrictLockfileJSONError(data []byte, err error) error {
	if stderrors.Is(err, jsontext.ErrDuplicateName) {
		return fmt.Errorf("duplicate object key: %w", err)
	}
	if strings.Contains(err.Error(), "after top-level value") {
		return fmt.Errorf("multiple JSON values are not allowed")
	}
	if unicodeErr := action.ValidateJSONUnicode(data); unicodeErr != nil {
		return unicodeErr
	}
	return err
}

func decodeStrictJSONValue(decoder *jsontext.Decoder, depth int) (interface{}, error) {
	if depth > maxLockfileJSONDepth {
		return nil, fmt.Errorf("JSON nesting exceeds %d levels", maxLockfileJSONDepth)
	}
	token, err := decoder.ReadToken()
	if err != nil {
		return nil, err
	}
	switch token.Kind() {
	case jsontext.KindNull:
		return nil, nil
	case jsontext.KindFalse:
		return false, nil
	case jsontext.KindTrue:
		return true, nil
	case jsontext.KindString:
		return token.String(), nil
	case jsontext.KindNumber:
		return json.Number(token.String()), nil
	case jsontext.KindBeginObject:
		return decodeStrictJSONObject(decoder, depth)
	case jsontext.KindBeginArray:
		return decodeStrictJSONArray(decoder, depth)
	default:
		return nil, fmt.Errorf("unexpected JSON token %q", token.Kind())
	}
}

func decodeStrictJSONObject(decoder *jsontext.Decoder, depth int) (map[string]interface{}, error) {
	object := map[string]interface{}{}
	for decoder.PeekKind() != jsontext.KindEndObject {
		keyToken, err := decoder.ReadToken()
		if err != nil {
			return nil, err
		}
		if keyToken.Kind() != jsontext.KindString {
			return nil, fmt.Errorf("object key is not a string")
		}
		key := keyToken.String()
		child, err := decodeStrictJSONValue(decoder, depth+1)
		if err != nil {
			return nil, err
		}
		object[key] = child
	}
	closing, err := decoder.ReadToken()
	if err != nil {
		return nil, err
	}
	if closing.Kind() != jsontext.KindEndObject {
		return nil, fmt.Errorf("JSON object closed by %q", closing.Kind())
	}
	return object, nil
}

func decodeStrictJSONArray(decoder *jsontext.Decoder, depth int) ([]interface{}, error) {
	array := []interface{}{}
	for decoder.PeekKind() != jsontext.KindEndArray {
		child, err := decodeStrictJSONValue(decoder, depth+1)
		if err != nil {
			return nil, err
		}
		array = append(array, child)
	}
	closing, err := decoder.ReadToken()
	if err != nil {
		return nil, err
	}
	if closing.Kind() != jsontext.KindEndArray {
		return nil, fmt.Errorf("JSON array closed by %q", closing.Kind())
	}
	return array, nil
}

// lockfileFor returns the compiled policy of bundle. The stored lockfile is it
// as long as it states what its sources compile to. When only the binary or
// prose changed since it was written, the unchanged sources are compiled in
// memory instead, so an update never stops running agents. An edited policy
// source, a damaged lockfile, and a malformed one stay errors.
func lockfileFor(data []byte, bundle *ingest.SourceBundle, currentDigest string, parsed *parser.ParsedPolicy) (*decodedLockfile, error) {
	lock, err := decodeLockfile(data)
	if err == nil {
		err = validateLockfileFreshnessSnapshot(lock.payload, bundle, currentDigest, parsed)
	}
	if err == nil {
		return lock, nil
	}
	stored, decodeErr := decodeStrictLockfileJSON(data)
	if decodeErr != nil {
		return nil, err
	}
	if compiler.WritesLockfileIdentity(stored) {
		// This binary knows the contract of the stored lockfile, so a violation
		// of it is damage and not a difference between versions.
		if lock == nil || compiler.ValidateTemplateProvenance(lock.payload) != nil {
			return nil, err
		}
		if _, planErr := compileRuntimePlanFromLock(lock); planErr != nil {
			return nil, planErr
		}
	}
	rendered, renderErr := compiler.RenderForUnchangedSources(stored, bundle)
	if renderErr != nil {
		return nil, err
	}
	current, decodeErr := decodeLockfile(rendered)
	if decodeErr != nil {
		return nil, decodeErr
	}
	current.outdated, current.newer = true, stderrors.Is(err, compiler.ErrNewerLockfile)
	return current, nil
}

func validateLockfileFreshnessBundle(payload map[string]interface{}, bundle *ingest.SourceBundle, currentDigest string) error {
	return validateLockfileFreshnessSnapshot(payload, bundle, currentDigest, nil)
}

func validateLockfileFreshnessSnapshot(payload map[string]interface{}, bundle *ingest.SourceBundle, currentDigest string, parsed *parser.ParsedPolicy) error {
	if int(numAsInt(payload["source_count"])) != len(bundle.Sources) {
		return &rerrors.LockfileError{Message: "compiled lockfile source_count does not match the current policy sources"}
	}
	stored, _ := payload["source_digest"].(string)
	if len(stored) != 64 {
		return &rerrors.LockfileError{Message: "compiled lockfile source_digest is missing or invalid"}
	}
	if stored != currentDigest {
		return &rerrors.LockfileError{Message: "compiled lockfile source_digest does not match the current policy sources"}
	}
	if err := compiler.ValidateTemplateProvenance(payload); err != nil {
		return &rerrors.LockfileError{Message: "compiled template provenance is invalid", Cause: err}
	}
	if parsed == nil {
		var err error
		parsed, err = parser.ParseRuleDocuments(bundle)
		if err != nil {
			return err
		}
	}
	if err := compiler.ValidateEmbeddedRules(payload, parsed); err != nil {
		return err
	}
	lockedMode, _ := payload["default_mode"].(string)
	if string(parsed.DefaultMode) != lockedMode {
		return &rerrors.LockfileError{Message: "compiled lockfile default_mode does not match the current policy sources"}
	}
	if int(numAsInt(payload["rule_count"])) != len(parsed.Rules) {
		return &rerrors.LockfileError{Message: "compiled lockfile rule_count does not match the current policy sources"}
	}
	return nil
}

// ValidatePolicyLockfileSnapshotSummary verifies one already identity-bound
// policy source snapshot without rediscovering or rereading it. The complete
// typed runtime plan is still compiled, so callers share I/O without
// weakening the ordinary lockfile trust boundary.
func ValidatePolicyLockfileSnapshotSummary(root string, bundle *ingest.SourceBundle, parsed *parser.ParsedPolicy) (PolicyLockfileSummary, error) {
	if bundle == nil {
		return PolicyLockfileSummary{}, fmt.Errorf("policy source bundle is nil")
	}
	currentDigest, err := compiler.ComputeSourceDigest(bundle)
	if err != nil {
		return PolicyLockfileSummary{}, lockfileRefreshRequired(&rerrors.LockfileError{Message: "compute current source digest", Cause: err})
	}
	return ValidatePolicyLockfileSnapshotSummaryWithSourceDigest(root, bundle, parsed, currentDigest)
}

// ValidatePolicyLockfileSnapshotSummaryWithSourceDigest is the same
// operation as ValidatePolicyLockfileSnapshotSummary when the caller already
// computed the digest for its source snapshot.
func ValidatePolicyLockfileSnapshotSummaryWithSourceDigest(root string, bundle *ingest.SourceBundle, parsed *parser.ParsedPolicy, currentDigest string) (PolicyLockfileSummary, error) {
	if bundle == nil {
		return PolicyLockfileSummary{}, fmt.Errorf("policy source bundle is nil")
	}
	if currentDigest == "" {
		return PolicyLockfileSummary{}, fmt.Errorf("policy source digest is empty")
	}
	if filepath.Clean(root) != filepath.Clean(bundle.RepoRoot) {
		return PolicyLockfileSummary{}, fmt.Errorf("policy source bundle belongs to a different repository")
	}
	data, err := readLockfileBytes(root)
	if err != nil {
		return PolicyLockfileSummary{}, lockfileRefreshRequired(err)
	}
	lock, err := lockfileFor(data, bundle, currentDigest, parsed)
	if err != nil {
		return PolicyLockfileSummary{}, lockfileRefreshRequired(err)
	}
	plan, err := compileRuntimePlanFromLock(lock)
	if err != nil {
		return PolicyLockfileSummary{}, lockfileRefreshRequired(err)
	}
	return PolicyLockfileSummary{
		RuleCount: len(plan.rules), SourceCount: plan.sourceCount, DefaultMode: plan.defaultMode,
		Outdated: lock.outdated || lock.migrated, Newer: lock.newer,
	}, nil
}

// LoadFreshCustomRuntimeManifestDigests returns only the validated compiled
// custom-runtime identities. It verifies the current source snapshot and the
// complete lock envelope, but deliberately avoids compiling rule matchers and
// an action evaluator for status-only digest comparisons.
func LoadFreshCustomRuntimeManifestDigests(startPath string) (map[string]string, error) {
	context, err := ingest.NewSourceLoadContext(startPath)
	if err != nil {
		return nil, err
	}
	bundle, err := ingest.LoadPolicySourcesWithContext(context)
	if err != nil {
		return nil, err
	}
	data, err := readLockfileBytes(bundle.RepoRoot)
	if err != nil {
		return nil, lockfileRefreshRequired(err)
	}
	currentDigest, err := compiler.ComputeSourceDigest(bundle)
	if err != nil {
		return nil, lockfileRefreshRequired(&rerrors.LockfileError{Message: "compute current source digest", Cause: err})
	}
	lock, err := lockfileFor(data, bundle, currentDigest, nil)
	if err != nil {
		return nil, lockfileRefreshRequired(err)
	}
	envelope := lock.envelope
	if envelope == nil {
		envelope, err = decodeRuntimeEnvelopeWithParts(lock.payload, lock.rulesJSON, lock.actionsJSON)
	}
	if err != nil {
		return nil, lockfileRefreshRequired(err)
	}
	digests, err := customRuntimeManifestDigests(envelope)
	if err != nil {
		return nil, lockfileRefreshRequired(err)
	}
	return digests, nil
}

// ValidatePolicyLockfile verifies that the discovered lockfile is readable,
// structurally valid, and fresh without compiling or writing any repository
// state. Callers use it for read-only status and gate surfaces.
func ValidatePolicyLockfile(startPath string) error {
	return NewEvaluator().ValidatePolicyLockfile(startPath)
}

// ValidatePolicyLockfile validates through this evaluator's immutable plan.
func (e *Evaluator) ValidatePolicyLockfile(startPath string) error {
	discovery, err := ingest.DiscoverPolicyRepo(startPath)
	if err != nil {
		return err
	}
	if !discovery.Discovered {
		return ErrNotSetUp
	}
	_, err = e.loadFreshRuntimePlanWithDiscovery(context.Background(), discovery.RepoRoot, &discovery)
	return err
}

// LoadActionPlan returns the fresh canonical action contract as a defensive
// copy. Runtime matcher programs remain owned by the evaluator.
func LoadActionPlan(startPath string) (action.Plan, error) {
	return NewEvaluator().LoadActionPlan(startPath)
}

// LoadActionPlan returns the typed canonical action contract from this
// evaluator's immutable runtime plan.
func (e *Evaluator) LoadActionPlan(startPath string) (action.Plan, error) {
	discovery, err := ingest.DiscoverPolicyRepo(startPath)
	if err != nil {
		return action.Plan{}, err
	}
	if !discovery.Discovered {
		return action.Plan{}, fmt.Errorf("no policy markers discovered")
	}
	plan, err := e.loadFreshRuntimePlanWithDiscovery(context.Background(), discovery.RepoRoot, &discovery)
	if err != nil {
		return action.Plan{}, err
	}
	return plan.actions.Plan(), nil
}

// LoadMCPPolicy returns the fresh compatibility view derived from canonical
// host_mcp action declarations. A nil contract means the action plan retains
// the legacy host baseline and declares no host tools.
func LoadMCPPolicy(startPath string) (*policy.MCPPolicy, error) {
	return NewEvaluator().LoadMCPPolicy(startPath)
}

// LoadMCPPolicy returns the typed MCP contract from this evaluator's plan.
func (e *Evaluator) LoadMCPPolicy(startPath string) (*policy.MCPPolicy, error) {
	discovery, err := ingest.DiscoverPolicyRepo(startPath)
	if err != nil {
		return nil, err
	}
	if !discovery.Discovered {
		return nil, fmt.Errorf("no policy markers discovered")
	}
	plan, err := e.loadFreshRuntimePlanWithDiscovery(context.Background(), discovery.RepoRoot, &discovery)
	if err != nil {
		return nil, err
	}
	return deriveMCPPolicy(plan.actions.Plan())
}

func deriveMCPPolicy(plan action.Plan) (*policy.MCPPolicy, error) {
	mode := policy.MCPUnclassifiedHost
	if plan.Defaults.HostUnmatched == action.DecisionBlock {
		mode = policy.MCPUnclassifiedDeny
	}
	contract := &policy.MCPPolicy{Unclassified: mode, Tools: []policy.MCPToolPolicy{}}
	for _, tool := range plan.Tools {
		if tool.Transport != action.TransportHostMCP {
			continue
		}
		contract.Tools = append(contract.Tools, policy.MCPToolPolicy{
			Platform:          policy.MCPPlatform(tool.Platform),
			ServerFingerprint: tool.ServerFingerprint,
			Tool:              tool.Tool,
			Effect:            policy.MCPEffect(tool.Effect.Kind),
			PathFields:        append([]string(nil), tool.Effect.PathFields...),
			CommandField:      tool.Effect.CommandField,
			SourcePath:        tool.SourceIdentity,
		})
	}
	if len(contract.Tools) == 0 && mode == policy.MCPUnclassifiedHost {
		return nil, nil
	}
	if err := contract.Validate(); err != nil {
		return nil, &rerrors.LockfileError{Message: "canonical action plan cannot produce the MCP compatibility view: " + err.Error()}
	}
	contract.Tools = policy.SortedMCPTools(contract.Tools)
	return contract, nil
}

func numAsInt(v interface{}) int64 {
	if n, ok := v.(json.Number); ok {
		i, _ := n.Int64()
		return i
	}
	if i, ok := v.(int); ok {
		return int64(i)
	}
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return 0
}
