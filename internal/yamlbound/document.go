// Package yamlbound owns the bounded YAML-to-mapping admission boundary shared
// by every generic policy, template, and diagnostic YAML consumer.
package yamlbound

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/lazyregexp"
)

const (
	MaxDepth         = 32
	MaxNodes         = 131072
	MaxExpandedNodes = 262144
	MaxAliases       = 1024
	MaxScalarBytes   = 4 << 20
)

type bounds struct {
	rawNodes      int
	expandedNodes int
	scalarBytes   int
	aliases       int
	activeAliases map[*yaml.Node]bool
}

// DecodeMapping decodes exactly one bounded YAML mapping. It admits raw syntax
// before counting the expanded alias graph without materializing a duplicate tree.
func DecodeMapping(body []byte, context string) (*yaml.Node, map[string]interface{}, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, map[string]interface{}{}, nil
	}
	decoder := yaml.NewDecoder(bytes.NewReader(body))
	var document yaml.Node
	if err := decoder.Decode(&document); err == io.EOF {
		return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, map[string]interface{}{}, nil
	} else if err != nil {
		return nil, nil, &rerrors.RuleValidationError{Message: "invalid yaml in " + context + syntaxHint(err), Cause: atBrokenLine(body, err)}
	}
	var trailing yaml.Node
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, nil, &rerrors.RuleValidationError{Message: "YAML input must contain exactly one document in " + context}
		}
		return nil, nil, &rerrors.RuleValidationError{Message: "invalid trailing yaml in " + context, Cause: err}
	}
	limit := bounds{activeAliases: make(map[*yaml.Node]bool)}
	if err := walkRaw(&document, 0, &limit, context); err != nil {
		return nil, nil, err
	}
	if err := walkExpanded(&document, 0, &limit, context); err != nil {
		return nil, nil, err
	}
	var decoded interface{}
	if err := document.Decode(&decoded); err != nil {
		return nil, nil, &rerrors.RuleValidationError{Message: "invalid yaml in " + context, Cause: err}
	}
	if decoded == nil {
		if len(document.Content) == 0 {
			return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, map[string]interface{}{}, nil
		}
		return nil, nil, &rerrors.RuleValidationError{Message: "expected a YAML mapping in " + context + "; explicit null is not an empty mapping"}
	}
	mapping, ok := decoded.(map[string]interface{})
	if !ok || len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, nil, &rerrors.RuleValidationError{Message: "expected a YAML mapping in " + context}
	}
	return document.Content[0], mapping, nil
}

var errorLine = lazyregexp.New(`^yaml: (?:line \d+: )?`)

// maxBracketLines bounds the search for a bracket that stays open.
const maxBracketLines = 200

// atBrokenLine corrects the line of a syntax error. The library names the start of
// the block around it, or no line at all.
func atBrokenLine(body []byte, err error) error {
	message := errorLine.ReplaceAllString(err.Error(), "")
	lines := bytes.SplitAfter(body, []byte("\n"))
	parse := func(count int) error {
		var document yaml.Node
		return yaml.Unmarshal(bytes.Join(lines[:count], nil), &document)
	}
	fails := func(count int) bool {
		found := parse(count)
		return found != nil && errorLine.ReplaceAllString(found.Error(), "") == message
	}
	broken := 0
	switch {
	case containsAny(message, "expected '-' indicator", "expected key", "tab character", "unknown anchor"):
		// The text up to the broken line fails in the same way, a shorter one does not.
		broken = 1 + sort.Search(len(lines)-1, func(index int) bool { return fails(index + 1) })
	case containsAny(message, "expected ',' or ']'", "expected ',' or '}'"):
		// The named line stands near the open bracket. Every text that ends behind
		// the bracket fails, one that ends before it does not.
		if _, scanned := fmt.Sscanf(err.Error(), "yaml: line %d:", &broken); scanned != nil {
			return err
		}
		broken = min(broken+1, len(lines))
		for steps := 0; broken > 1 && parse(broken-1) != nil; steps++ {
			if broken--; steps == maxBracketLines {
				return err
			}
		}
		if parse(broken) == nil {
			return err
		}
		return fmt.Errorf("yaml: line %d: %s", broken, message)
	case !strings.HasPrefix(err.Error(), "yaml: line "):
		// The library leaves out the first line.
		broken = 1
	default:
		return err
	}
	if broken > len(lines) || !fails(broken) {
		return err
	}
	return fmt.Errorf("yaml: line %d: %s", broken, message)
}

func containsAny(text string, parts ...string) bool {
	return slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(text, part) })
}

// syntaxHint explains the three slips behind most syntax errors of a policy.
func syntaxHint(err error) string {
	switch text := err.Error(); {
	case strings.Contains(text, "did not find expected alphabetic or numeric character"):
		return ` (put a value that starts with "*" or "&" in quotes)`
	case strings.Contains(text, "mapping values are not allowed"):
		return ` (put a text that contains ": " in quotes)`
	case strings.Contains(text, "found character that cannot start any token"):
		return " (indent with spaces, not with tabs, and put a value that starts with \"@\", \"`\" or \"%\" in quotes)"
	}
	return ""
}

func walkRaw(node *yaml.Node, depth int, limit *bounds, context string) error {
	if node == nil {
		return nil
	}
	if depth > MaxDepth {
		return limitError(context, "yaml nesting depth", depth, MaxDepth, "levels")
	}
	limit.rawNodes++
	if limit.rawNodes > MaxNodes {
		return limitError(context, "yaml nodes", limit.rawNodes, MaxNodes, "nodes")
	}
	if node.Kind == yaml.ScalarNode && node.Value == "<<" && node.ShortTag() == "!!merge" {
		return &rerrors.RuleValidationError{Message: "YAML merge keys are not supported in " + context + "; write fields explicitly"}
	}
	if node.Kind == yaml.AliasNode {
		limit.aliases++
		if limit.aliases > MaxAliases {
			return limitError(context, "yaml aliases", limit.aliases, MaxAliases, "aliases")
		}
		return nil
	}
	for _, child := range node.Content {
		if err := walkRaw(child, depth+1, limit, context); err != nil {
			return err
		}
	}
	return nil
}

func walkExpanded(node *yaml.Node, depth int, limit *bounds, context string) error {
	if node == nil {
		return nil
	}
	if depth > MaxDepth {
		return limitError(context, "yaml nesting depth", depth, MaxDepth, "levels")
	}
	if node.Kind == yaml.AliasNode {
		if node.Alias == nil {
			return &rerrors.RuleValidationError{Message: "invalid yaml alias in " + context}
		}
		if limit.activeAliases[node.Alias] {
			return &rerrors.RuleValidationError{Message: "recursive yaml alias in " + context}
		}
		limit.activeAliases[node.Alias] = true
		if err := walkExpanded(node.Alias, depth, limit, context); err != nil {
			return err
		}
		delete(limit.activeAliases, node.Alias)
		return nil
	}
	limit.expandedNodes++
	if limit.expandedNodes > MaxExpandedNodes {
		return limitError(context, "expanded yaml nodes", limit.expandedNodes, MaxExpandedNodes, "nodes")
	}
	if node.Kind == yaml.ScalarNode {
		limit.scalarBytes += len(node.Value)
		if limit.scalarBytes > MaxScalarBytes {
			return limitError(context, "decoded scalar bytes", limit.scalarBytes, MaxScalarBytes, "bytes")
		}
	}
	for _, child := range node.Content {
		if err := walkExpanded(child, depth+1, limit, context); err != nil {
			return err
		}
	}
	return nil
}

func limitError(context, field string, actual, maximum int, unit string) error {
	return &rerrors.RuleValidationError{Message: fmt.Sprintf(
		"%s %s actual=%d %s exceeds maximum=%d %s",
		context, field, actual, unit, maximum, unit,
	)}
}
