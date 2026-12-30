package runtime

import (
	"slices"
	"testing"
)

// Git names a submodule as one path, also after its new commit was committed. A rule
// about files in it recognizes such a path only if Git named it.
func TestCommittedWritesAreNamedByGit(t *testing.T) {
	inputs := ExecutionInputs{
		WritePaths: []string{"a.go"}, WriteEpochs: map[string]uint64{"a.go": 1}, CommittedWrites: map[string]uint64{"vendor/lib": 2},
	}.includingCommitted()
	if got := gitOnly(inputs); !slices.Equal(got, []string{"vendor/lib"}) {
		t.Errorf("named by Git: %q", got)
	}
	if inputs.GitPaths == nil || len(inputs.WritePaths) != 2 {
		t.Errorf("inputs = %+v", inputs)
	}
}
