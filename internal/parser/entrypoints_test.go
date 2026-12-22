package parser

import (
	"context"

	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/templates"
)

// ResolveTemplateDependencies resolves only references in rule-bearing source
// documents, including scopes. Candidate bundles are scanned from their own
// source bytes rather than inheriting a discovered repository's dependencies.
func ResolveTemplateDependencies(bundle *ingest.SourceBundle) ([]templates.Dependency, error) {
	return ResolveTemplateDependenciesWithContext(context.Background(), bundle)
}
