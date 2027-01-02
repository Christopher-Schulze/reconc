package repositoryignore

import (
	"os"
	"testing"

	"reconc.dev/reconc/internal/testtemp"
)

func TestMain(testingMain *testing.M) {
	os.Exit(testtemp.Main(testingMain))
}
