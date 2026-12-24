package policyauthor

import (
	"os"
	"testing"

	"reconc.dev/reconc/internal/testtemp"
)

// TestMain gives the tests a home of their own, because repository locks lie there.
func TestMain(testingMain *testing.M) {
	os.Exit(testtemp.MainWithPrivateHome(testingMain))
}
