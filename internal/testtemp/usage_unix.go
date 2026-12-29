//go:build unix

package testtemp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// usageEnv names a file that collects the processor time of each test process.
// It is read and written with system calls, because go test would take both for
// inputs of the tests and forget every cached result.
const usageEnv = "RECONC_TEST_USAGE"

// usageFile is read once and then hidden from the tests, whose programs would look
// at every path in their environment.
var usageFile = func() string {
	path, _ := syscall.Getenv(usageEnv)
	_ = syscall.Unsetenv(usageEnv)
	return path
}()

// recordUsage appends the package and the processor seconds of this process and
// of every child it waited for.
func recordUsage() error {
	if usageFile == "" {
		return nil
	}
	seconds := 0.0
	for _, who := range []int{syscall.RUSAGE_SELF, syscall.RUSAGE_CHILDREN} {
		var usage syscall.Rusage
		if err := syscall.Getrusage(who, &usage); err != nil {
			return fmt.Errorf("read processor time: %w", err)
		}
		seconds += float64(usage.Utime.Nano()+usage.Stime.Nano()) / 1e9
	}
	directory, err := os.Getwd()
	if err != nil {
		return err
	}
	line := fmt.Sprintf("%.1f\t%s/%s\n", seconds, filepath.Base(filepath.Dir(directory)), filepath.Base(directory))
	file, err := syscall.Open(usageFile, syscall.O_APPEND|syscall.O_CREAT|syscall.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("record processor time: %w", err)
	}
	_, err = syscall.Write(file, []byte(line))
	return errors.Join(err, syscall.Close(file))
}
