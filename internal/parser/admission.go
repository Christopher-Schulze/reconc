package parser

import (
	"slices"
	"strconv"
	"strings"

	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/shellcommand"
	"reconc.dev/reconc/internal/templates"
)

// AdmitRules refuses rules that load but never apply, and rules that end the
// evaluation of all others at the first file they match. Only a compile asks
// for this: a policy that an earlier release compiled stays enforced after an
// update, and its author learns of the mistake with the next refresh.
func AdmitRules(rules []policy.Rule) error {
	for _, rule := range rules {
		context := "rule '" + rule.ID + "' (kind " + string(rule.Kind) + ") in " + rule.SourcePath
		if err := admitPathPatterns(rule, context); err != nil {
			return err
		}
		if rule.OutsideItsScope() {
			return &rerrors.RuleValidationError{
				Message: context + " never applies: its scope and its paths have no file in common. Both count from the repository root, so write the directory of the scope in front of the paths, or move the rule out of scopes; a rule about two areas is kind all_of with when_paths and checks",
			}
		}
		if err := validateDistinctVariables(rule, context); err != nil {
			return err
		}
		if err := validateCapturedVariables(rule, context); err != nil {
			return err
		}
		if err := admitForbiddenCommands(rule, context); err != nil {
			return err
		}
	}
	return nil
}

// admitForbiddenCommands refuses what no single invocation can be.
func admitForbiddenCommands(rule policy.Rule, context string) error {
	refuse := func(field string, commands []string) error {
		for index, command := range commands {
			if problem := shellcommand.CompileExpectation(command, 8).ForbidProblem(); problem != "" {
				return &rerrors.RuleValidationError{
					Message: context + " field '" + field + "[" + strconv.Itoa(index) + "]' cannot be forbidden: " + strconv.Quote(command) + " " + problem,
				}
			}
		}
		return nil
	}
	if rule.Kind == policy.KindForbidCommand {
		return refuse("commands", rule.Commands)
	}
	for index, check := range rule.Checks {
		if check.Kind == policy.KindForbidCommand {
			if err := refuse("checks["+strconv.Itoa(index)+"].commands", check.Commands); err != nil {
				return err
			}
		}
	}
	return nil
}

func admitPathPatterns(rule policy.Rule, context string) error {
	type patternField struct {
		name     string
		patterns []string
	}
	fields := []patternField{
		{"scopes[].paths", rule.ScopePaths}, {"paths", rule.Paths}, {"exclude_paths", rule.ExcludePaths},
		{"before_paths", rule.BeforePaths}, {"when_paths", rule.WhenPaths}, {"test_paths", rule.TestPaths},
	}
	for index, check := range rule.Checks {
		fields = append(fields, patternField{"checks[" + strconv.Itoa(index) + "].paths", check.Paths})
	}
	for index, gate := range rule.Assurance {
		name := "assurance[" + strconv.Itoa(index) + "]."
		fields = append(fields, patternField{name + "applicable_if", gate.ApplicableIf}, patternField{name + "scan_paths", gate.ScanPaths},
			patternField{name + "exclude_paths", gate.ExcludePaths}, patternField{name + "manifest_paths", gate.ManifestPaths},
			patternField{name + "manifest_markers", gate.ManifestMarkers})
		for _, exemption := range gate.Exemptions {
			fields = append(fields, patternField{name + "exemptions", []string{exemption.Path}})
		}
	}
	for _, field := range fields {
		for _, pattern := range field.patterns {
			if problem := unmatchablePathPattern(pattern); problem != "" {
				return &rerrors.RuleValidationError{
					Message: context + " field '" + field.name + "' has a pattern that matches no file: " + strconv.Quote(pattern) + " " + problem,
				}
			}
		}
	}
	return nil
}

// unmatchablePathPattern explains why no file of a repository can match
// pattern, or returns "". Evidence paths are relative to the repository root,
// use "/", and have no empty, "." or ".." segment, so a rule with such a
// pattern would compile and never apply. A pattern that ends in "**/" reaches
// only the directory before it.
func unmatchablePathPattern(pattern string) string {
	cleaned := strings.TrimSpace(pattern)
	if strings.HasPrefix(cleaned, "!") {
		return `starts with "!", which does not negate a pattern; name exceptions in exclude_paths of a deny_write rule, or write \! for a file name that starts with "!"`
	}
	switch {
	case cleaned == "~" || strings.HasPrefix(cleaned, "~/"):
		return "starts in a home directory, and rules only see files of the repository"
	case strings.HasPrefix(cleaned, "$"):
		return "starts with a variable, which stays as it is written; write the path from the repository root"
	case driveLetter.MatchString(cleaned):
		return "starts with a drive; write the path from the repository root"
	case windowsSeparator.MatchString(cleaned):
		return `has a "\" in front of a name, which only takes the next letter as it is; write "/" between directories`
	}
	segments := patternSegments(cleaned)
	kept := make([]string, 0, len(segments))
	for index, segment := range segments {
		switch segment {
		case "..":
			return `leaves its directory with ".."; write the path from the repository root`
		case "", ".":
			if index == len(segments)-1 && (len(kept) == 0 || kept[len(kept)-1] != "**") {
				kept = append(kept, "**")
			}
		default:
			kept = append(kept, segment)
		}
	}
	if corrected := strings.Join(kept, "/"); corrected != cleaned && corrected != "" {
		return "is not a path from the repository root; write " + strconv.Quote(corrected)
	}
	return ""
}

var (
	driveLetter      = lazyregexp.New(`^[A-Za-z]:[/\\]`)
	windowsSeparator = lazyregexp.New(`\\[A-Za-z0-9_.]|[A-Za-z0-9_]\\\*\*`)
)

// patternSegments splits a glob at each "/" outside of braces, classes and
// escapes.
func patternSegments(pattern string) []string {
	segments := []string{}
	start, braces, class := 0, 0, false
	for index := 0; index < len(pattern); index++ {
		switch char := pattern[index]; {
		case char == '\\':
			index++
		case class:
			class = char != ']'
		case char == '[':
			class = true
		case char == '{':
			braces++
		case char == '}' && braces > 0:
			braces--
		case char == '/' && braces == 0:
			segments = append(segments, pattern[start:index])
			start = index + 1
		}
	}
	return append(segments, pattern[start:])
}

// validateDistinctVariables rejects a pattern that names one variable twice in a
// kind that captures. Such a pattern has no compiled form, which would end the
// whole evaluation at the first path it could match.
func validateDistinctVariables(rule policy.Rule, context string) error {
	switch rule.Kind {
	case policy.KindRequireFreshFile, policy.KindRequireEvidence, policy.KindRequireScript, policy.KindCoupleChange,
		policy.KindAllOf, policy.KindAnyOf, policy.KindNot:
	default:
		return nil
	}
	for _, pattern := range slices.Concat(rule.WhenPaths, rule.Paths) {
		variables, err := templates.Variables(pattern)
		if err != nil {
			return &rerrors.RuleValidationError{Message: context + " pattern " + strconv.Quote(pattern) + ": " + err.Error()}
		}
		seen := map[string]bool{}
		for _, variable := range variables {
			if seen[variable.Name] {
				return &rerrors.RuleValidationError{Message: context + " pattern " + strconv.Quote(pattern) + " names {" + variable.Name + "} twice; give the second one another name"}
			}
			seen[variable.Name] = true
		}
	}
	return nil
}

// validateCapturedVariables checks every field that receives captures of
// when_paths. A variable that a matching pattern does not capture ends the whole
// evaluation at runtime, so no gate of the repository could be answered.
func validateCapturedVariables(rule policy.Rule, context string) error {
	type target struct{ field, value string }
	targets := []target{}
	addArgs := func(field string, args []string) {
		for index, arg := range args {
			targets = append(targets, target{field + "[" + strconv.Itoa(index) + "]", arg})
		}
	}
	for index, file := range rule.RequiredFiles {
		targets = append(targets, target{"required_files[" + strconv.Itoa(index) + "].path", file.Path})
	}
	for index, check := range rule.Evidence {
		targets = append(targets, target{"evidence[" + strconv.Itoa(index) + "].file", check.File})
	}
	addArgs("args", rule.Args)
	for index, check := range rule.Checks {
		field := "checks[" + strconv.Itoa(index) + "]."
		targets = append(targets, target{field + "path", check.Path}, target{field + "file", check.File})
		addArgs(field+"args", check.Args)
	}
	for _, target := range targets {
		variables, err := templates.Variables(target.value)
		if err != nil {
			return &rerrors.RuleValidationError{Message: context + " field '" + target.field + "' " + strconv.Quote(target.value) + ": " + err.Error()}
		}
		for _, variable := range variables {
			for _, pattern := range rule.WhenPaths {
				captured, err := templates.Variables(pattern)
				if err != nil {
					return &rerrors.RuleValidationError{Message: context + " field 'when_paths' " + strconv.Quote(pattern) + ": " + err.Error()}
				}
				if !slices.ContainsFunc(captured, func(known templates.Variable) bool { return known.Name == variable.Name }) {
					return &rerrors.RuleValidationError{Message: context + " field '" + target.field + "' uses {" + variable.Name + "}, but the when_paths pattern " + strconv.Quote(pattern) + " does not capture it; write {" + variable.Name + "} in place of one path segment there, or a fixed name here"}
				}
			}
		}
	}
	return nil
}
