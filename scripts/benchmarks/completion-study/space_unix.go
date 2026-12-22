//go:build !windows

package main

import (
	"fmt"
	"syscall"
)

// diskReserve is the free space in GB the study never uses.
const diskReserve = 2

// requireSpace refuses to continue below the reserve of free disk space.
func requireSpace(directory string, gigabytes uint64) error {
	var state syscall.Statfs_t
	if err := syscall.Statfs(directory, &state); err != nil {
		return err
	}
	if free := state.Bavail * uint64(state.Bsize); free < gigabytes<<30 {
		return fmt.Errorf("only %d MB of disk space are free; %d GB must stay free", free>>20, gigabytes)
	}
	return nil
}
