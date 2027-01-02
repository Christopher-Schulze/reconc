package testtemp

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

var (
	directoriesLock sync.Mutex
	directories     = map[string]int{}
)

// Dir is t.TempDir with the same path in every run, for tests that compile something in it.
func Dir(t testing.TB) string {
	t.Helper()
	sum := sha256.Sum256([]byte(t.Name()))
	name := "d" + hex.EncodeToString(sum[:6])
	directoriesLock.Lock()
	directories[name]++
	number := directories[name]
	directoriesLock.Unlock()
	directory := filepath.Join(os.TempDir(), fmt.Sprintf("%s-%d", name, number))
	if err := os.Mkdir(directory, 0o700); err != nil {
		if !os.IsExist(err) {
			t.Fatal(err)
		}
		// Without a root of its own this process shares the directory with others.
		return t.TempDir()
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Errorf("remove the directory of the test: %v", err)
		}
	})
	return directory
}
