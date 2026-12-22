package assurance

import "reconc.dev/reconc/internal/policy"

func evaluateWithWorkerLimit(repoRoot string, gates []policy.AssuranceGate, inputs Inputs, workerLimit int) ([]Finding, analysisStats, error) {
	findings, state, err := evaluateWithState(repoRoot, gates, inputs, workerLimit)
	return findings, state.analysisStats(), err
}

// Evaluate runs configured gates in declaration order. It returns operational
// errors for unreadable or over-budget authority surfaces so callers fail
// closed instead of silently accepting incomplete evidence.
func Evaluate(repoRoot string, gates []policy.AssuranceGate, inputs Inputs) ([]Finding, error) {
	findings, _, err := evaluateWithStats(repoRoot, gates, inputs)
	return findings, err
}

func evaluateWithStats(repoRoot string, gates []policy.AssuranceGate, inputs Inputs) ([]Finding, analysisStats, error) {
	return evaluateWithWorkerLimit(repoRoot, gates, inputs, maxAnalysisWorkers)
}

func (state *evaluationState) analysisStats() analysisStats {
	stats := analysisStats{
		BodyReads:                     state.stats.bodyReads.Load(),
		LineBuilds:                    state.stats.lineBuilds.Load(),
		JSONParses:                    state.stats.jsonParses.Load(),
		GoParses:                      state.stats.goParses.Load(),
		GoFormats:                     state.stats.goFormats.Load(),
		PathMatches:                   state.stats.pathMatches.Load(),
		PathResolutions:               state.stats.pathResolutions.Load(),
		PackageManagerDirectoryProbes: state.stats.packageManagerDirectoryProbes.Load(),
		PackageManagerLockProbes:      state.stats.packageManagerLockProbes.Load(),
		Files:                         int64(len(state.budget.files)),
		Bytes:                         state.budget.bytes,
	}
	for _, scoped := range state.scoped {
		child := scoped.analysisStats()
		stats.BodyReads += child.BodyReads
		stats.LineBuilds += child.LineBuilds
		stats.JSONParses += child.JSONParses
		stats.GoParses += child.GoParses
		stats.GoFormats += child.GoFormats
		stats.PathMatches += child.PathMatches
		stats.PathResolutions += child.PathResolutions
		stats.PackageManagerDirectoryProbes += child.PackageManagerDirectoryProbes
		stats.PackageManagerLockProbes += child.PackageManagerLockProbes
	}
	return stats
}
