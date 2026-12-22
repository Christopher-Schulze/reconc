package ingest

import "context"

// boundedPolicyGlob expands one repository-relative glob without ever
// materializing an unbounded filepath.Glob result. The grammar is segment
// based (`*`, `?`, and character classes); `**` is not recursive magic.
func boundedPolicyGlob(root, pattern string) ([]string, error) {
	return boundedPolicyGlobWithContext(context.Background(), root, pattern)
}

func (r *repositorySourceReader) Read(relative string) ([]byte, error) {
	return r.ReadContext(context.Background(), relative)
}
