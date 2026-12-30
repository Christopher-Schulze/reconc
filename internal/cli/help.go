package cli

import (
	stderrors "errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/commandmeta"
	"reconc.dev/reconc/internal/hooks"
)

func isHelpFlag(value string) bool {
	return value == "-h" || value == "--help"
}

// runHelp answers every request for help and reports whether argv was one.
// Arguments after "--" belong to a child command or an escaped value.
func runHelp(argv []string, version string, stdout io.Writer) (bool, error) {
	if argv[0] == "help" || isHelpFlag(argv[0]) {
		target := argv[1:]
		if len(target) == 0 || len(target) == 1 && isHelpFlag(target[0]) {
			printUsage(stdout, version)
			return true, nil
		}
		if len(target) == 1 && target[0] == "--all" {
			printFullUsage(stdout, version)
			return true, nil
		}
		if _, ok := commandmeta.Lookup(target[0]); !ok {
			if !commandmeta.IsHidden(target[0]) {
				return true, dispatch(target[:1], version, stdout, io.Discard)
			}
			if len(target) > 1 {
				return true, unknownHelpTarget(target)
			}
			if target[0] == "compile" {
				refresh, _ := commandmeta.Lookup("refresh")
				refresh.Synopsis = strings.Replace(refresh.Synopsis, "reconc refresh", "reconc compile", 1)
				refresh.Summary = "another name of refresh: " + refresh.Summary
				writeCommandHelp(stdout, refresh)
				return true, nil
			}
			return true, dispatch([]string{target[0], "--help"}, version, stdout, io.Discard)
		}
		return true, printTargetHelp(target, stdout, true)
	}
	for index, argument := range argv {
		if argument == "--" {
			return false, nil
		}
		if isHelpFlag(argument) {
			if _, ok := commandmeta.Lookup(argv[0]); ok {
				return true, printTargetHelp(argv[:index], stdout, false)
			}
			if argv[0] == "compile" {
				return runHelp([]string{"help", "compile"}, version, stdout)
			}
			return false, nil
		}
	}
	return false, nil
}

// printTargetHelp renders the page of the command that target names. A strict
// target consists of command names only; otherwise it is an invocation that
// can carry flags and operands.
func printTargetHelp(target []string, stdout io.Writer, strict bool) error {
	command, path, rest := resolveCommand(target)
	for _, token := range rest {
		if strings.HasPrefix(token, "-") {
			continue
		}
		if strict || len(command.Subcommands) > 0 && len(command.Flags) == 0 {
			return unknownHelpTarget(append(path, token))
		}
	}
	writeCommandHelp(stdout, command)
	return nil
}

// resolveCommand follows target through the catalog as far as its tokens name
// subcommands and returns the matched command, its path and the other tokens.
func resolveCommand(target []string) (commandmeta.Command, []string, []string) {
	command, ok := commandmeta.Lookup(target[0])
	if !ok {
		return commandmeta.Command{}, nil, target
	}
	path := []string{command.Name}
	rest := []string{}
	for index, token := range target[1:] {
		if strings.HasPrefix(token, "-") {
			rest = append(rest, token)
			continue
		}
		child, found := findSubcommand(command.Subcommands, token)
		if !found {
			return command, path, append(rest, target[index+1:]...)
		}
		path = append(path, child.Name)
		command = commandmeta.Command{
			Name: child.Name, Synopsis: child.Synopsis, Summary: child.Summary,
			Flags: child.Flags, Subcommands: child.Subcommands,
		}
	}
	return command, path, rest
}

func findSubcommand(commands []commandmeta.Subcommand, name string) (commandmeta.Subcommand, bool) {
	for _, command := range commands {
		if command.Name == name {
			return command, true
		}
	}
	return commandmeta.Subcommand{}, false
}

func printCommandHelp(stdout io.Writer, name string) {
	command, _ := commandmeta.Lookup(name)
	writeCommandHelp(stdout, command)
}

func writeCommandHelp(stdout io.Writer, command commandmeta.Command) {
	for index, usage := range strings.Split(command.Synopsis, " | reconc ") {
		if index == 0 {
			fmt.Fprintln(stdout, "Usage: "+usage)
			continue
		}
		fmt.Fprintln(stdout, "       reconc "+usage)
	}
	fmt.Fprintln(stdout, command.Summary)
	if command.Details != "" {
		fmt.Fprintln(stdout, "\n"+command.Details)
	}
	if len(command.Flags) > 0 {
		fmt.Fprintln(stdout, "\nOptions:")
		for _, flag := range command.Flags {
			option := flag.Name
			if len(flag.Values) > 0 {
				option += " " + strings.Join(flag.Values, "|")
			} else if flag.Value != "" {
				option += " " + flag.Value
			}
			fmt.Fprintln(stdout, "  "+option)
		}
	}
	heading := "\nSubcommands:"
	for _, child := range command.Subcommands {
		if child.Stability != commandmeta.StabilityStable {
			continue
		}
		if heading != "" {
			fmt.Fprintln(stdout, heading)
			heading = ""
		}
		fmt.Fprintf(stdout, "  %-16s %s\n", child.Name, child.Summary)
	}
}

func unknownHelpTarget(path []string) error {
	return &CLIError{
		ExitCode: 1,
		Message:  fmt.Sprintf("reconc help: unknown target %q; run `reconc help %s`", strings.Join(path, " "), strings.Join(path[:len(path)-1], " ")),
	}
}

// printUsage shows the commands of everyday work only.
func printUsage(w io.Writer, version string) {
	fmt.Fprintf(w, "reconc %s -- Repository Control Compiler\n\nUsage: reconc <command> [repo] [options]\n\n", version)
	for _, command := range commandmeta.Everyday() {
		fmt.Fprintf(w, "  %-8s %s\n", command.Name, command.Answers)
	}
	fmt.Fprintln(w, "\nThe repository defaults to the current one, also from a subdirectory.")
	fmt.Fprintln(w, "One command in detail: reconc help <command>")
	fmt.Fprintln(w, "All commands: reconc help --all")
}

func printFullUsage(w io.Writer, version string) {
	fmt.Fprintf(w, `reconc %s -- Repository Control Compiler

Usage:
  reconc [flags] <subcommand> [args...]

Flags:
  --version, -V    Print version and exit
  --help, -h       Print the everyday commands and exit

Help:
  reconc help [command [subcommand...]]
`, version)
	commands := commandmeta.Public()
	for _, category := range commandmeta.Categories() {
		fmt.Fprintf(w, "\n%s:\n", category.Title)
		for _, command := range commands {
			if command.Category == category.ID {
				fmt.Fprintf(w, "  %-16s %s\n", command.Name, command.Summary)
			}
		}
	}
}

// usageErrorMarks are the phrases of errors that a wrong invocation causes.
var usageErrorMarks = []string{
	"unknown flag", "unknown subcommand", "unexpected argument", "expected at most", "expected exactly", " requires a ", " requires one ", " requires minutes", "accepts at most",
	"pass at most", "mutually exclusive", "only once", "command required", "usage: ", "must be a positive integer",
}

// withNextStep completes the error of a command a person runs: it names the
// closest flag for a typo and one command to continue with.
func withNextStep(argv []string, err error) error {
	var failure *CLIError
	if !stderrors.As(err, &failure) || error(failure) != err || failure.ExitCode != 1 || failure.Message == "" {
		return err
	}
	command, path, _ := resolveCommand(argv)
	if command.Name == "" || strings.Contains(failure.Message, "`reconc ") || strings.Contains(failure.Message, "run reconc ") {
		return err
	}
	message := failure.Message
	switch {
	case containsAny(message, usageErrorMarks...):
		if _, rest, ok := strings.Cut(message, `unknown flag "`); ok {
			flag, _, _ := strings.Cut(rest, `"`)
			if suggestion := commandmeta.SuggestFlag(command.Flags, flag); suggestion != "" {
				message += fmt.Sprintf("; did you mean %q?", suggestion)
			}
		}
		message += "; run `reconc help " + strings.Join(path, " ") + "`"
	case strings.Contains(message, "hook kind: "):
		message = strings.Replace(message, "policy source: ", "", 1)
		unknown, _, _ := strings.Cut(message, " (")
		_, name, _ := strings.Cut(unknown, "hook kind: ")
		if suggestion := commandmeta.SuggestValue(hooks.SupportedKinds(), strings.Trim(name, `"`)); suggestion != "" {
			message = unknown + fmt.Sprintf("; did you mean %q?", suggestion)
		}
		message += "; run `reconc help " + strings.Join(path, " ") + "`"
	case strings.Contains(message, "no policy markers") || strings.Contains(message, "compiler config, or policy fragments found"):
		message += "; run `reconc init` to set up this repository"
	case strings.Contains(message, "rule '") && strings.Contains(message, "not found"):
		message += "; run `reconc tui` to list the rules"
	case strings.Contains(message, "rule validation: "):
		// The message names the file and what is wrong with it.
		message += "; fix it, then run `reconc refresh`"
	case command.Name == "exec" || strings.Contains(message, ": git: ") || strings.Contains(message, "downstream MCP session failed"):
		return err
	case slices.Contains([]string{"hook", "policy", "proof"}, command.Name) && !strings.Contains(message, "lockfile"):
		// The message already names the cause, and doctor cannot add to it.
		return err
	case command.Name != "doctor" && strings.Contains(command.Synopsis, "[repo]") && containsAny(message, "lockfile", "policy", "session", "state"):
		message += "; run `reconc doctor --deep` to find the cause"
	default:
		message += "; run `reconc help " + strings.Join(path, " ") + "`"
	}
	return &CLIError{ExitCode: failure.ExitCode, Message: message}
}

func containsAny(text string, parts ...string) bool {
	return slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(text, part) })
}
