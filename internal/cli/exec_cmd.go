package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

// missingSeparator repeats an invocation with the -- it lacks before the
// command, which starts at the first word or after the repository.
func missingSeparator(args []string, first int) string {
	command := first
	if info, err := os.Stat(args[first]); err == nil && info.IsDir() && (args[first] == "." || strings.ContainsRune(args[first], filepath.Separator)) {
		command++
	}
	if command == len(args) {
		return "command required after --"
	}
	words := slices.Concat([]string{"reconc", "exec"}, args[:command], []string{"--"}, args[command:])
	return "put the command after --: `" + renderDirectCommand(words) + "`"
}

func runExec(args []string, stdout, stderr io.Writer) error {
	repo := repositoryRoot(".")
	repoSet := false
	staged := false
	shell := false
	separator := -1
	for index, arg := range args {
		if arg == "--" {
			separator = index
			break
		}
		switch arg {
		case "--staged":
			staged = true
		case "--shell":
			shell = true
		default:
			if strings.HasPrefix(arg, "-") {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc exec: unknown flag %q", arg)}
			}
			if !slices.Contains(args, "--") {
				return &CLIError{ExitCode: 1, Message: "reconc exec: " + missingSeparator(args, index)}
			}
			if repoSet {
				return &CLIError{ExitCode: 1, Message: "reconc exec: pass at most one repo before --"}
			}
			repo = repositoryRoot(arg)
			repoSet = true
		}
	}
	if separator < 0 || separator == len(args)-1 {
		return &CLIError{ExitCode: 1, Message: "reconc exec: command required after --"}
	}
	commandArgs := args[separator+1:]
	if shell && len(commandArgs) != 1 {
		return &CLIError{ExitCode: 1, Message: "reconc exec: --shell requires one literal command argument after --"}
	}

	discovery, err := ingest.DiscoverPolicyRepo(repo)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc exec: " + err.Error()}
	}
	if !discovery.Discovered {
		return &CLIError{ExitCode: 1, Message: "reconc exec: no policy markers found; run `reconc init`"}
	}

	executionMode := "direct"
	commandText := ""
	var command *exec.Cmd
	if shell {
		commandText = strings.TrimSpace(commandArgs[0])
		if commandText == "" {
			return &CLIError{ExitCode: 1, Message: "reconc exec: shell command must be non-empty"}
		}
		executionMode = "shell"
		command = shellCommand(commandText)
	} else {
		commandText = renderDirectCommand(commandArgs)
		command = exec.Command(commandArgs[0], commandArgs[1:]...)
	}

	var snapshot commandproof.Snapshot
	if staged {
		snapshot, err = commandproof.CaptureStagedClean(discovery.RepoRoot)
		if err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc exec: staged precondition: " + err.Error() + ". A run without --staged counts for the commit too, unless a rule asks about such a file"}
		}
	}
	command.Dir = discovery.RepoRoot
	command.Stdin = os.Stdin
	command.Stdout = childOutput(stdout)
	command.Stderr = childOutput(stderr)
	var binding agentsession.CommandExecution
	if staged {
		binding, err = agentsession.CaptureStagedCommandExecution(discovery.RepoRoot, snapshot.Head)
	} else {
		binding, err = agentsession.CaptureCommandExecution(discovery.RepoRoot)
	}
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc exec: record active-session evidence: capture start binding: " + err.Error()}
	}
	startedAt := time.Now().UTC()
	runErr := runForeground(command)
	completedAt := time.Now().UTC()
	exitCode := commandExitCode(runErr)
	outcome := "success"
	if runErr != nil {
		outcome = "failure"
	}
	var postconditionErr error
	if runErr == nil && staged {
		postconditionErr = commandproof.VerifyStagedClean(snapshot)
		if postconditionErr != nil {
			outcome = "failure"
		}
	}
	if recordErr := agentsession.RecordCommandOutcome(binding, commandText, outcome, exitCode); recordErr != nil {
		message := fmt.Sprintf("reconc exec: record active-session evidence: %v", recordErr)
		if runErr != nil {
			message += fmt.Sprintf("; command also failed with exit code %d", exitCode)
		}
		if postconditionErr != nil {
			message += "; staged postcondition also failed: " + postconditionErr.Error()
		}
		return &CLIError{ExitCode: 1, Message: message}
	}
	if startErr := (*exec.Error)(nil); errors.As(runErr, &startErr) {
		return &CLIError{ExitCode: exitCode, Message: fmt.Sprintf("reconc exec: cannot start %s: %v; install it or correct the name", startErr.Name, startErr.Err)}
	}
	if runErr != nil {
		return &CLIError{ExitCode: exitCode, Message: fmt.Sprintf("reconc exec: command failed with exit code %d; the failure is recorded, fix the cause and run it again", exitCode)}
	}
	if postconditionErr != nil {
		return &CLIError{ExitCode: 1, Message: "reconc exec: staged postcondition: " + postconditionErr.Error()}
	}
	if staged {
		proof, err := commandproof.StoreSuccess(snapshot, commandText, executionMode, startedAt, completedAt)
		if err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc exec: store command proof: " + err.Error()}
		}
		fmt.Fprintf(stderr, "reconc exec: verified staged index %s with proof %s\n", proof.IndexTree[:12], proof.Digest[:12])
	} else if writerIsTerminal(stderr) {
		fmt.Fprintln(stderr, "reconc exec: recorded; run `reconc done`")
	}
	return nil
}

// childOutput hands the command the stream of this process itself. A pipe in
// between would take its terminal away, and the wait for its end would last as
// long as any background process that the command leaves behind.
func childOutput(output io.Writer) io.Writer {
	if file := wrappedFile(output); file != nil {
		return file
	}
	return output
}

// runForeground runs the command and stays until it ends, so that a signal
// neither orphans the command nor loses its result.
func runForeground(command *exec.Cmd) error {
	signals := make(chan os.Signal, 4)
	for _, name := range execSignals {
		// Under nohup the command inherits the ignored signal.
		if !signal.Ignored(name) {
			signal.Notify(signals, name)
		}
	}
	defer signal.Stop(signals)
	if err := command.Start(); err != nil {
		return err
	}
	ended := make(chan struct{})
	defer close(ended)
	// A terminal sends an interrupt to the command as well. Many test runners
	// take a second one as the order to stop at once.
	terminal := inputIsTerminal(os.Stdin)
	go func() {
		for {
			select {
			case received := <-signals:
				if received != os.Interrupt || !terminal {
					_ = command.Process.Signal(received)
				}
			case <-ended:
				return
			}
		}
	}()
	return command.Wait()
}

func commandExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return 1
	}
	if exitErr.ProcessState == nil {
		return 1
	}
	if exitCode := exitErr.ExitCode(); exitCode >= 0 {
		return exitCode
	}
	if exitCode, ok := signaledCommandExitCode(exitErr.ProcessState); ok {
		return exitCode
	}
	return 1
}

func renderDirectCommand(args []string) string {
	quoted := make([]string, len(args))
	for index, arg := range args {
		quoted[index] = quoteCommandArgument(arg)
	}
	return strings.Join(quoted, " ")
}

func quoteCommandArgument(argument string) string {
	if argument != "" && strings.IndexFunc(argument, func(char rune) bool {
		return !(unicode.IsLetter(char) || unicode.IsDigit(char) || strings.ContainsRune("_@%+=:,./-", char))
	}) < 0 {
		return argument
	}
	return "'" + strings.ReplaceAll(argument, "'", "'\"'\"'") + "'"
}
