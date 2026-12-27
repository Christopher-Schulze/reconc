package compiler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/boundedio"
	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/schema"
)

// ErrNewerLockfile marks a lockfile of a format that this build does not know
// yet. Only a newer Reconc can judge or replace it.
var ErrNewerLockfile = errors.New("run `reconc update`")

// newerLockfile returns the error for a format above the current one, or nil.
func newerLockfile(format string) error {
	stored, err := strconv.Atoi(format)
	current, currentErr := strconv.Atoi(LockfileFormatVersion)
	if err != nil || currentErr != nil || stored <= current {
		return nil
	}
	return &rerrors.LockfileError{
		Message: fmt.Sprintf("the policy was compiled by a newer Reconc (lockfile format %d, this one reads up to %d)", stored, current),
		Cause:   ErrNewerLockfile,
	}
}

// refuseNewerLockfile keeps an older Reconc from writing the lockfile of a team
// back to an earlier format. Any other state of the file may be replaced.
func refuseNewerLockfile(repoRoot string) error {
	data, err := boundedio.ReadRegularFile(filepath.Join(repoRoot, filepath.FromSlash(LockfileRelativePath)), MaxLockfileBytes)
	if err != nil {
		return nil
	}
	var stored struct {
		FormatVersion string `json:"format_version"`
	}
	if json.Unmarshal(data, &stored) != nil {
		return nil
	}
	return newerLockfile(stored.FormatVersion)
}

// Migration is one step in the lockfile format evolution. Each entry
// knows which `format_version` it reads, which it writes, and the
// pure transformation between them. Migrations compose: the reader
// walks the chain until it reaches the current format.
//
// Keeping migrations as pure functions (map -> map, no IO) makes
// them trivially testable and lets us dry-run them in `reconc doctor`.
type Migration struct {
	FromVersion string
	ToVersion   string
	Apply       func(payload map[string]interface{}) (map[string]interface{}, error)
}

// Migrations registers the full chain of lockfile migrations, ordered
// from oldest FromVersion to newest.
//
// When you bump LockfileFormatVersion, append a Migration here that
// transforms the previous layout to the new one. MigrateLockfile then
// picks up the new step automatically.
//
// Never edit or reorder existing entries -- migrations are load-bearing
// for every deployed artefact out there. Only append.
var Migrations = []Migration{
	{
		FromVersion: "1",
		ToVersion:   "2",
		Apply:       migrateLockfileV1ToV2,
	},
	{
		FromVersion: "2",
		ToVersion:   "3",
		Apply:       migrateLockfileV2ToV3,
	},
	{
		FromVersion: "3",
		ToVersion:   "4",
		Apply:       migrateLockfileV3ToV4,
	},
	{
		FromVersion: "4",
		ToVersion:   "5",
		Apply:       migrateLockfileV4ToV5,
	},
	{
		FromVersion: "5",
		ToVersion:   "6",
		Apply:       migrateLockfileV5ToV6,
	},
	{
		FromVersion: "6",
		ToVersion:   "7",
		Apply:       migrateLockfileV6ToV7,
	},
}

func migrateLockfileV1ToV2(payload map[string]interface{}) (map[string]interface{}, error) {
	schemaURL, _ := payload["$schema"].(string)
	if !schema.AcceptsVersion(schema.PolicyLock, "1", schemaURL) {
		return nil, fmt.Errorf("legacy lockfile schema %q is not recognized", schemaURL)
	}
	if root, ok := payload["repo_root"].(string); !ok || strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("legacy lockfile repo_root must be a non-empty string")
	}
	discovery, ok := payload["discovery"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("legacy lockfile discovery must contain an object")
	}
	for _, field := range []string{"repo_root", "start_path"} {
		if value, ok := discovery[field].(string); !ok || strings.TrimSpace(value) == "" {
			return nil, fmt.Errorf("legacy lockfile discovery.%s must be a non-empty string", field)
		}
	}
	if err := verifyLegacySourceDigest(payload); err != nil {
		return nil, err
	}

	out := cloneLockfileMap(payload)
	portableDiscovery := cloneLockfileMap(discovery)
	out["$schema"] = schema.ResolveVersion(schema.PolicyLock, "2")
	out["format_version"] = "2"
	out["repo_root"] = PortableRepoRoot
	portableDiscovery["repo_root"] = PortableRepoRoot
	portableDiscovery["start_path"] = PortableRepoRoot
	out["discovery"] = portableDiscovery
	delete(out, "lock_digest")
	return out, nil
}

// verifyLegacySourceDigest reproduces the format-1 compiler's exact digest
// input. Format 1 hashed the serialized source_precedence and raw source
// records before body-free provenance and whole-lock digests existed.
func verifyLegacySourceDigest(payload map[string]interface{}) error {
	stored, ok := payload["source_digest"].(string)
	decoded, err := hex.DecodeString(stored)
	if !ok || err != nil || len(decoded) != sha256.Size || stored != strings.ToLower(stored) {
		return fmt.Errorf("legacy lockfile source_digest is missing or invalid")
	}
	precedence, ok := payload["source_precedence"].([]interface{})
	if !ok {
		return fmt.Errorf("legacy lockfile source_precedence must contain a list")
	}
	sources, ok := payload["sources"].([]interface{})
	if !ok {
		return fmt.Errorf("legacy lockfile sources must contain a list")
	}
	canonical, err := encodeCanonicalJSON(map[string]interface{}{
		"source_precedence": precedence,
		"sources":           sources,
	})
	if err != nil {
		return fmt.Errorf("compute legacy source digest: %w", err)
	}
	computed := sha256.Sum256(canonical)
	if stored != hex.EncodeToString(computed[:]) {
		return fmt.Errorf("legacy lockfile source_digest does not match its sources")
	}
	return nil
}

func migrateLockfileV2ToV3(payload map[string]interface{}) (map[string]interface{}, error) {
	schemaURL, _ := payload["$schema"].(string)
	if !schema.AcceptsVersion(schema.PolicyLock, "2", schemaURL) {
		return nil, fmt.Errorf("legacy lockfile schema %q is not recognized", schemaURL)
	}
	storedDigest, _ := payload["lock_digest"].(string)
	computedDigest, err := ComputeLockDigest(payload)
	if err != nil {
		return nil, fmt.Errorf("compute legacy lockfile digest: %w", err)
	}
	if storedDigest == "" || storedDigest != computedDigest {
		return nil, fmt.Errorf("legacy lockfile payload digest does not match its contents")
	}
	rawSources, ok := payload["sources"].([]interface{})
	if !ok {
		return nil, fmt.Errorf("legacy lockfile sources must contain a list")
	}
	sources := make([]interface{}, 0, len(rawSources))
	for index, item := range rawSources {
		source, ok := item.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("legacy lockfile sources[%d] must contain an object", index)
		}
		content, ok := source["content"].(string)
		if !ok {
			return nil, fmt.Errorf("legacy lockfile sources[%d].content must contain a string", index)
		}
		kind, _ := source["kind"].(string)
		sourcePath, _ := source["path"].(string)
		if kind == string(policy.SourceGlobal) {
			sourcePath = ingest.GlobalPolicySourcePath
		}
		if !portableSourcePath(sourcePath) {
			return nil, fmt.Errorf("legacy lockfile sources[%d].path is not portable", index)
		}
		digest := sha256.Sum256([]byte(content))
		next := map[string]interface{}{
			"kind":           kind,
			"path":           sourcePath,
			"content_sha256": hex.EncodeToString(digest[:]),
		}
		for _, field := range []string{"block_id", "line_start"} {
			if value, present := source[field]; present {
				next[field] = value
			}
		}
		sources = append(sources, next)
	}
	sourceDigest, err := computeSerializedSourceDigest(sources)
	if err != nil {
		return nil, fmt.Errorf("compute migrated source digest: %w", err)
	}
	out := cloneLockfileMap(payload)
	// Each step writes the schema of the version it produces. The chain
	// continues to the current format, which stamps its own schema last.
	out["$schema"] = schema.ResolveVersion(schema.PolicyLock, "3")
	out["sources"] = sources
	out["source_digest"] = sourceDigest
	delete(out, "lock_digest")
	return out, nil
}

// migrateLockfileV3ToV4 carries a format-3 lock into the format that can
// express `cache_inputs`. The rule payload itself is unchanged: a legacy lock
// simply declares no script cache inputs, which keeps its script plans out of
// the Stop warm path until the policy is recompiled with declarations.
func migrateLockfileV3ToV4(payload map[string]interface{}) (map[string]interface{}, error) {
	schemaURL, _ := payload["$schema"].(string)
	if !schema.AcceptsVersion(schema.PolicyLock, "3", schemaURL) {
		return nil, fmt.Errorf("legacy lockfile schema %q is not recognized", schemaURL)
	}
	out := cloneLockfileMap(payload)
	out["$schema"] = schema.ResolveVersion(schema.PolicyLock, "4")
	out["format_version"] = "4"
	delete(out, "lock_digest")
	return out, nil
}

// migrateLockfileV4ToV5 replaces the specialized MCP runtime representation
// with the canonical action plan. Legacy policy remains authoring input only;
// every migrated lock contains exactly one runtime source of truth.
func migrateLockfileV4ToV5(payload map[string]interface{}) (map[string]interface{}, error) {
	schemaURL, _ := payload["$schema"].(string)
	if !schema.AcceptsVersion(schema.PolicyLock, "4", schemaURL) {
		return nil, fmt.Errorf("legacy lockfile schema %q is not recognized", schemaURL)
	}
	storedDigest, _ := payload["lock_digest"].(string)
	computedDigest, err := ComputeLockDigest(payload)
	if err != nil {
		return nil, fmt.Errorf("compute legacy v4 lockfile digest: %w", err)
	}
	if storedDigest == "" || storedDigest != computedDigest {
		return nil, fmt.Errorf("legacy v4 lockfile payload digest does not match its contents")
	}
	if _, present := payload["actions"]; present {
		return nil, fmt.Errorf("legacy v4 lockfile must not contain actions")
	}
	plan := action.Plan{FormatVersion: action.PlanFormatVersion}
	if rawMCP, present := payload["mcp"]; present {
		legacy, decodeErr := decodeLegacyMCP(rawMCP)
		if decodeErr != nil {
			return nil, fmt.Errorf("legacy v4 MCP contract is invalid: %w", decodeErr)
		}
		if lowerErr := lowerLegacyMCP(&plan, *legacy); lowerErr != nil {
			return nil, lowerErr
		}
	}
	compiled, err := action.CompilePlan(plan)
	if err != nil {
		return nil, fmt.Errorf("compile migrated action plan: %w", err)
	}
	out := cloneLockfileMap(payload)
	delete(out, "mcp")
	out["$schema"] = schema.ResolveVersion(schema.PolicyLock, "5")
	out["format_version"] = "5"
	v5Plan := compiled.Plan()
	v5Plan.Ledger = nil
	out["actions"] = v5Plan
	out, err = normalizeLockPayload(out)
	if err != nil {
		return nil, fmt.Errorf("normalize migrated v5 lockfile: %w", err)
	}
	delete(out, "lock_digest")
	return out, nil
}

// migrateLockfileV5ToV6 adds the canonical default Action Ledger contract.
// Format 5 could not represent ledger policy or tool-name disclosure consent,
// so every valid v5 artifact deterministically migrates to the private default.
func migrateLockfileV5ToV6(payload map[string]interface{}) (map[string]interface{}, error) {
	schemaURL, _ := payload["$schema"].(string)
	if !schema.AcceptsVersion(schema.PolicyLock, "5", schemaURL) {
		return nil, fmt.Errorf("legacy lockfile schema %q is not recognized", schemaURL)
	}
	storedDigest, _ := payload["lock_digest"].(string)
	computedDigest, err := ComputeLockDigest(payload)
	if err != nil {
		return nil, fmt.Errorf("compute legacy v5 lockfile digest: %w", err)
	}
	if storedDigest == "" || storedDigest != computedDigest {
		return nil, fmt.Errorf("legacy v5 lockfile payload digest does not match its contents")
	}
	actions, ok := payload["actions"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("legacy v5 lockfile actions must contain an object")
	}
	if _, present := actions["ledger"]; present {
		return nil, fmt.Errorf("legacy v5 lockfile actions must not contain ledger")
	}
	nextActions := cloneLockfileMap(actions)
	nextActions["ledger"] = map[string]interface{}{
		"mode": "required", "tool_identity": "declaration_id", "selected_fields": []interface{}{},
	}
	out := cloneLockfileMap(payload)
	out["$schema"] = schema.ResolveVersion(schema.PolicyLock, "6")
	out["format_version"] = "6"
	out["actions"] = nextActions
	out, err = normalizeLockPayload(out)
	if err != nil {
		return nil, fmt.Errorf("normalize migrated v6 lockfile: %w", err)
	}
	delete(out, "lock_digest")
	return out, nil
}

// migrateLockfileV6ToV7 only changes the identity. Format 6 could not state the
// rule fields that format 7 adds, and their absence keeps its meaning.
func migrateLockfileV6ToV7(payload map[string]interface{}) (map[string]interface{}, error) {
	schemaURL, _ := payload["$schema"].(string)
	if !schema.AcceptsVersion(schema.PolicyLock, "6", schemaURL) {
		return nil, fmt.Errorf("legacy lockfile schema %q is not recognized", schemaURL)
	}
	storedDigest, _ := payload["lock_digest"].(string)
	computedDigest, err := ComputeLockDigest(payload)
	if err != nil {
		return nil, fmt.Errorf("compute legacy v6 lockfile digest: %w", err)
	}
	if storedDigest == "" || storedDigest != computedDigest {
		return nil, fmt.Errorf("legacy v6 lockfile payload digest does not match its contents")
	}
	if rules, ok := payload["rules"].([]interface{}); ok {
		for index, raw := range rules {
			rule, _ := raw.(map[string]interface{})
			for _, field := range []string{"challenge", "handoff", "test_paths", "cover"} {
				if _, present := rule[field]; present {
					return nil, fmt.Errorf("legacy v6 lockfile rules[%d] must not contain %s", index, field)
				}
			}
		}
	}
	out := cloneLockfileMap(payload)
	out["$schema"] = schema.ResolveVersion(schema.PolicyLock, "7")
	out["format_version"] = "7"
	delete(out, "lock_digest")
	return out, nil
}

func cloneLockfileMap(input map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(input))
	for key, value := range input {
		out[key] = value
	}
	return out
}

// MigrateLockfile walks the Migrations chain from the payload's
// `format_version` to LockfileFormatVersion. Returns the migrated
// payload and the slice of applied migrations (empty for a fresh
// lockfile that needs no migration).
//
// Errors when:
//   - payload has no `format_version` field
//   - format_version is newer than this binary knows about
//   - no migration path exists from the payload's version to current
func MigrateLockfile(payload map[string]interface{}) (map[string]interface{}, []Migration, error) {
	rawVer, ok := payload["format_version"]
	if !ok {
		return nil, nil, &rerrors.LockfileError{
			Message: "lockfile missing format_version; unable to migrate",
		}
	}
	got, ok := rawVer.(string)
	if !ok {
		return nil, nil, &rerrors.LockfileError{
			Message: fmt.Sprintf("lockfile format_version must be string, got %T", rawVer),
		}
	}
	if got == LockfileFormatVersion {
		return payload, nil, nil
	}

	// Walk the chain. Each step must bring us closer to the current
	// version; cycles are impossible because each Migration increases
	// the from->to version monotonically per the append-only invariant.
	current := payload
	applied := []Migration{}
	guard := 0
	for got != LockfileFormatVersion {
		guard++
		if guard > 100 {
			return nil, nil, &rerrors.LockfileError{
				Message: "migration chain looped (>100 steps); check Migrations table for a cycle",
			}
		}
		found := false
		for _, m := range Migrations {
			if m.FromVersion == got {
				next, err := m.Apply(current)
				if err != nil {
					return nil, applied, &rerrors.LockfileError{
						Message: fmt.Sprintf("migration %s->%s failed: %s", m.FromVersion, m.ToVersion, err.Error()),
						Cause:   err,
					}
				}
				next["format_version"] = m.ToVersion
				digest, digestErr := ComputeLockDigest(next)
				if digestErr != nil {
					return nil, applied, &rerrors.LockfileError{
						Message: fmt.Sprintf("compute migrated %s lockfile digest", m.ToVersion),
						Cause:   digestErr,
					}
				}
				next["lock_digest"] = digest
				current = next
				got = m.ToVersion
				applied = append(applied, m)
				found = true
				break
			}
		}
		if !found {
			if err := newerLockfile(got); err != nil {
				return nil, applied, err
			}
			return nil, applied, &rerrors.LockfileError{
				Message: fmt.Sprintf("no migration registered from format_version %s to %s", got, LockfileFormatVersion),
			}
		}
	}
	return current, applied, nil
}
