//go:build !windows

package processgroup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
)

// guardScript keeps the groups that run at the moment. End of input means that
// the owner died, so all of them end. The second signal reaches a process that
// was being created during the first one.
const guardScript = `groups=
while read -r sign group; do
	case $sign in
	+) groups="$groups $group " ;;
	-) case $groups in *" $group "*) groups="${groups%%" $group "*}${groups#*" $group "}" ;; esac ;;
	esac
done
end() { for group in $groups; do kill -s KILL -- "-$group" 2>/dev/null || :; done; }
[ -z "$groups" ] || { end; /bin/sleep 0.1; end; }`

// SmallShell starts in less than half the time of /bin/sh on macOS, which is
// another program that first looks for the shell to start.
var SmallShell = sync.OnceValue(func() string {
	const dash = "/bin/dash"
	if info, err := os.Stat(dash); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
		return dash
	}
	return shellPath
})

// guard kills the running process groups when the process that started them
// dies. The kernel closes the owner's pipe on every exit, SIGKILL included.
// One watcher serves all commands, because its start costs more than many of
// them.
type guard struct {
	mutex   sync.Mutex
	command *exec.Cmd
	owner   *os.File
}

var watcher guard

// start returns the pipe of a living watcher.
func (guard *guard) start() (*os.File, error) {
	guard.mutex.Lock()
	defer guard.mutex.Unlock()
	if guard.owner != nil {
		// An empty line only asks whether somebody still reads.
		if _, err := guard.owner.WriteString("\n"); err == nil {
			return guard.owner, nil
		}
		_ = guard.owner.Close()
		_ = guard.command.Wait()
		guard.owner, guard.command = nil, nil
	}
	reader, owner, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create process guard pipe: %w", err)
	}
	command := exec.Command(SmallShell(), "-c", guardScript)
	command.Stdin = reader
	command.Env = []string{}
	command.Dir = "/"
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	startErr := command.Start()
	closeErr := reader.Close()
	if startErr != nil {
		return nil, errors.Join(fmt.Errorf("start process guard: %w", startErr), closeErr, owner.Close())
	}
	guard.owner, guard.command = owner, command
	return owner, nil
}

// protectGroup names a group that ends with its owner.
func protectGroup(owner *os.File, group int) error {
	if group <= 1 {
		return syscall.EINVAL
	}
	if _, err := owner.WriteString("+ " + strconv.Itoa(group) + "\n"); err != nil {
		return fmt.Errorf("protect process group: %w", err)
	}
	return nil
}

// forgetGroup leaves a finished group alone, with what it may have started.
func forgetGroup(owner *os.File, group int) error {
	_, err := owner.WriteString("- " + strconv.Itoa(group) + "\n")
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}
