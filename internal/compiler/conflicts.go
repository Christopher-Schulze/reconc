package compiler

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/shellcommand"
)

// Conflict describes a detected static inconsistency between two
// compiled rules. Detection is deliberately conservative: only pairs
// with exact-match targeting (sorted, normalized paths) are flagged.
// Glob-overlap heuristics can be added later; for now we catch the
// obvious redundancies and contradictions without false positives.
type Conflict struct {
	// Kind is one of the ConflictKind* constants below.
	Kind string `json:"kind"`
	// RuleIDA is the earlier-declared rule in the pair (sort-stable).
	RuleIDA string `json:"rule_id_a"`
	// RuleIDB is the later-declared rule.
	RuleIDB string `json:"rule_id_b"`
	// Description is a one-line human summary fit for `doctor` output.
	Description string `json:"description"`
	// Paths is the shared/overlapping path list that triggered the
	// conflict (populated for path-based conflicts).
	Paths []string `json:"paths,omitempty"`
}

// Conflict kinds. Exported so test fixtures and CLI formatters can use
// them by name.
const (
	ConflictDuplicateDeny          = "duplicate_deny_write"
	ConflictDuplicateRequireRead   = "duplicate_require_read"
	ConflictDenyVsRequireRead      = "deny_vs_require_read"
	ConflictDuplicateRequireCmd    = "duplicate_require_command"
	ConflictDuplicateRequireClaim  = "duplicate_require_claim"
	ConflictForbidVsRequireCommand = "forbid_vs_require_command"
	ConflictAnalysisTruncated      = "analysis_truncated"
	MaxStaticConflicts             = 65536
)

// DetectConflicts runs the full static-analysis pass over a parsed
// rule set. Pure function, deterministic ordering (conflicts are
// returned sorted by (RuleIDA, RuleIDB, Kind)).
func DetectConflicts(rules []policy.Rule) []Conflict {
	var out []Conflict
	truncated := false
	appendConflicts := func(found []Conflict, more bool) {
		remaining := MaxStaticConflicts - len(out)
		if remaining <= 0 {
			truncated = truncated || len(found) != 0 || more
			return
		}
		if len(found) > remaining {
			found = found[:remaining]
			more = true
		}
		out = append(out, found...)
		truncated = truncated || more
	}

	// Index rules by kind for targeted scans. Composite rules
	// (all_of / any_of / not) are intentionally skipped here; they
	// need their own recursive check which is out of v1 scope.
	// Indexes borrow input rules only for this read-only invocation.
	byKind := map[policy.Kind][]*policy.Rule{}
	for index := range rules {
		r := &rules[index]
		byKind[r.Kind] = append(byKind[r.Kind], r)
	}

	// --- Exact-match duplicates within the same kind -----------------
	found, more := findDuplicateDenies(byKind[policy.KindDenyWrite], MaxStaticConflicts)
	appendConflicts(found, more)
	found, more = findDuplicateRequireReads(byKind[policy.KindRequireRead], MaxStaticConflicts-len(out))
	appendConflicts(found, more)
	found, more = findExactDuplicates(byKind[policy.KindRequireCommand], "commands", ConflictDuplicateRequireCmd, MaxStaticConflicts-len(out))
	appendConflicts(found, more)
	found, more = findExactDuplicates(byKind[policy.KindRequireClaim], "claims", ConflictDuplicateRequireClaim, MaxStaticConflicts-len(out))
	appendConflicts(found, more)

	// --- Cross-kind contradictions -----------------------------------
	// require_read asks for before_paths ahead of a write to paths. When
	// deny_write forbids the same paths, the read can never matter. That is
	// legal, but almost always an authoring mistake.
	found, more = findDenyVsRequireRead(byKind[policy.KindDenyWrite], byKind[policy.KindRequireRead], MaxStaticConflicts-len(out))
	appendConflicts(found, more)

	// A rule that requires a command is satisfiable when any listed command runs.
	// It only conflicts with one forbid_command rule when their trigger scopes
	// overlap and that forbid rule blocks every required alternative.
	requires := slices.Concat(byKind[policy.KindRequireCommand], byKind[policy.KindRequireCommandSuccess])
	found, more = findForbidVsRequireCommand(byKind[policy.KindForbidCommand], requires, MaxStaticConflicts-len(out))
	appendConflicts(found, more)
	if truncated {
		out = append(out, Conflict{
			Kind: ConflictAnalysisTruncated, RuleIDA: "~analysis", RuleIDB: "~limit",
			Description: "static conflict output exceeded 65536 pairs and was deterministically truncated",
		})
	}

	// Stable ordering.
	sort.Slice(out, func(i, j int) bool {
		if out[i].RuleIDA != out[j].RuleIDA {
			return out[i].RuleIDA < out[j].RuleIDA
		}
		if out[i].RuleIDB != out[j].RuleIDB {
			return out[i].RuleIDB < out[j].RuleIDB
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

// findDuplicateDenies compares both the denied paths and their bounded
// exceptions. Two deny_write rules with the same paths but different
// exclusions have different behavior and are therefore not redundant.
func findDuplicateDenies(rules []*policy.Rule, limit int) ([]Conflict, bool) {
	var out []Conflict
	groups := groupRulesByKey(rules, func(rule *policy.Rule) (string, bool) {
		pathsKey, ok := normalizedListsKey([][]string{rule.Paths})
		if !ok {
			return "", false
		}
		excludesKey := normalizedOptionalListKey(rule.ExcludePaths)
		return pathsKey + "exclude:" + excludesKey + triggerKey(rule), true
	})
	for _, group := range groups {
		for i := 0; i < len(group); i++ {
			for j := i + 1; j < len(group); j++ {
				if len(out) >= limit {
					return out, true
				}
				a, b := group[i], group[j]
				idA, idB := a.ID, b.ID
				if idB < idA {
					idA, idB = idB, idA
				}
				out = append(out, Conflict{
					Kind:        ConflictDuplicateDeny,
					RuleIDA:     idA,
					RuleIDB:     idB,
					Description: "rules '" + idA + "' and '" + idB + "' have identical paths and exclude_paths and are redundant",
					Paths:       append([]string(nil), a.Paths...),
				})
			}
		}
	}
	return out, false
}

// findExactDuplicates emits a Conflict for every pair of rules of the
// same kind whose target slice (selected by `field`) matches exactly
// after sorting. A pair is only reported once (smaller id first).
func findExactDuplicates(rules []*policy.Rule, field string, kind string, limit int) ([]Conflict, bool) {
	var out []Conflict
	groups := groupRulesByKey(rules, func(rule *policy.Rule) (string, bool) {
		key, ok := normalizedListsKey([][]string{selectField(rule, field)})
		return key + triggerKey(rule), ok
	})
	for _, group := range groups {
		for i := 0; i < len(group); i++ {
			for j := i + 1; j < len(group); j++ {
				if len(out) >= limit {
					return out, true
				}
				a, b := group[i], group[j]
				idA, idB := a.ID, b.ID
				if idB < idA {
					idA, idB = idB, idA
				}
				out = append(out, Conflict{
					Kind:        kind,
					RuleIDA:     idA,
					RuleIDB:     idB,
					Description: "rules '" + idA + "' and '" + idB + "' have identical " + field + " and when_paths and are redundant",
					Paths:       append([]string(nil), selectField(a, field)...),
				})
			}
		}
	}
	return out, false
}

// findDuplicateRequireReads compares the complete read-order obligation.
// paths selects writes governed by the rule; before_paths selects the reads
// that must precede them. Both non-empty lists must match for rules to be
// semantically redundant.
func findDuplicateRequireReads(rules []*policy.Rule, limit int) ([]Conflict, bool) {
	var out []Conflict
	groups := groupRulesByKey(rules, func(rule *policy.Rule) (string, bool) {
		key, ok := normalizedListsKey([][]string{rule.Paths, rule.BeforePaths})
		return key + triggerKey(rule), ok
	})
	for _, group := range groups {
		for i := 0; i < len(group); i++ {
			for j := i + 1; j < len(group); j++ {
				if len(out) >= limit {
					return out, true
				}
				a, b := group[i], group[j]
				idA, idB := a.ID, b.ID
				if idB < idA {
					idA, idB = idB, idA
				}
				out = append(out, Conflict{
					Kind:        ConflictDuplicateRequireRead,
					RuleIDA:     idA,
					RuleIDB:     idB,
					Description: "rules '" + idA + "' and '" + idB + "' have identical paths and before_paths and are redundant",
					Paths:       append([]string(nil), a.Paths...),
				})
			}
		}
	}
	return out, false
}

func findDenyVsRequireRead(denies, reads []*policy.Rule, limit int) ([]Conflict, bool) {
	var out []Conflict
	for _, d := range denies {
		denySet := map[string]struct{}{}
		for _, p := range d.Paths {
			denySet[p] = struct{}{}
		}
		for _, r := range reads {
			if len(d.ScopePaths) > 0 && (len(r.ScopePaths) == 0 || !staticTriggerScopesOverlap(d.ScopePaths, r.ScopePaths)) {
				// Outside of the scope of the denial the read still matters.
				continue
			}
			for _, w := range r.Paths {
				if exactPathListed(d.ExcludePaths, w) {
					continue
				}
				if _, ok := denySet[w]; ok {
					if len(out) >= limit {
						return out, true
					}
					idA, idB := d.ID, r.ID
					if idB < idA {
						idA, idB = idB, idA
					}
					out = append(out, Conflict{
						Kind:        ConflictDenyVsRequireRead,
						RuleIDA:     idA,
						RuleIDB:     idB,
						Description: "rule '" + d.ID + "' denies writes to '" + w + "' while '" + r.ID + "' triggers on the same path (unreachable)",
						Paths:       []string{w},
					})
					break // don't double-report for the same pair
				}
			}
		}
	}
	return out, false
}

func exactPathListed(paths []string, target string) bool {
	target = strings.TrimSpace(target)
	for _, path := range paths {
		if strings.TrimSpace(path) == target {
			return true
		}
	}
	return false
}

func findForbidVsRequireCommand(forbids, requires []*policy.Rule, limit int) ([]Conflict, bool) {
	var out []Conflict
	required := make([][]string, len(requires))
	invocations := map[string][]shellcommand.Invocation{}
	for index, r := range requires {
		required[index] = normalizedStaticCommands(r.Commands)
		for _, command := range required[index] {
			if _, known := invocations[command]; !known {
				invocations[command], _ = shellcommand.Invocations(command, 8)
			}
		}
	}
	for _, f := range forbids {
		var forbidden []shellcommand.CompiledExpectation
		for _, command := range normalizedStaticCommands(f.Commands) {
			forbidden = append(forbidden, shellcommand.CompileExpectation(command, 8))
		}
		// The evaluation decides in the same way, so a prefix also stops what it extends to.
		stops := map[string]bool{}
		stopped := func(command string) bool {
			result, known := stops[command]
			if !known {
				result = slices.ContainsFunc(invocations[command], func(invocation shellcommand.Invocation) bool {
					return slices.ContainsFunc(forbidden, func(expected shellcommand.CompiledExpectation) bool {
						matched, _ := expected.Match(invocation, f.CommandMatch == policy.CommandMatchPrefix, true)
						return matched
					})
				})
				stops[command] = result
			}
			return result
		}
		for index, r := range requires {
			blocked := required[index]
			if len(blocked) == 0 || !staticTriggerScopesOverlap(f.WhenPaths, r.WhenPaths) || !staticTriggerScopesOverlap(f.ScopePaths, r.ScopePaths) ||
				slices.ContainsFunc(blocked, func(command string) bool { return !stopped(command) }) {
				continue
			}
			if len(out) >= limit {
				return out, true
			}
			idA, idB := f.ID, r.ID
			if idB < idA {
				idA, idB = idB, idA
			}
			out = append(out, Conflict{
				Kind:        ConflictForbidVsRequireCommand,
				RuleIDA:     idA,
				RuleIDB:     idB,
				Description: "all commands required by '" + r.ID + "' are forbidden by '" + f.ID + "'",
				Paths:       blocked,
			})
		}
	}
	return out, false
}

// normalizedStaticCommands returns the distinct commands in sorted order.
func normalizedStaticCommands(commands []string) []string {
	normalized := make([]string, 0, len(commands))
	for _, command := range commands {
		if text := strings.Join(strings.Fields(command), " "); text != "" {
			normalized = append(normalized, text)
		}
	}
	slices.Sort(normalized)
	return slices.Compact(normalized)
}

func staticTriggerScopesOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	set := map[string]struct{}{}
	for _, path := range a {
		set[strings.TrimSpace(path)] = struct{}{}
	}
	for _, path := range b {
		if _, ok := set[strings.TrimSpace(path)]; ok {
			return true
		}
	}
	return false
}

// selectField picks the target slice for duplicate detection. Kept
// trivial so we don't need reflection.
func selectField(r *policy.Rule, field string) []string {
	switch field {
	case "paths":
		return r.Paths
	case "when_paths":
		return r.WhenPaths
	case "commands":
		return r.Commands
	case "claims":
		return r.Claims
	}
	return nil
}

// triggerKey identifies when a rule applies. Rules that ask for the same thing
// for other paths, in another scope or with another command comparison are not
// redundant.
func triggerKey(rule *policy.Rule) string {
	return "when:" + normalizedOptionalListKey(rule.WhenPaths) +
		"scope:" + normalizedOptionalListKey(rule.ScopePaths) + "match:" + string(rule.CommandMatch)
}

func groupRulesByKey(
	rules []*policy.Rule,
	keyFor func(*policy.Rule) (string, bool),
) [][]*policy.Rule {
	groups := make(map[string][]*policy.Rule)
	order := make([]string, 0, len(rules))
	for _, rule := range rules {
		key, ok := keyFor(rule)
		if !ok {
			continue
		}
		if _, exists := groups[key]; !exists {
			order = append(order, key)
		}
		groups[key] = append(groups[key], rule)
	}
	result := make([][]*policy.Rule, 0, len(order))
	for _, key := range order {
		if len(groups[key]) > 1 {
			result = append(result, groups[key])
		}
	}
	return result
}

func normalizedOptionalListKey(values []string) string {
	normalized := append([]string(nil), values...)
	for index := range normalized {
		normalized[index] = strings.TrimSpace(normalized[index])
	}
	sort.Strings(normalized)
	var key strings.Builder
	key.WriteString(strconv.Itoa(len(normalized)))
	key.WriteByte(':')
	for _, value := range normalized {
		key.WriteString(strconv.Itoa(len(value)))
		key.WriteByte(':')
		key.WriteString(value)
	}
	return key.String()
}

func normalizedListsKey(lists [][]string) (string, bool) {
	var key strings.Builder
	for _, values := range lists {
		if len(values) == 0 {
			return "", false
		}
		normalized := make([]string, len(values))
		for index, value := range values {
			normalized[index] = strings.TrimSpace(value)
		}
		sort.Strings(normalized)
		key.WriteString(strconv.Itoa(len(normalized)))
		key.WriteByte(':')
		for _, value := range normalized {
			key.WriteString(strconv.Itoa(len(value)))
			key.WriteByte(':')
			key.WriteString(value)
		}
		key.WriteByte(';')
	}
	return key.String(), true
}
