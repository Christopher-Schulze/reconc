// Package adopt scans a repository for existing tooling and emits
// reconc rule suggestions. The agent (or user) can then paste the
// suggested YAML into .reconc.yml, or use `reconc adopt --apply` to
// append them automatically.
//
// Detection is a best-effort: we look for common marker files
// (package.json, pyproject.toml, Cargo.toml, go.mod, .github/workflows/)
// and emit a small set of high-confidence rule suggestions. We never
// emit destructive-looking rules (e.g. forbid_command); the goal is to
// get a new repo to useful behavioral coverage without the user writing YAML.
package adopt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/bootstrap"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/parser"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/presets"
	"reconc.dev/reconc/internal/stackdetect"
)

const (
	maxAdoptManifestBytes   = 1 << 20
	maxAdoptConfigBytes     = 8 << 20
	maxAdoptWorkflowEntries = 4096
)

// Suggestion is one rule the detector wants to propose. Kept small +
// explicit so the CLI can render it as YAML, as a plain human list, or
// as a JSON payload for an agent.
type Suggestion struct {
	// ID is the rule id suggested for the new rule (unique within a
	// typical preset namespace; user can override).
	ID string `json:"id"`
	// Kind mirrors policy.Kind strings (deny_write, require_command,
	// require_claim, etc.). Kept as string to avoid a circular import.
	Kind string `json:"kind"`
	// Mode is warn|block; adopt is conservative and defaults to warn so
	// the initial adoption doesn't immediately break workflows.
	Mode string `json:"mode"`
	// Message is the human-facing violation message.
	Message string `json:"message"`
	// Paths is used for deny_write / require_read rules.
	Paths []string `json:"paths,omitempty"`
	// WhenPaths scopes when the rule applies (required by
	// require_command / require_claim / couple_change / require_fresh_file).
	WhenPaths []string `json:"when_paths,omitempty"`
	// Commands is used for require_command_success rules.
	Commands []string `json:"commands,omitempty"`
	// Cover asks for the tests of dependent workspace packages.
	Cover string `json:"cover,omitempty"`
	// requiresTests marks the rule of a detected test command.
	requiresTests bool
	// Claims is used for require_claim rules.
	Claims []string `json:"claims,omitempty"`
	// Evidence is the marker file(s) that triggered this suggestion,
	// for explainability in text output.
	Evidence []string `json:"evidence"`
	// Reason is a short human explanation of WHY this rule is suggested.
	Reason string `json:"reason"`
}

// Report groups all suggestions for a single adopt run.
type Report struct {
	RepoRoot        string           `json:"repo_root"`
	Detected        []string         `json:"detected"`
	Ambiguities     []string         `json:"ambiguities"`
	Suggestions     []Suggestion     `json:"suggestions"`
	PackSuggestions []PackSuggestion `json:"pack_suggestions"`
	tests           []stackdetect.TestCommand
}

// PackSuggestion is a stack-evidenced preset recommendation. It is never
// consumed by Apply; adding a pack to extends remains an explicit decision.
type PackSuggestion struct {
	Name          string   `json:"name"`
	DetectedStack string   `json:"detected_stack"`
	Evidence      []string `json:"evidence"`
	Reason        string   `json:"reason"`
	Capabilities  []string `json:"capabilities"`
}

// Scan inspects repoRoot for common tooling and returns a deterministic
// Report. Never mutates the repository.
func Scan(repoRoot string) (Report, error) {
	r := Report{
		RepoRoot:        repoRoot,
		Detected:        []string{},
		Ambiguities:     []string{},
		Suggestions:     []Suggestion{},
		PackSuggestions: []PackSuggestion{},
	}
	detection, err := stackdetect.DetectForSetup(repoRoot)
	if err != nil {
		return Report{}, err
	}
	r.Ambiguities = append(r.Ambiguities, detection.Ambiguities...)

	// --- JS / TS ---
	if exists(filepath.Join(repoRoot, "package.json")) {
		r.Detected = append(r.Detected, "package.json")
		pkgData, readErr := boundedio.ReadRegularFile(filepath.Join(repoRoot, "package.json"), maxAdoptManifestBytes)
		var manifest packageJSONDocument
		if readErr != nil {
			r.Ambiguities = append(r.Ambiguities, "package.json could not be inspected: "+readErr.Error())
		} else if err := json.Unmarshal(pkgData, &manifest); err != nil {
			r.Ambiguities = append(r.Ambiguities, "package.json is malformed: "+err.Error())
		} else {
			if runner, unambiguous := detectRootJSRunner(detection.PackageManagers); unambiguous {
				for _, script := range []string{"lint", "build", "typecheck"} {
					if strings.TrimSpace(manifest.Scripts[script]) == "" {
						continue
					}
					r.Suggestions = append(r.Suggestions, packageScriptSuggestion(runner, script))
				}
			}
		}
	}
	if config := rootTypeScriptConfig(repoRoot); config != "" {
		r.Detected = append(r.Detected, config)
	}

	// --- Python ---
	if exists(filepath.Join(repoRoot, "pyproject.toml")) {
		r.Detected = append(r.Detected, "pyproject.toml")
		py, readErr := boundedio.ReadRegularFile(filepath.Join(repoRoot, "pyproject.toml"), maxAdoptManifestBytes)
		if readErr != nil {
			r.Ambiguities = append(r.Ambiguities, "pyproject.toml could not be inspected: "+readErr.Error())
			py = nil
		}
		if contains(py, "ruff") {
			r.Suggestions = append(r.Suggestions, Suggestion{
				ID:        "adopt-py-ruff",
				Kind:      "require_command_success",
				Mode:      "warn",
				Message:   "Run ruff before declaring done.",
				WhenPaths: []string{"**/*.py"},
				Commands:  []string{"ruff check ."},
				Evidence:  []string{"pyproject.toml"},
				Reason:    "pyproject.toml mentions ruff",
			})
		}
		if contains(py, "mypy") {
			r.Suggestions = append(r.Suggestions, Suggestion{
				ID:        "adopt-py-mypy",
				Kind:      "require_command_success",
				Mode:      "warn",
				Message:   "Run mypy before declaring done.",
				WhenPaths: []string{"**/*.py"},
				Commands:  []string{"mypy ."},
				Evidence:  []string{"pyproject.toml"},
				Reason:    "pyproject.toml mentions mypy",
			})
		}
	}
	// --- Rust ---
	if exists(filepath.Join(repoRoot, "Cargo.toml")) {
		r.Detected = append(r.Detected, "Cargo.toml")
		r.Suggestions = append(r.Suggestions, Suggestion{
			ID:        "adopt-rust-clippy",
			Kind:      "require_command_success",
			Mode:      "warn",
			Message:   "Run cargo clippy with -D warnings before declaring done.",
			WhenPaths: []string{"**/*.rs"},
			Commands:  []string{"cargo clippy -- -D warnings"},
			Evidence:  []string{"Cargo.toml"},
			Reason:    "Cargo.toml is present; clippy-clean is standard",
		})
	}

	// --- Go ---
	if exists(filepath.Join(repoRoot, "go.mod")) {
		r.Detected = append(r.Detected, "go.mod")
		r.Suggestions = append(r.Suggestions, Suggestion{
			ID:        "adopt-go-vet",
			Kind:      "require_command_success",
			Mode:      "warn",
			Message:   "Run go vet ./... before declaring done.",
			WhenPaths: []string{"**/*.go"},
			Commands:  []string{"go vet ./..."},
			Evidence:  []string{"go.mod"},
			Reason:    "go.mod is present",
		})
	}

	// --- Tests of every stack ---
	r.tests = stackdetect.DetectTests(repoRoot, detection).Commands
	for _, command := range r.tests {
		r.Suggestions = append(r.Suggestions, testSuggestion(command))
	}

	// --- GitHub Actions / CI ---
	ciPath := filepath.Join(repoRoot, ".github", "workflows")
	if isDir(ciPath) {
		entries, readErr := boundedio.ReadDirNoSymlink(ciPath, maxAdoptWorkflowEntries)
		if readErr != nil {
			r.Ambiguities = append(r.Ambiguities, ".github/workflows could not be inspected completely: "+readErr.Error())
		}
		hasCI := false
		for _, e := range entries {
			if !e.IsDir() && (strings.HasSuffix(e.Name(), ".yml") || strings.HasSuffix(e.Name(), ".yaml")) {
				hasCI = true
				break
			}
		}
		if hasCI {
			r.Detected = append(r.Detected, ".github/workflows/")
			r.Suggestions = append(r.Suggestions, Suggestion{
				ID:        "adopt-ci-green-gate",
				Kind:      "require_claim",
				Mode:      "warn",
				Message:   "Assert ci-green before merging; CI is the source of truth for passing tests.",
				WhenPaths: []string{"**"},
				Claims:    []string{"ci-green"},
				Evidence:  []string{".github/workflows/"},
				Reason:    ".github/workflows/ contains CI configuration",
			})
		}
	}

	// --- Generated / build artifacts ---
	// Only suggest deny_write if the dir actually exists AND is not
	// .gitignore-absent (a real generated tree on disk).
	for _, d := range []string{"dist", "build", "generated"} {
		full := filepath.Join(repoRoot, d)
		if isDir(full) {
			r.Detected = append(r.Detected, d+"/")
			r.Suggestions = append(r.Suggestions, Suggestion{
				ID:       "adopt-generated-" + d,
				Kind:     "deny_write",
				Mode:     "warn",
				Message:  "Do not hand-edit files under " + d + "/; they are build output.",
				Paths:    []string{d + "/**"},
				Evidence: []string{d + "/"},
				Reason:   d + "/ appears to be a build-output directory",
			})
		}
	}

	packs, err := presets.SuggestForStacks(detection.Stacks)
	if err != nil {
		return Report{}, err
	}
	for _, metadata := range packs {
		matchedStack := matchingManifestStack(metadata.Manifest.Stacks, detection.Stacks)
		capabilities := make([]string, 0, len(metadata.Manifest.Capabilities))
		for _, capability := range metadata.Manifest.Capabilities {
			capabilities = append(capabilities, capability.ID)
		}
		r.PackSuggestions = append(r.PackSuggestions, PackSuggestion{
			Name:          metadata.Name,
			DetectedStack: matchedStack,
			Evidence:      detection.Evidence[matchedStack],
			Reason:        metadata.Manifest.Summary,
			Capabilities:  capabilities,
		})
	}
	return r, nil
}

// RenderYAML emits a YAML snippet suitable for pasting into .reconc.yml
// under `rules:`. Deterministic output (suggestions are already in
// scan-order, which is stable).
func RenderYAML(r Report) string {
	if len(r.Suggestions) == 0 && len(r.PackSuggestions) == 0 && len(r.Ambiguities) == 0 {
		return "# reconc adopt: no suggestions for this repo.\n"
	}
	var b strings.Builder
	b.WriteString("# reconc adopt suggestions for ")
	b.WriteString(r.RepoRoot)
	b.WriteString("\n")
	for _, ambiguity := range r.Ambiguities {
		b.WriteString("# REVIEW REQUIRED: ")
		b.WriteString(ambiguity)
		b.WriteString("\n")
	}
	if len(r.Ambiguities) > 0 {
		b.WriteString("# Reconc did not infer package-manager commands for ambiguous package boundaries.\n\n")
	}
	if len(r.Suggestions) > 0 {
		b.WriteString("# Paste the rule body under the `rules:` key of .reconc.yml.\n")
		b.WriteString("# Start in warn mode; switch to block once green.\n\n")
	}
	if len(r.PackSuggestions) > 0 {
		b.WriteString("# Review-only pack suggestions; adopt --apply never changes extends:\n")
		b.WriteString("# extends: [")
		for index, suggestion := range r.PackSuggestions {
			if index > 0 {
				b.WriteString(", ")
			}
			b.WriteString(suggestion.Name)
		}
		b.WriteString("]\n\n")
	}
	b.WriteString(RenderRulesYAML(r.Suggestions))
	return b.String()
}

// RenderRulesYAML renders only the structured rule items from a detector
// report. Callers that need an embeddable policy document use this surface
// instead of extracting rule text from RenderYAML's human-facing prose.
func RenderRulesYAML(suggestions []Suggestion) string {
	var b strings.Builder
	for _, s := range suggestions {
		writeRule(&b, s)
		b.WriteString("    # evidence: ")
		b.WriteString(strings.Join(s.Evidence, ", "))
		b.WriteString("\n")
		b.WriteString("    # reason: ")
		b.WriteString(s.Reason)
		b.WriteString("\n\n")
	}
	return b.String()
}

func writeRule(b *strings.Builder, s Suggestion) {
	fmt.Fprintf(b, "  - id: %s\n    kind: %s\n    mode: %s\n    message: %s\n", s.ID, s.Kind, s.Mode, quoteYAML(s.Message))
	for _, field := range []struct {
		name   string
		values []string
	}{{"paths", s.Paths}, {"when_paths", s.WhenPaths}, {"commands", s.Commands}, {"claims", s.Claims}} {
		if len(field.values) > 0 {
			fmt.Fprintf(b, "    %s: [%s]\n", field.name, joinQuoted(field.values))
		}
	}
	if s.Cover != "" {
		fmt.Fprintf(b, "    cover: %s\n", s.Cover)
	}
}

// Enforce turns the test suggestions into the blocking rule that `reconc init`
// installs. Every other suggestion keeps its mode.
func Enforce(r Report) Report {
	suggestions := make([]Suggestion, 0, len(r.Suggestions))
	for _, suggestion := range r.Suggestions {
		if !suggestion.requiresTests {
			suggestions = append(suggestions, suggestion)
		}
	}
	for index, rule := range bootstrap.TestRules(r.tests) {
		suggestion := testSuggestion(r.tests[index])
		suggestion.ID, suggestion.Mode, suggestion.Message = rule.ID, "block", bootstrap.TestRuleMessage
		suggestions = append(suggestions, suggestion)
	}
	r.Suggestions = suggestions
	return r
}

// AddTestRule adds the blocking rule for a named test command to .reconc.yml. It
// reports false when the policy already has a test rule or asks for this command.
func AddTestRule(repoRoot, command string) (bool, error) {
	config, err := boundedio.ReadRegularFile(filepath.Join(repoRoot, ".reconc.yml"), maxAdoptConfigBytes)
	if err != nil {
		return false, nil
	}
	rules, err := parseAdoptConfig(string(config))
	if err != nil || slices.ContainsFunc(rules, func(rule policy.Rule) bool {
		return isTestRule(rule.ID) || rule.Kind == policy.KindRequireCommandSuccess && slices.Contains(rule.Commands, command)
	}) {
		return false, nil
	}
	report := Enforce(Report{RepoRoot: repoRoot, tests: []stackdetect.TestCommand{stackdetect.ExplicitTests(command)}})
	added, err := Apply(repoRoot, report)
	return len(added) > 0, err
}

func testSuggestion(command stackdetect.TestCommand) Suggestion {
	ids := map[string]string{"javascript": "adopt-js-tests", "python": "adopt-py-pytest"}
	id := ids[command.Stack]
	if id == "" {
		id = "adopt-" + command.Stack + "-test"
	}
	if command.Root != "." {
		id += "-" + strings.TrimPrefix(bootstrap.TestRules([]stackdetect.TestCommand{command, command})[0].ID, bootstrap.TestRuleID+"-"+command.Stack+"-")
	}
	return Suggestion{
		ID: id, Kind: "require_command_success", Mode: "warn", requiresTests: true,
		Message: "Run " + command.Commands[0] + " before declaring done.", WhenPaths: command.WhenPaths, Commands: command.Commands, Cover: command.Cover,
		Evidence: []string{command.Evidence}, Reason: command.Evidence + " names the test command",
	}
}

// RenderText emits a compact human-readable summary. Used as the
// default `reconc adopt` output.
func RenderText(r Report) string {
	var b strings.Builder
	if len(r.Suggestions) == 0 && len(r.PackSuggestions) == 0 && len(r.Ambiguities) == 0 {
		b.WriteString("reconc adopt: no conventions detected in ")
		b.WriteString(r.RepoRoot)
		b.WriteString("\n")
		return b.String()
	}
	b.WriteString("Detected conventions in ")
	b.WriteString(r.RepoRoot)
	b.WriteString(":\n")
	for _, d := range r.Detected {
		b.WriteString("  - ")
		b.WriteString(d)
		b.WriteString("\n")
	}
	if len(r.Ambiguities) > 0 {
		b.WriteString("\nReview required:\n")
		for _, ambiguity := range r.Ambiguities {
			b.WriteString("  - ")
			b.WriteString(ambiguity)
			b.WriteString("; no package-manager command was inferred for that boundary.\n")
		}
	}
	if len(r.PackSuggestions) > 0 {
		b.WriteString("\nSuggested policy packs (review only; never auto-applied):\n")
		for _, suggestion := range r.PackSuggestions {
			b.WriteString("  - ")
			b.WriteString(suggestion.Name)
			b.WriteString(" (")
			b.WriteString(suggestion.DetectedStack)
			b.WriteString("): ")
			b.WriteString(suggestion.Reason)
			b.WriteString("\n")
		}
	}
	if len(r.Suggestions) > 0 {
		b.WriteString("\nSuggested rules (")
		b.WriteString(strconv.Itoa(len(r.Suggestions)))
		b.WriteString(" total, all warn-mode):\n\n")
	}
	for i, s := range r.Suggestions {
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString(". ")
		b.WriteString(s.ID)
		b.WriteString(" (")
		b.WriteString(s.Kind)
		b.WriteString(")\n     ")
		b.WriteString(s.Reason)
		b.WriteString("\n")
		if len(s.Commands) > 0 {
			b.WriteString("     -> ")
			b.WriteString(strings.Join(s.Commands, " | "))
			b.WriteString("\n")
		}
		if len(s.Paths) > 0 {
			b.WriteString("     -> paths: ")
			b.WriteString(strings.Join(s.Paths, ", "))
			b.WriteString("\n")
		}
		if len(s.Claims) > 0 {
			b.WriteString("     -> claim: ")
			b.WriteString(strings.Join(s.Claims, ", "))
			b.WriteString("\n")
		}
	}
	b.WriteString("\nNext steps:\n")
	if len(r.PackSuggestions) > 0 {
		b.WriteString("  - Review pack capabilities, then add selected names to extends manually.\n")
	}
	if len(r.Suggestions) > 0 {
		b.WriteString("  - Preview YAML:  reconc adopt ")
		b.WriteString(r.RepoRoot)
		b.WriteString(" --yaml\n")
		b.WriteString("  - Apply rules to .reconc.yml: reconc adopt ")
		b.WriteString(r.RepoRoot)
		b.WriteString(" --apply\n")
		b.WriteString("  - warn reports an unmet rule; block also stops the agent. Add --enforce to block on the tests.\n")
	}
	b.WriteString("  - JSON for agents: reconc adopt ")
	b.WriteString(r.RepoRoot)
	b.WriteString(" --json\n")
	return b.String()
}

// Apply inserts generated suggestion YAML into .reconc.yml's `rules:`
// block (or creates a minimal scaffold if the file is absent). Returns
// the list of rule ids actually written (skipping any that already
// exist with the same id to keep the operation idempotent). The write
// is atomic; an unwritable shape (inline non-empty rules list) fails
// loud instead of producing invalid YAML.
func Apply(repoRoot string, r Report) (added []string, err error) {
	err = bootstrap.WithRepositoryTransaction(repoRoot, func(root string) error {
		var applyErr error
		added, applyErr = applyLocked(root, r)
		return applyErr
	})
	return added, err
}

func applyLocked(repoRoot string, r Report) (added []string, err error) {
	configPath := filepath.Join(repoRoot, ".reconc.yml")
	existing, readErr := boundedio.ReadRegularFile(configPath, maxAdoptConfigBytes)
	missing := os.IsNotExist(readErr)
	if readErr != nil && !os.IsNotExist(readErr) {
		return nil, readErr
	}
	existingIDs, err := validateAdoptConfig(string(existing))
	if err != nil {
		return nil, fmt.Errorf("validate existing .reconc.yml: %w", err)
	}

	enforced := false
	for id := range existingIDs {
		enforced = enforced || isTestRule(id)
	}
	var items strings.Builder
	for _, s := range r.Suggestions {
		if _, exists := existingIDs[s.ID]; exists || s.requiresTests && enforced {
			continue
		}
		writeRule(&items, s)
		added = append(added, s.ID)
	}

	if len(added) == 0 {
		return nil, nil
	}

	content, err := renderConfigWithRules(string(existing), items.String())
	if err != nil {
		return nil, err
	}
	if _, err := validateAdoptConfig(content); err != nil {
		return nil, fmt.Errorf("validate candidate .reconc.yml: %w", err)
	}
	current, currentErr := boundedio.ReadRegularFile(configPath, maxAdoptConfigBytes)
	if currentErr != nil && !os.IsNotExist(currentErr) {
		return nil, fmt.Errorf("revalidate .reconc.yml before adopt publication: %w", currentErr)
	}
	if missing != os.IsNotExist(currentErr) || !bytes.Equal(current, existing) {
		return nil, fmt.Errorf(".reconc.yml changed during adopt; rerun adopt against the current repository state")
	}
	if _, err := atomicfile.WriteIfChanged(configPath, []byte(content), 0o644); err != nil {
		return nil, err
	}
	return added, nil
}

// topLevelKeyRegex matches a YAML top-level mapping key at column 0.
var topLevelKeyRegex = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*:`) })

// renderConfigWithRules inserts rendered rule items into the config's
// rules block. It converts an inline empty `rules: []` (the `reconc
// init` scaffold form) to block form, appends a `rules:` key when none
// exists, and inserts at the END of the rules block so top-level keys
// following it stay untouched.
func renderConfigWithRules(existing, items string) (string, error) {
	if strings.TrimSpace(existing) == "" {
		return "# .reconc.yml -- generated by `reconc adopt`.\n" +
			"# Start with warn-mode rules; switch to block once CI is green.\n\n" +
			"default_mode: warn\nrules:\n" + items, nil
	}
	lines := strings.Split(strings.TrimRight(existing, "\n"), "\n")
	rulesIdx := -1
	for i, line := range lines {
		if !strings.HasPrefix(line, "rules:") {
			continue
		}
		remainder, comment, _ := strings.Cut(strings.TrimPrefix(line, "rules:"), "#")
		if comment != "" {
			comment = " #" + comment
		}
		remainder = strings.TrimSpace(remainder)
		switch remainder {
		case "":
			// Block form; append into it.
		case "[]":
			lines[i] = "rules:" + comment
		default:
			return "", fmt.Errorf(".reconc.yml declares an inline rules list (`rules: %s`); convert it to block form before running `reconc adopt --apply`", remainder)
		}
		rulesIdx = i
		break
	}
	if rulesIdx < 0 {
		lines = append(lines, "rules:")
		rulesIdx = len(lines) - 1
	}
	insertAt := len(lines)
	for i := rulesIdx + 1; i < len(lines); i++ {
		if topLevelKeyRegex().MatchString(lines[i]) {
			insertAt = i
			break
		}
	}
	indentation := generatedIndentation
	for _, line := range lines[rulesIdx+1 : insertAt] {
		if entry := strings.TrimLeft(line, " "); strings.HasPrefix(entry, "- ") {
			indentation = line[:len(line)-len(entry)]
			break
		}
	}
	out := make([]string, 0, len(lines)+8)
	out = append(out, lines[:insertAt]...)
	for line := range strings.SplitSeq(strings.TrimRight(items, "\n"), "\n") {
		if line != "" {
			line = indentation + strings.TrimPrefix(line, generatedIndentation)
		}
		out = append(out, line)
	}
	out = append(out, lines[insertAt:]...)
	return strings.Join(out, "\n") + "\n", nil
}

// generatedIndentation stands before the entries that writeRule renders. A list takes
// the one it already has.
const generatedIndentation = "  "

func isTestRule(id string) bool {
	return id == bootstrap.TestRuleID || strings.HasPrefix(id, bootstrap.TestRuleID+"-")
}

func validateAdoptConfig(content string) (map[string]struct{}, error) {
	rules, err := parseAdoptConfig(content)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]struct{}, len(rules))
	for _, rule := range rules {
		ids[rule.ID] = struct{}{}
	}
	return ids, nil
}

func parseAdoptConfig(content string) ([]policy.Rule, error) {
	if strings.TrimSpace(content) == "" {
		content = "rules: []\n"
	}
	bundle := &ingest.SourceBundle{Sources: []policy.PolicySource{{
		Kind:    policy.SourceCompilerConfig,
		Path:    ".reconc.yml",
		Content: content,
	}}}
	parsed, err := parser.ParseRuleDocuments(bundle)
	if err != nil {
		return nil, err
	}
	return parsed.Rules, nil
}

// ToJSON serialises a Report for machine consumption.
func ToJSON(r Report, indent bool) ([]byte, error) {
	if indent {
		return json.MarshalIndent(r, "", "  ")
	}
	return json.Marshal(r)
}

// -------- helpers (tiny, stdlib-free-ish where useful) ---------------

func exists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0
}

func isDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

func contains(haystack []byte, needle string) bool {
	return bytes.Contains(haystack, []byte(needle))
}

type packageJSONDocument struct {
	Scripts map[string]string `json:"scripts"`
}

func detectRootJSRunner(packageManagers map[string][]string) (string, bool) {
	managers := []string{}
	for _, manager := range []string{"bun", "npm", "pnpm", "yarn"} {
		for _, evidence := range packageManagers[manager] {
			if !strings.Contains(filepath.ToSlash(evidence), "/") {
				managers = append(managers, manager)
				break
			}
		}
	}
	if len(managers) != 1 {
		return "", false
	}
	return managers[0] + " run", true
}

func packageScriptSuggestion(runner, script string) Suggestion {
	labels := map[string]struct {
		id      string
		message string
		reason  string
	}{
		"lint":      {id: "adopt-js-lint", message: "Run the JS/TS linter before declaring done.", reason: "package.json declares a non-empty 'lint' script"},
		"build":     {id: "adopt-js-build", message: "Run the JS/TS build before declaring done.", reason: "package.json declares a non-empty 'build' script"},
		"typecheck": {id: "adopt-ts-typecheck", message: "Run the TypeScript typecheck before declaring done.", reason: "package.json declares a non-empty 'typecheck' script"},
	}
	label := labels[script]
	return Suggestion{
		ID: label.id, Kind: "require_command_success", Mode: "warn", Message: label.message,
		WhenPaths: []string{"**/*.{js,jsx,ts,tsx,mjs,cjs,mts,cts}"}, Commands: []string{runner + " " + script},
		Evidence: []string{"package.json"}, Reason: label.reason,
	}
}

func rootTypeScriptConfig(repoRoot string) string {
	paths := []string{}
	if exists(filepath.Join(repoRoot, "tsconfig.json")) {
		paths = append(paths, filepath.Join(repoRoot, "tsconfig.json"))
	}
	variants, err := filepath.Glob(filepath.Join(repoRoot, "tsconfig.*.json"))
	if err == nil {
		paths = append(paths, variants...)
	}
	names := make([]string, 0, len(paths))
	for _, path := range paths {
		if exists(path) {
			names = append(names, filepath.Base(path))
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

func matchingManifestStack(selectors, detected []string) string {
	for _, selector := range selectors {
		for _, stack := range detected {
			if strings.EqualFold(selector, stack) {
				return stack
			}
		}
	}
	return ""
}

func quoteYAML(s string) string {
	return strconv.Quote(s)
}

func joinQuoted(xs []string) string {
	quoted := make([]string, len(xs))
	for i, x := range xs {
		quoted[i] = quoteYAML(x)
	}
	return strings.Join(quoted, ", ")
}
