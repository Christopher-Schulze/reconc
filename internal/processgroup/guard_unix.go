//go:build !windows

package processgroup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// guardScript reads the group it protects and then waits. End of input without
// a release means the owner died, so the whole group ends. The second signal
// reaches a process that was being created during the first one.
const guardScript = `read -r group || exit 0
read -r released || { kill -s KILL -- "-$group" && /bin/sleep 0.1 && kill -s KILL -- "-$group"; }`

// Guard kills a process group when the process that started it dies. The
// kernel closes the owner's pipe on every exit, SIGKILL included.
type Guard struct {
	command *exec.Cmd
	owner   *os.File
}

// StartGuard starts the watcher before the group exists, so Protect only has
// to write one line.
func StartGuard() (*Guard, error) {
	reader, owner, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create process guard pipe: %w", err)
	}
	command := exec.Command("/bin/sh", "-c", guardScript)
	command.Stdin = reader
	command.Env = []string{}
	command.Dir = "/"
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	startErr := command.Start()
	closeErr := reader.Close()
	if startErr != nil {
		return nil, errors.Join(fmt.Errorf("start process guard: %w", startErr), owner.Close())
	}
	guard := &Guard{command: command, owner: owner}
	if closeErr != nil {
		return nil, errors.Join(fmt.Errorf("close process guard input: %w", closeErr), guard.Release())
	}
	return guard, nil
}

// Protect names the group to end with its owner.
func (guard *Guard) Protect(groupID int) error {
	if groupID <= 1 {
		return syscall.EINVAL
	}
	if _, err := guard.owner.WriteString(strconv.Itoa(groupID) + "\n"); err != nil {
		return fmt.Errorf("protect process group: %w", err)
	}
	return nil
}

// Release ends the watcher without touching the group.
func (guard *Guard) Release() error {
	_, writeErr := guard.owner.WriteString("released\nreleased\n")
	if errors.Is(writeErr, syscall.EPIPE) {
		writeErr = nil
	}
	return errors.Join(writeErr, guard.owner.Close(), guard.command.Wait())
}
