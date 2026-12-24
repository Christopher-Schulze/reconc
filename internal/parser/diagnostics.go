package parser

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
	"reconc.dev/reconc/internal/commandmeta"
	rerrors "reconc.dev/reconc/internal/errors"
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
	location := fmt.Sprintf("%s:%d", src.Path, src.LineStart+node.Line)
	return &rerrors.RuleValidationError{Message: location + ": " + invalid.Message, Cause: invalid.Cause}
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
