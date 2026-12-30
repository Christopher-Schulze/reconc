// Package policy defines the core data types shared by the ingest,
// parser, compiler, and runtime layers of reconc.
//
// The types here define the policy schema using Go idioms: typed string
// aliases for enums, struct tags for JSON/YAML, and slices for ordered data.
//
// Everything in this package is pure data - no IO, no globals.
package policy

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Mode controls how a rule's outcome is reported and enforced.
//
//   - observe: record only, never fails
//   - warn:    report but non-blocking (exit 0)
//   - block:   blocking violation (exit 2)
//   - fix:     blocking violation + remediation-plan signal (exit 2)
type Mode string

const (
	ModeObserve Mode = "observe"
	ModeWarn    Mode = "warn"
	ModeBlock   Mode = "block"
	ModeFix     Mode = "fix"
)

// AllModes returns every supported rule mode in declaration order.
func AllModes() []Mode {
	return []Mode{ModeObserve, ModeWarn, ModeBlock, ModeFix}
}

// IsBlocking reports whether a mode produces an exit-2 verdict.
func (m Mode) IsBlocking() bool {
	return m == ModeBlock || m == ModeFix
}

// Valid reports whether m is a recognized mode.
func (m Mode) Valid() bool {
	for _, x := range AllModes() {
		if m == x {
			return true
		}
	}
	return false
}

// CommandMatch selects how command rules compare a recorded command
// against the rule's expected commands after normalization.
type CommandMatch string

const (
	// CommandMatchExact is the default: normalized whole-string equality
	// (plus trailing redirects and test-runner arguments that leave out no
	// test for require_command_success).
	CommandMatchExact CommandMatch = "exact"
	// CommandMatchPrefix matches when the recorded command equals the
	// expected command or extends it at a token boundary
	// ("pip install" matches "pip install requests"). Opt-in per rule:
	// for require_command_success it also accepts runs with EXTRA
	// arguments (e.g. a -run filter), so authors must want that.
	CommandMatchPrefix CommandMatch = "prefix"
)

// Valid reports whether m is a recognized command match mode. The empty
// string is valid and means exact.
func (m CommandMatch) Valid() bool {
	return m == "" || m == CommandMatchExact || m == CommandMatchPrefix
}

// Kind identifies the semantic class of a rule.
//
// The kinds below are the core rule kinds plus native reconc extensions such
// as require_script, require_evidence, require_fresh_file, and all_of.
type Kind string

const (
	KindDenyWrite             Kind = "deny_write"
	KindRequireRead           Kind = "require_read"
	KindRequireCommand        Kind = "require_command"
	KindRequireCommandSuccess Kind = "require_command_success"
	KindForbidCommand         Kind = "forbid_command"
	KindCoupleChange          Kind = "couple_change"
	KindRequireClaim          Kind = "require_claim"

	// Phase 4A: filesystem-evidence rule kinds (W22).
	KindRequireFreshFile Kind = "require_fresh_file"
	KindRequireEvidence  Kind = "require_evidence"

	// Phase 4C: composite rule kinds (W26). Combine sub-checks via
	// boolean operators. Sub-checks use inline form, see Check below.
	KindAllOf Kind = "all_of"
	KindAnyOf Kind = "any_of"
	KindNot   Kind = "not"

	// Phase 4D: subprocess-based custom assertion (W21 + W28).
	// Runs an external script under timeout enforcement.
	KindRequireScript Kind = "require_script"

	// RequireAssurance runs one or more bounded, native repository assurance
	// gates. Unlike require_script, these checks do not spawn a subprocess.
	KindRequireAssurance Kind = "require_assurance"
)

// AllKinds returns every supported rule kind in declaration order.
func AllKinds() []Kind {
	return []Kind{
		KindDenyWrite,
		KindRequireRead,
		KindRequireCommand,
		KindRequireCommandSuccess,
		KindForbidCommand,
		KindCoupleChange,
		KindRequireClaim,
		KindRequireFreshFile,
		KindRequireEvidence,
		KindAllOf,
		KindAnyOf,
		KindNot,
		KindRequireScript,
		KindRequireAssurance,
	}
}

// IsComposite reports whether kind is a meta rule kind (all_of /
// any_of / not) that combines other checks rather than evaluating
// evidence directly.
func (k Kind) IsComposite() bool {
	return k == KindAllOf || k == KindAnyOf || k == KindNot
}

// Valid reports whether k is a recognized kind.
func (k Kind) Valid() bool {
	for _, x := range AllKinds() {
		if k == x {
			return true
		}
	}
	return false
}

// RecipeContract identifies a built-in evidence recipe whose invocation
// arguments have a machine-validated identity contract. Empty means the rule
// is an ordinary require_script or a user template without a typed contract.
type RecipeContract string

const (
	RecipeContractPublicAPI       RecipeContract = "public-api-compatibility"
	RecipeContractSchemaMigration RecipeContract = "schema-migration-safety"
	RecipeContractGenerated       RecipeContract = "generated-artifact-consistency"
	RecipeContractPerformance     RecipeContract = "performance-budget"
)

// Valid reports whether c is one of the supported built-in recipe contracts.
func (c RecipeContract) Valid() bool {
	switch c {
	case "", RecipeContractPublicAPI, RecipeContractSchemaMigration, RecipeContractGenerated, RecipeContractPerformance:
		return true
	default:
		return false
	}
}

// Cover names the workspace packages whose tests a change needs.
type Cover string

// CoverDependents asks for the changed packages and every package that depends
// on them.
const CoverDependents Cover = "dependents"

// Valid reports whether the value is known. The empty value asks for nothing.
func (cover Cover) Valid() bool { return cover == "" || cover == CoverDependents }

// ChallengeRequirement decides what the result of a challenge does to the
// completion of a rule.
type ChallengeRequirement struct {
	// Mode is warn or block.
	Mode Mode `json:"mode" yaml:"mode"`
	// Accept lists the results that satisfy the rule.
	Accept []string `json:"accept" yaml:"accept"`
}

// ChallengeResults lists the results a rule can accept. The first two are the
// default. A challenge that cannot decide never holds a completion, so its
// result is not among them.
func ChallengeResults() []string {
	return []string{"supported", "partly_unnoticed", "unnoticed", "not_loaded", "expectations_changed"}
}

// Validate checks the values of the requirement.
func (requirement ChallengeRequirement) Validate() error {
	if requirement.Mode != ModeWarn && requirement.Mode != ModeBlock {
		return fmt.Errorf("mode must be 'warn' or 'block', got '%s'", requirement.Mode)
	}
	seen := map[string]bool{}
	for _, result := range requirement.Accept {
		if !slices.Contains(ChallengeResults(), result) || seen[result] {
			return fmt.Errorf("accept must be a list of different values of %s, got '%s'", strings.Join(ChallengeResults(), ", "), result)
		}
		seen[result] = true
	}
	if !seen["supported"] {
		return errors.New("accept must contain 'supported'")
	}
	return nil
}

// Rule is a single parsed, validated policy rule. Field presence depends
// on Kind; the parser layer validates that required fields are populated
// for each kind.
//
// JSON field names are stable for lockfile compatibility. Omitempty is used
// so a rule that doesn't need a field doesn't emit the empty key.
type Rule struct {
	ID      string   `json:"id" yaml:"id"`
	Kind    Kind     `json:"kind" yaml:"kind"`
	Mode    Mode     `json:"mode" yaml:"mode"`
	Message string   `json:"message" yaml:"message"`
	Paths   []string `json:"paths,omitempty" yaml:"paths,omitempty"`
	// ExcludePaths narrows a deny_write rule to an explicitly configured
	// exception set. It is valid only for deny_write; independent rules still
	// evaluate the same write path normally.
	ExcludePaths []string `json:"exclude_paths,omitempty" yaml:"exclude_paths,omitempty"`
	BeforePaths  []string `json:"before_paths,omitempty" yaml:"before_paths,omitempty"`
	WhenPaths    []string `json:"when_paths,omitempty" yaml:"when_paths,omitempty"`
	Commands     []string `json:"commands,omitempty" yaml:"commands,omitempty"`
	Claims       []string `json:"claims,omitempty" yaml:"claims,omitempty"`
	// CommandMatch selects exact (default) or prefix comparison for the
	// command rule kinds (require_command, require_command_success,
	// forbid_command). Ignored by other kinds.
	CommandMatch CommandMatch `json:"command_match,omitempty" yaml:"command_match,omitempty"`
	// CommandMatchGiven is true if the source of a forbidding rule names a
	// comparison itself. Exact is the default and leaves no other trace.
	CommandMatchGiven bool `json:"-" yaml:"-"`

	// Challenge asks that a challenge found the tests to depend on the change.
	// It is valid only for require_command_success.
	Challenge *ChallengeRequirement `json:"challenge,omitempty" yaml:"challenge,omitempty"`
	Handoff   bool                  `json:"handoff,omitempty" yaml:"handoff,omitempty"`
	// TestPaths names further test files that the common names do not cover.
	TestPaths []string `json:"test_paths,omitempty" yaml:"test_paths,omitempty"`
	// Cover asks for the tests of further workspace packages. It is valid only
	// for require_command_success.
	Cover Cover `json:"cover,omitempty" yaml:"cover,omitempty"`

	// Phase 4A (W22) fields: filesystem-evidence checks.
	RequiredFiles []RequiredFile  `json:"required_files,omitempty" yaml:"required_files,omitempty"`
	Evidence      []EvidenceCheck `json:"evidence,omitempty" yaml:"evidence,omitempty"`

	// Phase 4C (W26) fields: composite rule sub-checks. Used by
	// kinds all_of / any_of / not. Each Check uses INLINE form:
	// `path: x` instead of `required_files: [{path: x}]`, etc.
	Checks []Check `json:"checks,omitempty" yaml:"checks,omitempty"`

	// Phase 4D (W21+W28) fields: require_script subprocess execution.
	//
	// Script is the repo-relative path to an executable (no absolute
	// paths, no `..` escapes). Args are passed verbatim (post template
	// substitution) as exec args. TimeoutSec defaults to 60 when zero;
	// hard-capped by global config.
	Script         string   `json:"script,omitempty" yaml:"script,omitempty"`
	Args           []string `json:"args,omitempty" yaml:"args,omitempty"`
	TimeoutSec     int      `json:"timeout_sec,omitempty" yaml:"timeout_sec,omitempty"`
	KillTimeoutSec int      `json:"kill_timeout_sec,omitempty" yaml:"kill_timeout_sec,omitempty"`

	// CacheInputs names the repository-relative files the script reads. A
	// script is opaque to static analysis, so Stop report reuse binds these
	// declared paths and refuses to reuse a report for a script that declares
	// none. Literal paths only: resolving a glob would require a directory
	// walk on the Stop hot path.
	CacheInputs []string `json:"cache_inputs,omitempty" yaml:"cache_inputs,omitempty"`
	// RecipeContract is set only when a typed evidence recipe expands this
	// rule. It survives compilation so runtime evaluation can reject an
	// unbound generic exit-0 script.
	RecipeContract RecipeContract `json:"recipe_contract,omitempty" yaml:"-"`

	// Assurance contains native, typed gate configurations. The parent rule's
	// when_paths determines when the gate set runs.
	Assurance []AssuranceGate `json:"assurance,omitempty" yaml:"assurance,omitempty"`

	// Provenance: where did this rule come from? Set by the parser so
	// violations can point back to the authoring location.
	SourcePath    string `json:"source_path,omitempty" yaml:"-"`
	SourceBlockID string `json:"source_block_id,omitempty" yaml:"-"`

	// Phase 5L (W31) fields: rule deprecation lifecycle. Let rule
	// authors mark an old rule as deprecated without removing it, so
	// it can stay in the lockfile for back-compat while users migrate.
	//
	// Deprecated rules still evaluate (their decisions still fire), but
	// reconc emits a warning at compile time and doctor lists them in
	// a dedicated section. DeprecatedReplacedBy points at the
	// successor rule's id when migration is direct.
	Deprecated           bool   `json:"deprecated,omitempty" yaml:"deprecated,omitempty"`
	DeprecatedReason     string `json:"deprecated_reason,omitempty" yaml:"deprecated_reason,omitempty"`
	DeprecatedSince      string `json:"deprecated_since,omitempty" yaml:"deprecated_since,omitempty"`
	DeprecatedReplacedBy string `json:"deprecated_replaced_by,omitempty" yaml:"deprecated_replaced_by,omitempty"`

	// Phase 5M (W17) field: monorepo scoping. When non-empty, the rule
	// only fires when at least one input path matches one of these
	// glob patterns. Set by the parser when the rule is declared
	// inside a `scopes:` block in .reconc.yml. Empty = global rule
	// (current default behaviour, applies to all input paths).
	ScopePaths []string `json:"scope_paths,omitempty" yaml:"scope_paths,omitempty"`
	// ScopeID names the scope this rule was declared in; empty for
	// global rules. Useful for `reconc why` output and audit log
	// filtering on a per-scope basis.
	ScopeID string `json:"scope_id,omitempty" yaml:"scope_id,omitempty"`
}

// OutsideItsScope reports whether no file can lie in the scope of the rule and
// match one of the patterns that trigger it, as far as the directories in front
// of the first wildcard tell.
func (r *Rule) OutsideItsScope() bool {
	triggers := r.WhenPaths
	switch r.Kind {
	case KindDenyWrite, KindRequireRead, KindCoupleChange:
		triggers = r.Paths
	}
	for _, scope := range r.ScopePaths {
		for _, trigger := range triggers {
			if !haveDifferentDirectories(scope, trigger) {
				return false
			}
		}
	}
	return len(r.ScopePaths) > 0 && len(triggers) > 0
}

func haveDifferentDirectories(left, right string) bool {
	leftParts, rightParts := strings.Split(strings.TrimSpace(left), "/"), strings.Split(strings.TrimSpace(right), "/")
	for index := range min(len(leftParts), len(rightParts)) {
		part := leftParts[index] + rightParts[index]
		isLiteral := !strings.ContainsAny(part, `*?[{\`) && !strings.ContainsFunc(part, func(letter rune) bool { return letter > unicode.MaxASCII })
		if !isLiteral {
			return false
		}
		if !strings.EqualFold(leftParts[index], rightParts[index]) {
			return true
		}
	}
	return false
}

// RequiredFile is one file-presence-and-freshness assertion used by the
// require_fresh_file rule kind.
//
// MaxAgeHours = 0 means "no freshness requirement" (just existence).
// Optional skips the entry silently if the file is absent (useful for
// pipeline outputs that may not exist on early-stage tasks).
type RequiredFile struct {
	Path        string `json:"path" yaml:"path"`
	MaxAgeHours int    `json:"max_age_hours,omitempty" yaml:"max_age_hours,omitempty"`
	Optional    bool   `json:"optional,omitempty" yaml:"optional,omitempty"`
}

// AgeLimit is the age MaxAgeHours allows. A limit longer than a duration can
// hold is the longest one instead of a negative one.
func AgeLimit(hours int) time.Duration {
	const longest = time.Duration(math.MaxInt64)
	if int64(hours) > int64(longest/time.Hour) {
		return longest
	}
	return time.Duration(hours) * time.Hour
}

// EvidenceCheck is one filesystem assertion used by the require_evidence
// rule kind. At least one of MustExist/MustContain/MustNotContain/
// MaxLineCount must be specified for the check to be meaningful;
// the parser validates this.
//
// Semantics:
//   - MustExist:      file must exist (regular file, not dir/symlink target absent)
//   - MustContain:    file content must contain ALL listed substrings
//   - MustNotContain: file content must NOT contain this substring
//   - MaxLineCount:   file's line count (separator-counted) must be <= this
//   - Optional:       skip the check if the file doesn't exist
type EvidenceCheck struct {
	File           string   `json:"file" yaml:"file"`
	MustExist      bool     `json:"must_exist,omitempty" yaml:"must_exist,omitempty"`
	MustContain    []string `json:"must_contain,omitempty" yaml:"must_contain,omitempty"`
	MustNotContain string   `json:"must_not_contain,omitempty" yaml:"must_not_contain,omitempty"`
	MaxLineCount   int      `json:"max_line_count,omitempty" yaml:"max_line_count,omitempty"`
	Optional       bool     `json:"optional,omitempty" yaml:"optional,omitempty"`
}

// AssuranceKind identifies a native repository assurance contract.
type AssuranceKind string

const (
	AssuranceRepositoryLayout   AssuranceKind = "repository_layout"
	AssuranceGeneratedReference AssuranceKind = "generated_reference"
	AssuranceLanguageBoundary   AssuranceKind = "language_boundary"
	AssuranceDependencyPins     AssuranceKind = "dependency_pins"
	AssurancePackageScripts     AssuranceKind = "package_scripts"
	AssuranceNetworkBoundary    AssuranceKind = "network_boundary"
	AssuranceProcessBoundary    AssuranceKind = "process_boundary"
	AssuranceSubstantiveProof   AssuranceKind = "substantive_proof"
	AssuranceLiveVerification   AssuranceKind = "live_verification"
	AssuranceGoConcurrency      AssuranceKind = "go_concurrency_boundary"
	AssuranceGoFormat           AssuranceKind = "go_format"
	AssuranceSourceHygiene      AssuranceKind = "source_hygiene"
)

// AllAssuranceKinds returns every native assurance kind in stable order.
func AllAssuranceKinds() []AssuranceKind {
	return []AssuranceKind{
		AssuranceRepositoryLayout,
		AssuranceGeneratedReference,
		AssuranceLanguageBoundary,
		AssuranceDependencyPins,
		AssurancePackageScripts,
		AssuranceNetworkBoundary,
		AssuranceProcessBoundary,
		AssuranceSubstantiveProof,
		AssuranceLiveVerification,
		AssuranceGoConcurrency,
		AssuranceGoFormat,
		AssuranceSourceHygiene,
	}
}

// Valid reports whether k is a supported native assurance kind.
func (k AssuranceKind) Valid() bool {
	for _, candidate := range AllAssuranceKinds() {
		if k == candidate {
			return true
		}
	}
	return false
}

// AssuranceExemption excludes a configured path pattern from a source gate.
// Reason is mandatory so an exception cannot become an unexplained bypass.
type AssuranceExemption struct {
	Path   string `json:"path" yaml:"path"`
	Reason string `json:"reason" yaml:"reason"`
}

// AssuranceGate is one typed native gate. Fields are validated per Type; a
// field that is not meaningful for the selected type is rejected by parser.
// Source-oriented gates inspect matching changed files. Authority gates such
// as repository_layout and substantive_proof inspect their full configured
// surface.
type AssuranceGate struct {
	ID           string               `json:"id" yaml:"id"`
	Type         AssuranceKind        `json:"type" yaml:"type"`
	ApplicableIf []string             `json:"applicable_if,omitempty" yaml:"applicable_if,omitempty"`
	ScanPaths    []string             `json:"scan_paths,omitempty" yaml:"scan_paths,omitempty"`
	ExcludePaths []string             `json:"exclude_paths,omitempty" yaml:"exclude_paths,omitempty"`
	Exemptions   []AssuranceExemption `json:"exemptions,omitempty" yaml:"exemptions,omitempty"`

	AllowedRootEntries   []string `json:"allowed_root_entries,omitempty" yaml:"allowed_root_entries,omitempty"`
	RequiredRootEntries  []string `json:"required_root_entries,omitempty" yaml:"required_root_entries,omitempty"`
	ForbiddenRootEntries []string `json:"forbidden_root_entries,omitempty" yaml:"forbidden_root_entries,omitempty"`
	ReservedDirs         []string `json:"reserved_dirs,omitempty" yaml:"reserved_dirs,omitempty"`
	AllowHiddenEntries   bool     `json:"allow_hidden_entries,omitempty" yaml:"allow_hidden_entries,omitempty"`

	AllowedExtensions      []string `json:"allowed_extensions,omitempty" yaml:"allowed_extensions,omitempty"`
	ManifestPaths          []string `json:"manifest_paths,omitempty" yaml:"manifest_paths,omitempty"`
	ManifestMarkers        []string `json:"manifest_markers,omitempty" yaml:"manifest_markers,omitempty"`
	DependencySections     []string `json:"dependency_sections,omitempty" yaml:"dependency_sections,omitempty"`
	AllowedVersionPrefixes []string `json:"allowed_version_prefixes,omitempty" yaml:"allowed_version_prefixes,omitempty"`
	PackageManager         string   `json:"package_manager,omitempty" yaml:"package_manager,omitempty"`

	SitePatterns      []string `json:"site_patterns,omitempty" yaml:"site_patterns,omitempty"`
	GuardMarkers      []string `json:"guard_markers,omitempty" yaml:"guard_markers,omitempty"`
	MarkerWindowLines int      `json:"marker_window_lines,omitempty" yaml:"marker_window_lines,omitempty"`

	Commands      []string `json:"commands,omitempty" yaml:"commands,omitempty"`
	CommandPolicy string   `json:"command_policy,omitempty" yaml:"command_policy,omitempty"`

	ProofFile   string `json:"proof_file,omitempty" yaml:"proof_file,omitempty"`
	MinSamples  int    `json:"min_samples,omitempty" yaml:"min_samples,omitempty"`
	MaxAgeHours int    `json:"max_age_hours,omitempty" yaml:"max_age_hours,omitempty"`
}

// Check is one INLINE sub-check inside a composite rule (all_of /
// any_of / not).
//
// Differs from a top-level Rule:
//   - No id / mode / message / source_path (composite rule owns those)
//   - File-evidence kinds use INLINE single-value fields:
//     require_fresh_file: `path` + `max_age_hours` + `optional`
//     (NOT required_files: [{...}])
//     require_evidence: `file` + `must_exist` + `must_contain` + ...
//     (NOT evidence: [{...}])
//   - require_script: `script` + `args` + `timeout_sec` (Phase 4D)
//   - Other kinds (require_claim/require_command/etc.) reuse the
//     usual list fields (claims, commands, paths, etc.)
//
// All template-variable substitution is applied at evaluation time
// using the parent composite rule's when_paths captures.
type Check struct {
	Kind Kind `json:"kind" yaml:"kind"`

	// require_fresh_file inline form
	Path        string `json:"path,omitempty" yaml:"path,omitempty"`
	MaxAgeHours int    `json:"max_age_hours,omitempty" yaml:"max_age_hours,omitempty"`

	// require_evidence inline form
	File           string   `json:"file,omitempty" yaml:"file,omitempty"`
	MustExist      bool     `json:"must_exist,omitempty" yaml:"must_exist,omitempty"`
	MustContain    []string `json:"must_contain,omitempty" yaml:"must_contain,omitempty"`
	MustNotContain string   `json:"must_not_contain,omitempty" yaml:"must_not_contain,omitempty"`
	MaxLineCount   int      `json:"max_line_count,omitempty" yaml:"max_line_count,omitempty"`

	// require_script (Phase 4D)
	Script     string   `json:"script,omitempty" yaml:"script,omitempty"`
	Args       []string `json:"args,omitempty" yaml:"args,omitempty"`
	TimeoutSec int      `json:"timeout_sec,omitempty" yaml:"timeout_sec,omitempty"`
	// CacheInputs mirrors Rule.CacheInputs for script sub-checks.
	CacheInputs []string `json:"cache_inputs,omitempty" yaml:"cache_inputs,omitempty"`

	// Shared list-shaped fields (require_claim, require_command,
	// forbid_command, deny_write).
	Paths    []string `json:"paths,omitempty" yaml:"paths,omitempty"`
	Commands []string `json:"commands,omitempty" yaml:"commands,omitempty"`
	Claims   []string `json:"claims,omitempty" yaml:"claims,omitempty"`
	// CommandMatch mirrors Rule.CommandMatch for command sub-checks.
	CommandMatch CommandMatch `json:"command_match,omitempty" yaml:"command_match,omitempty"`
	// CommandMatchGiven mirrors Rule.CommandMatchGiven.
	CommandMatchGiven bool `json:"-" yaml:"-"`

	// Optional skips the check on a soft failure (e.g. file missing
	// when it's a source-of-information lookup, not an assertion).
	Optional bool `json:"optional,omitempty" yaml:"optional,omitempty"`
}

// String returns a compact human-readable rule identifier for diagnostics.
func (r Rule) String() string {
	return fmt.Sprintf("%s (%s, %s)", r.ID, r.Kind, r.Mode)
}

// SourceKind tags the origin of a PolicySource so the compiler can order
// and digest sources deterministically.
//
// Rule-bearing precedence is lowest-precedence first:
//
//	global -> claude_md -> agents_md -> start_md -> inline_block ->
//	compiler_config -> preset -> policy_file
type SourceKind string

const (
	SourceGlobal         SourceKind = "global"
	SourceClaudeMD       SourceKind = "claude_md"
	SourceAgentsMD       SourceKind = "agents_md"
	SourceStartMD        SourceKind = "start_md"
	SourceInlineBlock    SourceKind = "inline_block"
	SourceCompilerConfig SourceKind = "compiler_config"
	SourcePreset         SourceKind = "preset"
	SourcePolicyFile     SourceKind = "policy_file"
	SourceCustomRuntime  SourceKind = "custom_runtime"
	// ImpactCandidateBlockPrefix marks an ephemeral, additive candidate
	// source. The marker participates in source identity but never grants a
	// repository-discovered policy fragment compiler-config authority.
	ImpactCandidateBlockPrefix = "impact-candidate:"
)

var sourceKindOrder = [...]SourceKind{
	SourceGlobal,
	SourceClaudeMD,
	SourceAgentsMD,
	SourceStartMD,
	SourceInlineBlock,
	SourceCompilerConfig,
	SourcePreset,
	SourcePolicyFile,
	SourceCustomRuntime,
}

// SourcePrecedence is the serialized order for rule-bearing policy sources.
// Cross-source duplicate rule IDs are always errors; this order remains a
// truthful canonical source/digest order rather than an implicit override
// mechanism. Custom runtime manifests have a rank through SourceRank but do
// not contribute rule documents.
func SourcePrecedence() []SourceKind {
	return append([]SourceKind(nil), sourceKindOrder[:len(sourceKindOrder)-1]...)
}

// SourceRank returns one canonical rank for every known source kind,
// including custom runtime manifests. Unknown kinds return -1.
func SourceRank(kind SourceKind) int {
	for index, candidate := range sourceKindOrder {
		if kind == candidate {
			return index
		}
	}
	return -1
}

// PolicySource is one canonical policy input with preserved provenance.
// Content is private in-memory YAML or markdown text consumed by the parser.
// It must never be serialized into a committable artifact.
type PolicySource struct {
	Kind      SourceKind `json:"kind"`
	Path      string     `json:"path"`
	Content   string     `json:"-"`
	BlockID   string     `json:"block_id,omitempty"`
	LineStart int        `json:"line_start,omitempty"`
	// LeadingLines counts the blank lines behind LineStart that Content leaves out.
	LeadingLines int `json:"-"`
}
