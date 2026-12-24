package bootstrap

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"reconc.dev/reconc/internal/testtemp"
)

// TestMain gives the tests a home of their own, puts one executable reconc on
// PATH, as the user CLI that apply installs provides, and points the user-global
// Kimi Code home at an empty directory so a developer's own Kimi Code hooks
// never appear as a detected platform. Verification treats a wrapper that resolves no runnable binary as
// degraded; tests of a missing CLI replace PATH themselves.
func TestMain(testingMain *testing.M) {
	os.Exit(testtemp.MainWithSetup(testingMain, func() (func() error, error) {
		removeHome, err := testtemp.PrivateHome()
		if err != nil {
			return removeHome, err
		}
		removeStage, err := stageReconcOnPath()
		if removeStage == nil {
			return removeHome, err
		}
		return func() error { return errors.Join(removeStage(), removeHome()) }, err
	}))
}

// stageReconcOnPath writes the executable reconc into a fresh directory and
// prepends it to PATH; the returned cleanup removes that directory.
func stageReconcOnPath() (cleanup func() error, err error) {
	directory, err := os.MkdirTemp("", "reconc-bootstrap-test-*")
	if err != nil {
		return nil, err
	}
	cleanup = func() error { return os.RemoveAll(directory) }
	name := "reconc"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(directory, name), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		return cleanup, err
	}
	if err := os.Setenv("KIMI_CODE_HOME", filepath.Join(directory, "kimi-code")); err != nil {
		return cleanup, err
	}
	if err := os.Setenv("CODEX_HOME", filepath.Join(directory, "codex")); err != nil {
		return cleanup, err
	}
	return cleanup, os.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
}
