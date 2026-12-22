//go:build !darwin && !linux

package challengerun

import "errors"

func cloneDirectory(string, string) error { return errors.ErrUnsupported }

func cloneFile(string, string) error { return errors.ErrUnsupported }
