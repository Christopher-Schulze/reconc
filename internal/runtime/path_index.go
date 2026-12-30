package runtime

import (
	"slices"
	"sort"
	"strings"
)

// pathIndex finds the paths that a pattern matches without comparing it with all of
// them. A rule that binds a pattern to every changed file asks once per file.
type pathIndex struct {
	paths []string
	// order lists the positions of the paths in the order of their names.
	order []int
}

func newPathIndex(paths []string) *pathIndex {
	index := &pathIndex{paths: paths, order: make([]int, len(paths))}
	for position := range paths {
		index.order[position] = position
	}
	slices.SortFunc(index.order, func(one, other int) int { return strings.Compare(paths[one], paths[other]) })
	return index
}

// candidates returns the positions of the paths that start like the pattern does in
// front of its first special character. Two stars behind a slash also match the
// directory itself, so a slash at the end does not count.
func (index *pathIndex) candidates(pattern string) []int {
	start := pattern
	if special := strings.IndexAny(pattern, `*?[{\`); special >= 0 {
		start = strings.TrimSuffix(pattern[:special], "/")
	}
	first := sort.Search(len(index.order), func(at int) bool { return index.paths[index.order[at]] >= start })
	last := first + sort.Search(len(index.order)-first, func(at int) bool {
		return !strings.HasPrefix(index.paths[index.order[first+at]], start)
	})
	return index.order[first:last]
}

// matching returns the paths that one of the patterns matches, in their own order.
func (index *pathIndex) matching(patterns []string) ([]string, error) {
	var positions []int
	for _, pattern := range patterns {
		matcher, err := CompilePathMatcher(pattern)
		if err != nil {
			return nil, err
		}
		for _, position := range index.candidates(matcher.Pattern()) {
			if matcher.Match(index.paths[position]) {
				positions = append(positions, position)
			}
		}
	}
	slices.Sort(positions)
	matched := []string{}
	for _, position := range slices.Compact(positions) {
		matched = append(matched, index.paths[position])
	}
	return matched, nil
}

// compileConcreteCouplePattern is the compile seam for owner-substituted companion
// patterns.
var compileConcreteCouplePattern = CompilePathMatcher

// any reports whether the pattern matches one of the paths.
func (index *pathIndex) any(pattern string) (bool, error) {
	matcher, err := compileConcreteCouplePattern(pattern)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(index.candidates(matcher.Pattern()), func(position int) bool {
		return matcher.Match(index.paths[position])
	}), nil
}
