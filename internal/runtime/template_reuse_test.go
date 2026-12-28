package runtime

import (
	"fmt"
	"testing"
)

func TestMatchTemplateReusesThePattern(t *testing.T) {
	const pattern = "**/{a,b,c}*.{go,py,ts,js}"
	if _, matched, err := MatchTemplate(pattern, "src/a1.go"); err != nil || !matched {
		t.Fatal(matched, err)
	}
	if allocs := testing.AllocsPerRun(50, func() { _, _, _ = MatchTemplate(pattern, "src/a1.go") }); allocs > 40 {
		t.Errorf("%.0f allocations for a known pattern", allocs)
	}
	for n := range maxDynamicMatchers + 50 {
		if _, matched, err := MatchTemplate(fmt.Sprintf("dir%d/*.go", n), fmt.Sprintf("dir%d/x.go", n)); err != nil || !matched {
			t.Fatal(n, matched, err)
		}
	}
	if count := dynamicMatcherCount.Load(); count > maxDynamicMatchers+8 {
		t.Errorf("%d patterns are kept", count)
	}
}
