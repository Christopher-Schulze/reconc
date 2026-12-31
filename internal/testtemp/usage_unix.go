//go:build unix

package testtemp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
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

// ProcessorTime is what this process and every child it waited for used so far. Unlike
// the clock it does not depend on the other work of the machine.
func ProcessorTime() (time.Duration, error) {
	var used time.Duration
	for _, who := range []int{syscall.RUSAGE_SELF, syscall.RUSAGE_CHILDREN} {
		var usage syscall.Rusage
		if err := syscall.Getrusage(who, &usage); err != nil {
			return 0, fmt.Errorf("read processor time: %w", err)
		}
		used += time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
	}
	return used, nil
}

// recordUsage appends the package and the processor seconds of this process and
// of every child it waited for.
func recordUsage() error {
	if usageFile == "" {
		return nil
	}
	used, err := ProcessorTime()
	if err != nil {
		return err
	}
	directory, err := os.Getwd()
	if err != nil {
		return err
	}
	line := fmt.Sprintf("%.1f\t%s/%s\n", used.Seconds(), filepath.Base(filepath.Dir(directory)), filepath.Base(directory))
	file, err := syscall.Open(usageFile, syscall.O_APPEND|syscall.O_CREAT|syscall.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("record processor time: %w", err)
	}
	_, err = syscall.Write(file, []byte(line))
	return errors.Join(err, syscall.Close(file))
}
