//go:build !unix

package testtemp

import (
	"errors"
	"time"
)

// ProcessorTime is not known here.
func ProcessorTime() (time.Duration, error) {
	return 0, errors.ErrUnsupported
}

func recordUsage() error { return nil }
