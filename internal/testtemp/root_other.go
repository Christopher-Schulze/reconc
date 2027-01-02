//go:build !unix

package testtemp

import "errors"

func claimRoot(_, _ string) (string, func() error, error) {
	return "", nil, errors.New("no short root on this system")
}

func packageName() (string, error) { return "tests", nil }
