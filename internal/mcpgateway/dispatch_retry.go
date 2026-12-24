package mcpgateway

import (
	"context"
	"errors"
	"fmt"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/actionstate"
)

// markDispatchWithRetry never retries downstream IO. When another call moved
// the state on, an unused, approval-free reservation has its state-bound
// decision confirmed again in the transaction that dispatches it. That
// transaction cannot conflict, so parallel calls never refuse each other.
func (g *Gateway) markDispatchWithRetry(ctx context.Context, call *gatewayCall) (string, error) {
	resample := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return g.resampleCallBoundary(ctx, call.snapshot, call.contract, call.generation, call.repositoryPaths)
	}
	if err := resample(); err != nil {
		return "", err
	}
	if call.reservation == nil {
		return call.stateVersion, nil
	}
	version, err := g.state.MarkDispatched(ctx, call.reservation.Identity, call.stateVersion)
	if err == nil || !errors.Is(err, actionstate.ErrStateVersionChanged) || !approvalFreeDispatch(call) {
		return version, err
	}
	if err := resample(); err != nil {
		return "", err
	}
	return g.state.ConfirmDispatch(ctx, actionstate.ReserveRequest{
		Plan: call.snapshot.Plan, Request: call.preRequest, Context: g.boundContext,
		Authority: g.config.PolicyAuthority, Server: g.server,
	}, func(reserved actionstate.ReserveResult) error {
		return g.confirmDispatchState(ctx, call, reserved)
	})
}

func approvalFreeDispatch(call *gatewayCall) bool {
	return !call.approvalReserved && !call.approvalCommitted &&
		call.evaluation.Approval.Status == action.ApprovalNone &&
		(call.decision.Decision == action.DecisionAllow || call.decision.Decision == action.DecisionWarn)
}

func (g *Gateway) confirmDispatchState(
	ctx context.Context,
	call *gatewayCall,
	reserved actionstate.ReserveResult,
) error {
	if reserved.Reservation == nil || reserved.Reservation.Identity != call.reservation.Identity {
		return fmt.Errorf("dispatch retry lost its exact reservation")
	}
	request := call.preRequest
	request.StateVersion = reserved.Snapshot.StateVersion
	input := call.evaluation
	input.Request, input.Budget = request, reserved.Snapshot
	input.ResampledIdentities = call.snapshot.Evaluator.IdentitySnapshot(input)
	decision, _ := g.evaluate(ctx, call.snapshot.Evaluator, input)
	call.request, call.preRequest, call.evaluation = request, request, input
	call.budget, call.reservation, call.stateVersion = reserved.Snapshot, reserved.Reservation, reserved.Snapshot.StateVersion
	call.decision = decision
	call.ledger.setResult(request)
	if decision.Failure != nil {
		return &action.RequestError{Code: decision.Failure.Code, Message: "dispatch retry evaluation failed closed"}
	}
	if decision.Decision != action.DecisionAllow && decision.Decision != action.DecisionWarn {
		return &action.RequestError{Code: decision.Reason, Message: "dispatch retry is no longer approval-free and permitted"}
	}
	return nil
}
