package parser

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/templates"
)

const maxTemplateSnapshotBytes = 64 << 20

type templateSnapshot struct {
	entries map[string]*templates.Template
	bytes   int
}

func (s *templateSnapshot) resolve(name string) (*templates.Template, error) {
	name = strings.TrimSpace(name)
	if resolved := s.entries[name]; resolved != nil {
		return resolved, nil
	}
	if len(s.entries) >= maxParserRules {
		return nil, fmt.Errorf("template dependencies exceed %d entries", maxParserRules)
	}
	resolved, err := templates.Resolve(name)
	if err != nil {
		return nil, err
	}
	if resolved.ContentBytes() > maxTemplateSnapshotBytes-s.bytes {
		return nil, fmt.Errorf("template dependencies exceed %d input bytes", maxTemplateSnapshotBytes)
	}
	if s.entries == nil {
		s.entries = make(map[string]*templates.Template)
	}
	s.entries[name] = resolved
	s.bytes += resolved.ContentBytes()
	return resolved, nil
}

// ResolveTemplateDependenciesWithContext scans bounded source documents while
// honoring the caller lifecycle between sources and scoped rule collections.
func ResolveTemplateDependenciesWithContext(ctx context.Context, bundle *ingest.SourceBundle) ([]templates.Dependency, error) {
	if ctx == nil {
		return nil, context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if bundle == nil {
		return nil, fmt.Errorf("template dependency source bundle is nil")
	}
	if cache := knownTemplateReferences(bundle.Sources); cache != nil {
		return finishTemplateDependencies(ctx, cache)
	}
	cache := &templateSnapshot{}
	for _, source := range bundle.Sources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch source.Kind {
		case policy.SourceClaudeMD, policy.SourceAgentsMD, policy.SourceStartMD, policy.SourceCustomRuntime:
			continue
		}
		if !mayNameTemplate(source.Content) {
			continue
		}
		document, err := decodeRuleSourceDocumentBounded(source)
		if err != nil {
			return nil, err
		}
		if err := collectTemplateReferences(document.mapping["rules"], cache); err != nil {
			return nil, fmt.Errorf("template dependency in %s: %w", source.Path, err)
		}
		scopes, _ := document.mapping["scopes"].([]interface{})
		for _, raw := range scopes {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			scope, _ := raw.(map[string]interface{})
			if err := collectTemplateReferences(scope["rules"], cache); err != nil {
				return nil, fmt.Errorf("scoped template dependency in %s: %w", source.Path, err)
			}
		}
	}
	dependencies, err := finishTemplateDependencies(ctx, cache)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(dependencies))
	for name := range cache.entries {
		names = append(names, name)
	}
	slices.Sort(names)
	lastTemplateReferences.Store(&templateReferences{sources: slices.Clone(bundle.Sources), names: names})
	return dependencies, nil
}

// templateReferences names the templates that the exact sources of one bundle
// use. One command digests the same sources several times; only equal sources
// share the names, and the templates themselves are read again each time.
type templateReferences struct {
	sources []policy.PolicySource
	names   []string
}

var lastTemplateReferences atomic.Pointer[templateReferences]

// knownTemplateReferences reads the templates of already decoded sources. It
// returns nil when the sources are new or a template is gone, so that the
// complete scan names the source of the problem.
func knownTemplateReferences(sources []policy.PolicySource) *templateSnapshot {
	last := lastTemplateReferences.Load()
	if last == nil || !slices.Equal(last.sources, sources) {
		return nil
	}
	cache := &templateSnapshot{}
	for _, name := range last.names {
		if _, err := cache.resolve(name); err != nil {
			return nil
		}
	}
	return cache
}

func finishTemplateDependencies(ctx context.Context, cache *templateSnapshot) ([]templates.Dependency, error) {
	if err := validateTemplateCache(cache); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return templateDependencies(cache), nil
}

// mayNameTemplate reports whether a source can hold a template reference. A
// reference needs the key "template", and only an escape sequence or another
// encoding could spell it differently. Every other source has no dependency,
// so its identity needs no YAML tree. Its bytes are part of the source digest,
// which decides whether the lockfile describes them.
func mayNameTemplate(content string) bool {
	return strings.Contains(content, "template") || strings.Contains(content, `\`) || !utf8.ValidString(content)
}

func collectTemplateReferences(raw interface{}, cache *templateSnapshot) error {
	rules, _ := raw.([]interface{})
	for _, rawRule := range rules {
		rule, _ := rawRule.(map[string]interface{})
		name, _ := rule["template"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		_, err := cache.resolve(name)
		if err != nil {
			return err
		}
	}
	return nil
}

func templateDependencies(cache *templateSnapshot) []templates.Dependency {
	if len(cache.entries) == 0 {
		return nil
	}
	names := make([]string, 0, len(cache.entries))
	for name := range cache.entries {
		names = append(names, name)
	}
	sort.Strings(names)
	dependencies := make([]templates.Dependency, 0, len(names))
	for _, name := range names {
		dependencies = append(dependencies, cache.entries[name].Dependency())
	}
	return dependencies
}
