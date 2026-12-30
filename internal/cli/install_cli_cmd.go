package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	reconbootstrap "reconc.dev/reconc/internal/bootstrap"
	"reconc.dev/reconc/internal/usercli"
)

func runInstallCLI(args []string, version string, stdout io.Writer) error {
	installDir := ""
	skillDir := ""
	noSkill := false
	skillOnly := false
	jsonOut := false
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "--install-dir":
			value, ok := nextArgValue(args, &index, "--install-dir", argValueNoLeadingDash)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc install-cli: --install-dir requires a path"}
			}
			if installDir != "" {
				return &CLIError{ExitCode: 1, Message: "reconc install-cli: --install-dir may be specified only once"}
			}
			installDir = value
		case "--json":
			jsonOut = true
		case "--no-skill":
			noSkill = true
		case "--skill-only":
			skillOnly = true
		case "--skill-dir":
			value, ok := nextArgValue(args, &index, "--skill-dir", argValueNoLeadingDash)
			if !ok || skillDir != "" {
				return &CLIError{ExitCode: 1, Message: "reconc install-cli: --skill-dir requires one path"}
			}
			skillDir = value
		default:
			return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc install-cli: unknown argument %q", args[index])}
		}
	}
	if noSkill && (skillOnly || skillDir != "") {
		return &CLIError{ExitCode: 1, Message: "reconc install-cli: --no-skill conflicts with --skill-only or --skill-dir"}
	}
	options, err := installCLIOptions(version)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc install-cli: " + err.Error()}
	}
	options.SkillMode = usercli.SkillInstall
	if noSkill {
		options.SkillMode = usercli.SkillSkip
	} else if skillOnly {
		options.SkillMode = usercli.SkillOnly
	}
	options.SkillDir = skillDir
	report, err := usercli.InstallCurrentWithReceipt(installDir, options)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc install-cli: " + err.Error()}
	}
	if jsonOut {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc install-cli: json encode: " + err.Error()}
		}
	} else {
		action := "unchanged"
		if report.Changed {
			action = "installed"
		}
		fmt.Fprintf(stdout, "User CLI: %s (%s)\n", report.Status.TargetPath, action)
		fmt.Fprintf(stdout, "PATH command: %s\n", displayUserCLIPath(report.Status))
		if report.Skill != nil {
			fmt.Fprintf(stdout, "Portable skill: %s (%s)\n", report.Skill.Path, report.Skill.Discovery)
			if link := report.Skill.ClaudeLink; link != nil {
				fmt.Fprintf(stdout, "Claude Code skill: %s (%s; %s)\n", link.Path, link.State, link.Detail)
			}
		} else if report.SkillKept != "" {
			fmt.Fprintf(stdout, "Portable skill: not installed; %s\n", report.SkillKept)
		}
		fmt.Fprintf(stdout, "Next: %s\n", report.Status.NextAction)
	}
	if report.Receipt == nil {
		// Another command of the same name comes first on PATH.
		return &CLIError{ExitCode: 1, Message: ""}
	}
	return nil
}

func ensureCurrentUserCLI(command string, version string) (userCLIState, error) {
	diagnostic, err := usercli.DiagnoseGlobal(version)
	if err != nil {
		return userCLIState{}, userCLICommandError(command, "diagnose user CLI: "+err.Error())
	}
	if diagnostic.BinaryStatus() == usercli.DiagnosticHealthy {
		return userCLIState{Detail: "the running build is installed and directly callable as reconc"}, nil
	}
	if callableReceiptOwnedCLI(diagnostic) {
		return keptUserCLI(diagnostic), nil
	}
	status, err := usercli.InspectCurrent("")
	if err != nil {
		return userCLIState{}, userCLICommandError(command, "inspect user CLI: "+err.Error())
	}
	if diagnostic.ReceiptValid && status.Current && !status.PathVisible {
		return userCLIState{}, userCLICommandError(command, status.TargetPath+" is installed, but a shell does not find it as `reconc`. "+status.NextAction)
	}
	if reason := directInstallReplacementRefusal(diagnostic); reason != "" {
		return userCLIState{}, userCLICommandError(command, reason)
	}
	if !status.Current && diagnostic.ResolvedPath != nil {
		if !sameBinary(*diagnostic.ResolvedPath, status.SourcePath) {
			return keptUserCLI(diagnostic), nil
		}
		if status.Installed {
			return userCLIState{Detail: "the running build is directly callable as reconc; " + status.TargetPath + " is another one and stays unchanged"}, nil
		}
		if found, wins := commandOnPATH(filepath.Dir(status.TargetPath)); !wins {
			return userCLIState{Detail: "the running build is directly callable as " + found}, nil
		}
	}
	if !status.Current && status.Installed {
		return userCLIState{}, userCLICommandError(command, status.TargetPath+" is another Reconc build that PATH does not resolve; it is unchanged. "+
			"Put its directory on PATH, or replace it with `"+installRunningBuild(status.SourcePath)+"`, then retry")
	}
	report, err := usercli.InstallCurrentWithReceipt("", usercli.InstallOptions{Version: version, SkillMode: usercli.SkillSkip})
	if err != nil {
		return userCLIState{}, userCLICommandError(command, "install user CLI: "+err.Error())
	}
	if report.Status.Ready {
		detail := "the running build is installed and directly callable as reconc"
		if report.Changed {
			return userCLIState{Detail: detail, Notice: "Installed this build as `reconc` in " + filepath.Dir(report.Status.TargetPath) + "."}, nil
		}
		return userCLIState{Detail: detail}, nil
	}
	return userCLIState{}, userCLICommandError(command, "the running Reconc build was installed but is not directly callable from PATH; "+report.Status.NextAction)
}

// commandOnPATH returns the `reconc` that a shell finds, and whether one in the given
// directory would come before it.
func commandOnPATH(directory string) (found string, wins bool) {
	found, err := exec.LookPath("reconc")
	if err != nil {
		return "", true
	}
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		switch filepath.Clean(entry) {
		case directory:
			return found, true
		case filepath.Dir(found):
			return found, false
		}
	}
	return found, false
}

// sameBinary reports whether two paths lead to one file.
func sameBinary(first, second string) bool {
	one, oneErr := os.Stat(first)
	other, otherErr := os.Stat(second)
	return oneErr == nil && otherErr == nil && os.SameFile(one, other)
}

// userCLIState describes the global CLI that a command found or installed.
type userCLIState struct {
	// Detail is the check detail. Notice is a line for the user, empty when
	// the running build already was the installed one.
	Detail, Notice string
}

// keptUserCLI describes an installed build that stays although it is not the
// running one. Hooks start the installed build.
func keptUserCLI(diagnostic *usercli.GlobalDiagnostic) userCLIState {
	detail := "`reconc` stays " + *diagnostic.ResolvedPath + ", which is not the running build"
	return userCLIState{Detail: detail, Notice: detail + ". Hooks use it. To install the running build instead: " + installRunningBuild(diagnostic.RunningPath)}
}

func installRunningBuild(source string) string {
	return "'" + strings.ReplaceAll(source, "'", `'\''`) + "' install-cli"
}

// callableReceiptOwnedCLI reports an intact receipt-owned global CLI that PATH
// resolves and that is merely a different build than the running one. Init and
// bootstrap need a callable CLI, not this build, so they must not silently
// replace (or downgrade) it and rewrite its receipt; `reconc update` and
// `reconc install-cli` remain the explicit ways to change it.
func callableReceiptOwnedCLI(diagnostic *usercli.GlobalDiagnostic) bool {
	if diagnostic == nil || diagnostic.BinaryStatus() != usercli.DiagnosticStale || !diagnostic.ReceiptValid || !diagnostic.ChecksumIdentity {
		return false
	}
	if diagnostic.BinaryPath == nil || diagnostic.ResolvedPath == nil {
		return false
	}
	return filepath.Clean(*diagnostic.BinaryPath) == filepath.Clean(*diagnostic.ResolvedPath)
}

// directInstallReplacementRefusal explains why a valid direct release install
// is not replaced implicitly: installing the running build would rewrite its
// receipt owner as source. Only explicit update or install-cli changes it.
func directInstallReplacementRefusal(diagnostic *usercli.GlobalDiagnostic) string {
	if diagnostic == nil || !diagnostic.ReceiptValid || diagnostic.Owner == nil || *diagnostic.Owner != usercli.ManagerDirect {
		return ""
	}
	return "the global Reconc CLI is a direct release install (" + string(diagnostic.Status) + "); replacing it with the running build would rewrite its owner. Run `reconc update` or rerun the release installer, or `reconc doctor --global` for the cause, then retry"
}

func userCLICommandError(command, message string) error {
	if command == "init" {
		return initCLIError(message)
	}
	return bootstrapCLIError(command, message)
}

func installCLIOptions(version string) (usercli.InstallOptions, error) {
	options := usercli.InstallOptions{Version: strings.TrimSpace(version)}
	manager := usercli.Manager(strings.TrimSpace(os.Getenv("RECONC_INSTALL_MANAGER")))
	if manager == "" || manager == usercli.ManagerSource {
		options.Manager = manager
		return options, nil
	}
	if manager != usercli.ManagerDirect {
		return usercli.InstallOptions{}, fmt.Errorf("RECONC_INSTALL_MANAGER may be only direct or source")
	}
	options.Manager = manager
	options.Channel = usercli.Channel(strings.TrimSpace(os.Getenv("RECONC_INSTALL_CHANNEL")))
	if options.Channel == "" {
		options.Channel = usercli.ChannelExact
	}
	switch options.Channel {
	case usercli.ChannelStable, usercli.ChannelExact:
	default:
		return usercli.InstallOptions{}, fmt.Errorf("invalid direct installation channel %q", options.Channel)
	}
	options.ArtifactName = strings.TrimSpace(os.Getenv("RECONC_INSTALL_ARTIFACT"))
	options.ReleaseTag = strings.TrimSpace(os.Getenv("RECONC_INSTALL_RELEASE_TAG"))
	return options, nil
}

func appendUserCLIVerification(verification *reconbootstrap.Verification) error {
	status, err := usercli.InspectCurrent("")
	if err != nil {
		return err
	}
	checkStatus := "PASS"
	if !status.Ready {
		checkStatus = "FAIL"
		verification.Valid = false
		verification.NextAction = status.NextAction
	}
	verification.Checks = append(verification.Checks, reconbootstrap.Check{
		Name: "user-cli", Status: checkStatus,
		Detail: displayUserCLIPath(status) + "; " + status.NextAction,
	})
	sort.SliceStable(verification.Checks, func(i, j int) bool {
		return verification.Checks[i].Name < verification.Checks[j].Name
	})
	return nil
}

func displayUserCLIPath(status *usercli.Status) string {
	if status == nil || strings.TrimSpace(status.ResolvedPath) == "" {
		return "not resolvable as `reconc`"
	}
	return "resolves to " + status.ResolvedPath
}
