package runtime

import (
	"context"
	"path"
	"slices"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
)

// AdmitsPolicySourceWrites reports whether every proposed write changes a policy
// source and the stored lockfile, the policy that was compiled last, admits it.
//
// Policy sources that do not compile, or not yet, leave nothing to judge other
// work by. Their author must still be able to go on with them, or one typing
// mistake would end the session. What they say takes effect only with a refresh.
func AdmitsPolicySourceWrites(root string, reads, writes []string) bool {
	data, err := readLockfileBytes(root)
	if err != nil {
		return false
	}
	lock, err := decodeLockfile(data)
	if err != nil {
		// A merge conflict stands in the lockfile as well. HEAD holds the one that
		// was enforced before the merge.
		if lock, err = committedLockfile(root); err != nil {
			return false
		}
	}
	plan, err := compileRuntimePlanFromLockForRoot(lock, root)
	if err != nil {
		return false
	}
	inputs, err := NormalizeReplayInputs(root, ExecutionInputs{ReadPaths: reads, WritePaths: writes})
	if err != nil || len(inputs.WritePaths) == 0 {
		return false
	}
	sources, _ := lock.payload["sources"].([]interface{})
	for _, written := range inputs.WritePaths {
		if !policySourcePath(sources, written) {
			return false
		}
	}
	compiled := &CompiledPolicyEvaluator{plan: plan}
	if approvals, err := compiled.BoundApprovalRuleIDs(root, inputs.WritePaths); err != nil || len(approvals) > 0 {
		return false
	}
	report, err := evaluateRuntimePlanContext(context.Background(), root, plan, inputs, nil, evaluationPreWrite)
	return err == nil && !slices.ContainsFunc(report.Violations, func(violation Violation) bool { return violation.Mode.IsBlocking() })
}

func committedLockfile(root string) (*decodedLockfile, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitDiffTimeout)
	defer cancel()
	data, err := boundedexec.Output(gitexec.CommandContext(ctx, root, nil, "show", "HEAD:./"+ingest.LockfilePath), int(maxLockfileBytes))
	if err != nil {
		return nil, err
	}
	return decodeLockfile(data)
}

// policySourcePath reports a path that a compiled lockfile names as a source of
// the repository, or one where a new source is read.
func policySourcePath(sources []interface{}, written string) bool {
	if slices.Contains(ingest.ConfigCandidates, written) || slices.Contains([]string{"AGENTS.md", "CLAUDE.md", "start.md"}, written) {
		return true
	}
	for _, pattern := range append(slices.Clone(ingest.DefaultPolicyGlobs), ".reconc/runtimes/*.json") {
		if matched, err := path.Match(pattern, written); err == nil && matched {
			return true
		}
	}
	return slices.ContainsFunc(sources, func(item interface{}) bool {
		source, _ := item.(map[string]interface{})
		kind, _ := source["kind"].(string)
		return source["path"] == written && kind != string(policy.SourcePreset) && kind != string(policy.SourceGlobal)
	})
}
