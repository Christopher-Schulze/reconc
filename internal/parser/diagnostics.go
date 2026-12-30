package parser

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"reconc.dev/reconc/internal/commandmeta"
	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/policy"
)

// atRule names the file and line of the rule a validation error belongs to.
// path leads from the document to the rule through keys and list positions.
func atRule(src policy.PolicySource, document *yaml.Node, err error, path ...any) error {
	var invalid *rerrors.RuleValidationError
	if !errors.As(err, &invalid) {
		return err
	}
	node := document
	for _, step := range path {
		if node != nil && node.Kind == yaml.AliasNode {
			node = node.Alias
		}
		if node == nil {
			return err
		}
		switch step := step.(type) {
		case string:
			index := slices.IndexFunc(node.Content, func(child *yaml.Node) bool { return child.Value == step })
			if node.Kind != yaml.MappingNode || index < 0 || index+1 >= len(node.Content) {
				return err
			}
			node = node.Content[index+1]
		case int:
			if node.Kind != yaml.SequenceNode || step >= len(node.Content) {
				return err
			}
			node = node.Content[step]
		}
	}
	location := fmt.Sprintf("%s:%d", src.Path, node.Line)
	return &rerrors.RuleValidationError{Message: location + ": " + invalid.Message, Cause: invalid.Cause}
}

// definingSource is a source with the document in which it defines rules.
type definingSource struct {
	policy.PolicySource
	document *yaml.Node
}

func duplicateRule(id string, first, again definingSource, where string) error {
	firstLines, lines := ruleLines(first.document, id), ruleLines(again.document, id)
	if first.document == again.document && len(lines) > 1 {
		lines = lines[1:]
	}
	return &rerrors.RuleValidationError{Message: "duplicate rule id: " + id + " (first defined in " + atLine(first.Path, firstLines) +
		", redefined in " + where + atLine(again.Path, lines) + ")"}
}

func atLine(path string, lines []int) string {
	if len(lines) == 0 {
		return path
	}
	return fmt.Sprintf("%s:%d", path, lines[0])
}

// ruleLines returns the lines of the rules with the id, also below scopes.
func ruleLines(node *yaml.Node, id string) []int {
	var lines []int
	eachEntry(node, "rules", func(rule *yaml.Node) {
		for index := 0; index+1 < len(rule.Content); index += 2 {
			if rule.Kind == yaml.MappingNode && rule.Content[index].Value == "id" && strings.TrimSpace(rule.Content[index+1].Value) == id {
				lines = append(lines, rule.Line)
			}
		}
	})
	eachEntry(node, "scopes", func(scope *yaml.Node) { lines = append(lines, ruleLines(scope, id)...) })
	return lines
}

// eachEntry visits the entries of the list that a mapping has under a key.
func eachEntry(node *yaml.Node, key string, visit func(*yaml.Node)) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == key && node.Content[index+1].Kind == yaml.SequenceNode {
			for _, entry := range node.Content[index+1].Content {
				visit(entry)
			}
		}
	}
}

var actionEntry = lazyregexp.New(`\bactions\.(tools|rules|budgets|approvals|detectors)\[(\d+)\]`)

// AtActionEntry names the file and line of the entry of an action policy that an error
// belongs to. It reads the compiler config again, which only a refused policy costs.
func AtActionEntry(sources []policy.PolicySource, err error) error {
	var invalid *rerrors.RuleValidationError
	if !errors.As(err, &invalid) {
		return err
	}
	named := actionEntry.FindStringSubmatch(invalid.Message)
	if named == nil {
		return err
	}
	position, _ := strconv.Atoi(named[2])
	for _, source := range sources {
		if source.Kind != policy.SourceCompilerConfig {
			continue
		}
		document, decodeErr := decodeRuleSourceDocumentBounded(source)
		if decodeErr != nil {
			continue
		}
		if located := atRule(source, document.root, invalid, "actions", named[1], position); located != error(invalid) {
			return located
		}
	}
	return err
}

// oneOf names the closest valid value for a typo, or every valid value.
func oneOf(value string, valid []string) string {
	written := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), "-", "_")
	if closest := commandmeta.Closest(valid, written); closest != "" {
		return "did you mean '" + closest + "'?"
	}
	return "valid are " + strings.Join(valid, ", ")
}

func kindNames() []string {
	names := make([]string, 0, len(policy.AllKinds()))
	for _, kind := range policy.AllKinds() {
		names = append(names, string(kind))
	}
	return names
}
