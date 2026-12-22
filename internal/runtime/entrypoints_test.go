package runtime

import (
	"context"

	"reconc.dev/reconc/internal/policy"
)

// CheckRepoPolicyForKinds evaluates only the requested top-level rule kinds
// while keeping lockfile loading, freshness checks, path normalization and
// unsupported-kind validation identical to CheckRepoPolicy.
func CheckRepoPolicyForKinds(startPath string, inputs ExecutionInputs, allowedKinds map[policy.Kind]struct{}) (*CheckReport, error) {
	return CheckRepoPolicyForKindsContext(context.Background(), startPath, inputs, allowedKinds)
}

// CheckRepoPolicyForKindsContext evaluates selected kinds under the caller lifecycle.
func CheckRepoPolicyForKindsContext(ctx context.Context, startPath string, inputs ExecutionInputs, allowedKinds map[policy.Kind]struct{}) (*CheckReport, error) {
	return NewEvaluator().CheckRepoPolicyForKindsContext(ctx, startPath, inputs, allowedKinds)
}

// CheckRepoPolicyForPreCommand evaluates prevention rules before a shell
// command executes. Top-level forbid_command rules and composites containing a
// forbid_command sub-check are included so composing a prevention rule never
// silently demotes it to Stop-time detection. `not { forbid_command }` is
// reached from the parent path trigger even when the inner matcher misses.
func CheckRepoPolicyForPreCommand(startPath string, inputs ExecutionInputs) (*CheckReport, error) {
	return CheckRepoPolicyForPreCommandContext(context.Background(), startPath, inputs)
}

// CheckRepoPolicyForPreCommandContext evaluates prevention rules under the caller lifecycle.
func CheckRepoPolicyForPreCommandContext(ctx context.Context, startPath string, inputs ExecutionInputs) (*CheckReport, error) {
	return NewEvaluator().CheckRepoPolicyForPreCommandContext(ctx, startPath, inputs)
}

func (e *Evaluator) loadFreshRuntimePlan(root string) (*runtimePlan, error) {
	return e.loadFreshRuntimePlanWithContext(context.Background(), root)
}

func (e *Evaluator) loadFreshRuntimePlanWithContext(ctx context.Context, root string) (*runtimePlan, error) {
	return e.loadFreshRuntimePlanWithDiscovery(ctx, root, nil)
}

func (e *Evaluator) loadRuntimePlanWithContext(ctx context.Context, root string) (*runtimePlan, error) {
	return e.loadRuntimePlanWithDiscovery(ctx, root, nil)
}

// RunScript executes the given script under timeout enforcement and
// returns a structured ScriptOutcome.
//
// Behavior:
//   - cwd      = repoRoot (script always sees the repo from its root)
//   - stdin    = JSON-encoded ScriptInput
//   - stdout   = captured up to MaxScriptOutputBytes
//   - stderr   = captured up to MaxScriptOutputBytes
//   - timeout  = timeoutSec (or DefaultScriptTimeoutSec when 0),
//     hard-capped by MaxScriptTimeoutSec
//   - Unix sends SIGTERM to the process group, then SIGKILL after
//     killTimeoutSec (or DefaultScriptKillTimeoutSec when 0), hard-capped by
//     MaxScriptKillTimeoutSec; Windows uses its native immediate process kill
//
// Errors:
//   - script escapes the repository -> ("error", non-nil error)
//   - script not found or not executable -> ("error", non-nil error)
//   - subprocess crashed (signal etc.) -> ("error", non-nil error)
//   - caller cancellation -> ("error", context error, Canceled=true)
//   - timeout -> ("error", nil error, TimedOut=true)
//   - exit 0 -> ("pass", nil error)
//   - exit 2 -> ("block", nil error)
//   - any other exit -> ("error", non-nil error)
func RunScript(repoRoot, scriptPath string, args []string, input ScriptInput, timeoutSec, killTimeoutSec int) (ScriptOutcome, error) {
	return RunScriptContext(context.Background(), repoRoot, scriptPath, args, input, timeoutSec, killTimeoutSec)
}
