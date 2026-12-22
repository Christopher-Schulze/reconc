// Package donecheck centralises validation rules for TASK Done state.
//
// The workflow audit verifies with them that a TASK detail file is complete
// enough to be archived to docs/tasks/done/.
//
// All structural facts (required sections, allowed status values, allowed Spec
// Parity values, placeholder markers, ...) live in
// tools/reconc/harness/template/config/workflow/task-schema.yaml and are loaded at startup via
// LoadSchema. DefaultSchema() mirrors the YAML so tests and the failure-safe
// path do not need disk access.
package donecheck

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	stateLine    = "State: "
	headerStatus = "## Status"
	headerFinal  = "## Final Reality Check"
)

var finalFieldRe = regexp.MustCompile(`^- ([A-Za-z ]+):\s*(.+)$`)

// CheckFinalRealityCheck validates the "## Final Reality Check" section of a
// TASK detail file against the supplied Schema. Failures are returned as
// plain strings without any file/path prefix so callers can prepend their
// own context (audit prepends the file path, the tool prepends nothing).
func CheckFinalRealityCheck(content string, schema Schema) []string {
	section := ExtractSection(content, headerFinal)
	if strings.TrimSpace(section) == "" {
		return []string{"done TASK missing " + headerFinal}
	}
	fields := ParseBulletFields(section)
	var failures []string
	for _, field := range schema.FinalRealityCheck.RequiredFields {
		value := strings.TrimSpace(fields[field])
		if value == "" {
			failures = append(failures, fmt.Sprintf("Final Reality Check missing %s", field))
			continue
		}
		if IsPlaceholderValue(value, schema) {
			failures = append(failures, fmt.Sprintf("Final Reality Check %s is placeholder content", field))
		}
	}
	if parity := strings.TrimSpace(fields["Spec Parity"]); parity != "" && !schema.IsValidSpecParity(parity) {
		failures = append(failures, "Spec Parity must be "+strings.Join(schema.FinalRealityCheck.SpecParityValues, ", "))
	}
	prefix := schema.FinalRealityCheck.RealityCheckPrefix
	if reality := strings.TrimSpace(fields["Reality Check"]); reality != "" && !strings.HasPrefix(reality, prefix) {
		failures = append(failures, fmt.Sprintf("Reality Check must start with %q", prefix))
	}
	// The per-TASK Reality-Check loop (docs/task-loop-workflow.md) must be run
	// before Done; its outcome is attested in the "Reality Check Loop" field and
	// must assert completion ("PASS ..."), so the forensic re-review cannot be
	// silently skipped between finishing a TASK and continuing to the next.
	if loop := strings.TrimSpace(fields["Reality Check Loop"]); loop != "" && !strings.HasPrefix(loop, "PASS") {
		failures = append(failures, `Reality Check Loop must start with "PASS" and confirm the per-TASK loop in docs/task-loop-workflow.md ran with nothing left`)
	}
	noCode := schema.FinalRealityCheck.TestsNoCodeMarker
	if tests := strings.TrimSpace(fields["Tests"]); tests != "" && tests != noCode && !HasTestIntent(tests, schema) {
		failures = append(failures, fmt.Sprintf("Tests must name test/coverage proof or %s", noCode))
	}
	if parity := strings.TrimSpace(fields["Spec Parity"]); parity == "EXCEEDS_USER_ACCEPTED_NO_SPEC_EDIT" {
		handling := strings.ToLower(fields["Beyond Spec Handling"])
		matched := false
		for _, kw := range schema.FinalRealityCheck.ExceedsUserAcceptedKeywords {
			if strings.Contains(handling, strings.ToLower(kw)) {
				matched = true
				break
			}
		}
		if !matched {
			failures = append(failures, "user-accepted spec exceedance must mention "+strings.Join(schema.FinalRealityCheck.ExceedsUserAcceptedKeywords, "/"))
		}
	}
	if strings.TrimSpace(fields["Spec Parity"]) == "MATCHES" && HasScopeReductionMarker(section) {
		failures = append(failures, "Spec Parity MATCHES cannot be used when Final Reality Check mentions reduced/deferred/incomplete scope")
	}
	return failures
}

// ExtractSection returns the body of an H2 section identified by its header
// line (e.g. "## Status"). The body stops at the next H2 header. Returns ""
// when the header is not found.
func ExtractSection(content string, header string) string {
	lines := strings.Split(content, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == header {
			start = i + 1
			break
		}
	}
	if start == -1 {
		return ""
	}
	end := len(lines)
	for i := start; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n")
}

// ParseBulletFields parses bullet-list `- Field: value` lines into a map.
func ParseBulletFields(section string) map[string]string {
	fields := map[string]string{}
	for _, line := range strings.Split(section, "\n") {
		match := finalFieldRe.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		fields[match[1]] = strings.TrimSpace(match[2])
	}
	return fields
}

// ParseState reads the State value from the ## Status section.
func ParseState(content string) string {
	section := ExtractSection(content, headerStatus)
	for _, line := range strings.Split(section, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, stateLine) {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, stateLine))
		}
	}
	return ""
}

// HasSubTaskWithIcon reports whether section contains any "- [<icon>]" line.
func HasSubTaskWithIcon(section string, icon string) bool {
	prefix := "- [" + icon + "]"
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			return true
		}
	}
	return false
}

// IsPlaceholderValue reports whether a Final Reality Check field value is one
// of the schema's placeholder markers (case-insensitive). Values containing
// "todo" up to 40 chars long also count as placeholder.
func IsPlaceholderValue(value string, schema Schema) bool {
	normalized := strings.ToLower(strings.TrimSpace(value))
	for _, placeholder := range schema.PlaceholderValues {
		if normalized == strings.ToLower(placeholder) {
			return true
		}
	}
	if len(normalized) <= 40 && strings.Contains(normalized, "todo") {
		return true
	}
	return false
}

// HasTestIntent reports whether free-form text references real test/coverage
// evidence using one of the schema's test_intent_keywords.
func HasTestIntent(content string, schema Schema) bool {
	normalized := strings.ToLower(content)
	for _, kw := range schema.TestIntentKeywords {
		if strings.Contains(normalized, strings.ToLower(kw)) {
			return true
		}
	}
	return false
}

func HasScopeReductionMarker(content string) bool {
	normalized := strings.ToLower(content)
	for _, safe := range []string{
		"no deferred",
		"not deferred",
		"no follow-up task",
		"no follow up task",
		"no remaining work",
		"no partial implementation",
		"no scope reduced",
	} {
		normalized = strings.ReplaceAll(normalized, safe, "")
	}
	markers := []string{
		"deferred to",
		"follow-up task",
		"follow up task",
		"not implemented",
		"not complete",
		"partial implementation",
		"producer-only",
		"scope reduced",
		"remaining work",
	}
	for _, marker := range markers {
		if strings.Contains(normalized, marker) {
			return true
		}
	}
	return false
}
