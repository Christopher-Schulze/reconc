package agentsession

import (
	"os"
	"testing"

	"reconc.dev/reconc/internal/testtemp"
)

// TestMain gives the tests a home of their own, because sessions keep their
// state there, and keeps every temporary test path short; see package testtemp.
func TestMain(testingMain *testing.M) {
	os.Exit(testtemp.MainWithPrivateHome(testingMain))
}
