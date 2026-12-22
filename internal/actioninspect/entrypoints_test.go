package actioninspect

import "reconc.dev/reconc/internal/action"

func NewEngine(plan *action.CompiledPlan, key IdentityKey) (*Engine, error) {
	factory, err := NewEngineFactory()
	if err != nil {
		return nil, err
	}
	return factory.NewEngine(plan, key)
}
