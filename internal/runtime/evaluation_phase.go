package runtime

import (
	"context"

	"reconc.dev/reconc/internal/policy"
)

type evaluationPhase uint8

const (
	evaluationComplete evaluationPhase = iota
	evaluationPreCommand
	evaluationPreWrite
)

// CheckRepoPolicyForPreWrite evaluates indexed write prevention, including
// composite deny_write checks, without demanding future completion evidence.
func (e *Evaluator) CheckRepoPolicyForPreWrite(startPath string, inputs ExecutionInputs) (*CheckReport, error) {
	return e.CheckRepoPolicyForPreWriteContext(context.Background(), startPath, inputs)
}

// CheckRepoPolicyForPreWriteContext evaluates write prevention under the caller lifecycle.
func (e *Evaluator) CheckRepoPolicyForPreWriteContext(ctx context.Context, startPath string, inputs ExecutionInputs) (*CheckReport, error) {
	return e.checkRepoPolicy(ctx, startPath, inputs, nil, evaluationPreWrite)
}

func runtimeRulePreventsWrite(rule *policy.Rule) bool {
	if rule.Kind == policy.KindDenyWrite || rule.Kind == policy.KindRequireRead {
		return true
	}
	if !rule.Kind.IsComposite() {
		return false
	}
	for _, check := range rule.Checks {
		if check.Kind == policy.KindDenyWrite {
			return true
		}
	}
	return false
}

type readsOnDemandKey struct{}

// WithReadsOnDemand returns a context whose pre-command and pre-write
// evaluations inspect recorded reads only when a rule needs them for this
// call. A long session otherwise inspects every path it ever read before each
// tool call. A rule that cannot refuse the call is not judged for the sake of
// those reads; the decision then stays unclassified, as after a warning.
func WithReadsOnDemand(ctx context.Context) context.Context {
	return context.WithValue(ctx, readsOnDemandKey{}, true)
}

func readsOnDemand(ctx context.Context, phase evaluationPhase) bool {
	enabled, _ := ctx.Value(readsOnDemandKey{}).(bool)
	return enabled && phase != evaluationComplete
}

// readConsumers decides whether the rules of indexes need the recorded reads
// to judge writes. When they do not, unjudged names the triggered rules that
// would need them but cannot refuse.
func (plan *runtimePlan) readConsumers(indexes []int, writes []string) (needed bool, unjudged map[int]struct{}) {
	for _, index := range indexes {
		rule := &plan.rules[index]
		if len(rule.ScopePaths) > 0 || (rule.Kind != policy.KindRequireRead && ruleConsumesReads(rule)) {
			return true, nil
		}
		if rule.Kind != policy.KindRequireRead {
			continue
		}
		triggered, err := matchingPathsWithMatchers(plan.pathMatchers, writes, rule.Paths)
		if err != nil {
			return true, nil
		}
		if len(triggered) == 0 {
			continue
		}
		mode := rule.Mode
		if mode == "" {
			mode = plan.defaultMode
		}
		if mode.IsBlocking() {
			return true, nil
		}
		if unjudged == nil {
			unjudged = make(map[int]struct{})
		}
		unjudged[index] = struct{}{}
	}
	return false, unjudged
}

// ruleConsumesReads reports whether recorded reads can change the outcome of
// rule apart from its scope. A kind it does not know consumes them.
func ruleConsumesReads(rule *policy.Rule) bool {
	if !rule.Kind.IsComposite() {
		return kindConsumesReads(rule.Kind)
	}
	for _, check := range rule.Checks {
		if kindConsumesReads(check.Kind) {
			return true
		}
	}
	return false
}

func kindConsumesReads(kind policy.Kind) bool {
	switch kind {
	case policy.KindDenyWrite, policy.KindForbidCommand, policy.KindRequireCommand, policy.KindRequireCommandSuccess,
		policy.KindCoupleChange, policy.KindRequireClaim, policy.KindRequireFreshFile, policy.KindRequireEvidence,
		policy.KindRequireAssurance:
		return false
	default:
		return true
	}
}
