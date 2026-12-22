package runtime

import (
	"testing"
)

func TestMergedWithPreservesOrder(t *testing.T) {
	a := ExecutionInputs{
		ReadPaths:  []string{"a"},
		WritePaths: []string{"x"},
	}
	b := ExecutionInputs{
		ReadPaths:  []string{"b"},
		WritePaths: []string{"y"},
	}
	merged := a.MergedWith(b)
	if len(merged.ReadPaths) != 2 || merged.ReadPaths[0] != "a" || merged.ReadPaths[1] != "b" {
		t.Errorf("merge order wrong: %v", merged.ReadPaths)
	}
	if len(merged.WritePaths) != 2 || merged.WritePaths[0] != "x" || merged.WritePaths[1] != "y" {
		t.Errorf("write merge order wrong: %v", merged.WritePaths)
	}
}

func TestEmptyHasNonNilSlices(t *testing.T) {
	e := Empty()
	if e.ReadPaths == nil || e.WritePaths == nil || e.Commands == nil ||
		e.Claims == nil || e.CommandResults == nil {
		t.Error("Empty() must return non-nil slices for JSON omitempty cleanliness")
	}
}
