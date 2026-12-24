package policyproof_test

import (
	"strings"
	"sync"
	"testing"

	"reconc.dev/reconc/internal/policyproof"
)

// Several agents of one repository evaluate at the same time.
func TestConcurrentDecisionsAllSucceed(t *testing.T) {
	t.Setenv("RECONC_HOME", t.TempDir())
	repo := t.TempDir()
	var wait sync.WaitGroup
	for _, digit := range []string{"a", "b", "c", "d", "e", "f"} {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for index := range 15 {
				report := blockingReport(repo)
				if index%3 == 2 {
					report = passingReport(repo)
				}
				if err := policyproof.Store(repo, "check", strings.Repeat(digit, 64), report); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wait.Wait()
	if _, _, err := policyproof.LoadLatest(repo); err != nil {
		t.Fatal(err)
	}
}
