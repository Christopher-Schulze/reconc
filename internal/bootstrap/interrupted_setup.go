package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"reconc.dev/reconc/internal/atomicfile"
)

// startedSetupPath holds the plan of a first setup while it writes. It is gone once the
// setup is complete or rolled back, so one that is there belongs to a setup that was killed.
const startedSetupPath = ".reconc/bootstrap-started.json"

// afterSetupStep runs after each step of a setup that survives its process.
var afterSetupStep = func() {}

// beginSetup records what a first setup is about to create. Later ones have a receipt.
func beginSetup(plan *Plan) error {
	if _, err := os.Lstat(filepath.Join(plan.RepoRoot, filepath.FromSlash(RepositoryReceiptRelativePath))); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	target, err := safeBootstrapTarget(plan.RepoRoot, startedSetupPath)
	if err != nil {
		return err
	}
	body, err := encodePlan(plan)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("record the started setup: %w", err)
	}
	if _, err := atomicfile.WriteIfChanged(target, body, 0o600); err != nil {
		return fmt.Errorf("record the started setup: %w", err)
	}
	afterSetupStep()
	return nil
}

// endSetup removes the record of beginSetup.
func endSetup(root string) error {
	target, err := safeBootstrapTarget(root, startedSetupPath)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the record of the started setup: %w", err)
	}
	removeEmptyParents(root, startedSetupPath)
	return nil
}

// takeBackInterruptedSetup undoes a first setup that was killed, as its own rollback would
// have, and returns its plan, so the next one can go on with the same choices. Only files
// that the plan was to create and that have exactly its content go.
func takeBackInterruptedSetup(root string) (*Plan, error) {
	record := filepath.Join(root, filepath.FromSlash(startedSetupPath))
	if _, err := os.Lstat(record); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(RepositoryReceiptRelativePath))); err == nil {
		// Only the last step was missing.
		return nil, endSetup(root)
	}
	plan, err := LoadPlan(record)
	if err != nil || plan.RepoRoot != root {
		return nil, endSetup(root)
	}
	// The hooks go before the wrapper that they call.
	for _, action := range slices.Backward(wrapperFirst(plan.Actions)) {
		if action.State != ActionCreate {
			continue
		}
		if err := removePlannedFile(root, action.Path, action.DesiredSHA256); err != nil {
			return nil, err
		}
	}
	if plan.CompileRequired {
		if err := removeCompiledLock(root); err != nil {
			return nil, err
		}
	}
	for _, private := range []string{installReceiptPath(plan.PlanDigest), recordedPlanPath(plan)} {
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(private))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("take back the interrupted setup: %w", err)
		}
	}
	return plan, nil
}

func removePlannedFile(root, relative, planned string) error {
	target, err := safeBootstrapTarget(root, relative)
	if err != nil {
		return err
	}
	digest, err := fileSHA256(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("take back the interrupted setup: %w", err)
	}
	if digest != planned {
		return nil
	}
	if err := os.Remove(target); err != nil {
		return fmt.Errorf("take back the interrupted setup: %w", err)
	}
	removeEmptyParents(root, relative)
	return nil
}
