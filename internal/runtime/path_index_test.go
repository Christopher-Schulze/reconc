package runtime

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"
)

// The index answers like a comparison with every path, in the same order.
func TestThePathIndexAnswersLikeAComparisonWithEveryPath(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	names := []string{"a", "ab", "a.go", "b", "m1", "m10", "[x]", "x*", "{y}", "Ä", "a b"}
	pick := func() string { return names[random.Intn(len(names))] }
	paths := []string{}
	for range 400 {
		path := pick()
		for range random.Intn(3) {
			path += "/" + pick()
		}
		paths = append(paths, path)
	}
	parts := append([]string{"*", "**", "?", "a*", "*.go", "m1*", "{a,b}", `\[x\]`, `x\*`, `\{y\}`, "[ab]"}, names[:6]...)
	index := newPathIndex(paths)
	for range 4000 {
		patterns := []string{}
		for range 1 + random.Intn(2) {
			pattern := parts[random.Intn(len(parts))]
			for range random.Intn(3) {
				pattern += "/" + parts[random.Intn(len(parts))]
			}
			patterns = append(patterns, pattern)
		}
		want, err := matchingPathsWithMatchers(nil, paths, patterns)
		if err != nil {
			t.Fatal(err)
		}
		got, err := index.matching(patterns)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%q: %q, %v; want %q", patterns, got, err, want)
		}
		if one, err := index.any(patterns[0]); err != nil || one != (len(mustMatch(t, paths, patterns[:1])) > 0) {
			t.Fatalf("%q: any = %t, %v", patterns[0], one, err)
		}
	}
}

func mustMatch(t *testing.T, paths, patterns []string) []string {
	matched, err := matchingPathsWithMatchers(nil, paths, patterns)
	if err != nil {
		t.Fatal(err)
	}
	return matched
}

func BenchmarkBoundPatternPerFile(b *testing.B) {
	for _, files := range []int{1000, 4000} {
		paths := make([]string, files)
		for index := range paths {
			paths[index] = fmt.Sprintf("pkg/m%d/a.go", index)
		}
		b.Run(fmt.Sprint(files), func(b *testing.B) {
			for range b.N {
				index := newPathIndex(paths)
				for file := range paths {
					if found, err := index.any(fmt.Sprintf("pkg/m%d/README.md", file)); err != nil || found {
						b.Fatal(found, err)
					}
				}
			}
		})
	}
}
