//go:build linux

package challengerun

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// cloneDirectory reports that Linux shares blocks only file by file.
func cloneDirectory(string, string) error { return errors.ErrUnsupported }

func cloneFile(source, target string) (resultErr error) {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, input.Close()) }()
	output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(unix.IoctlFileClone(int(output.Fd()), int(input.Fd())), output.Close())
}
