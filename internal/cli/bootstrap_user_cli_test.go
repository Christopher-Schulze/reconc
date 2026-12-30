package cli

import (
	"bytes"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/usercli"
)

// Init and bootstrap need a callable CLI, not the running build: they must not
// replace or downgrade an intact receipt-owned install of another version.
func TestEnsureCurrentUserCLIKeepsAnIntactReceiptOwnedInstall(t *testing.T) {
	installDir := t.TempDir()
	t.Setenv("RECONC_INSTALL_DIR", installDir)
	t.Setenv("RECONC_HOME", t.TempDir())
	t.Setenv("PATH", installDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := usercli.InstallCurrentWithReceipt("", usercli.InstallOptions{Version: "9.9.9-installed", SkillMode: usercli.SkillSkip}); err != nil {
		t.Fatal(err)
	}
	diagnostic, err := usercli.DiagnoseGlobal("1.0.0-running")
	if err != nil || diagnostic.ReceiptPath == nil {
		t.Fatalf("diagnose: %+v %v", diagnostic, err)
	}
	if diagnostic.Status != usercli.DiagnosticStale {
		t.Fatalf("fixture is not a stale-by-version install: %s", diagnostic.Status)
	}
	before, err := os.ReadFile(*diagnostic.ReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ensureCurrentUserCLI("apply", "1.0.0-running"); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	after, err := os.ReadFile(*diagnostic.ReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("bootstrap rewrote the receipt of an intact install:\nbefore %s\nafter  %s", before, after)
	}
}

// RECONC_HOME moves the receipt, not the binary. An existing binary without a
// visible receipt is still somebody's installation.
func TestInitKeepsAnInstalledCLIWhoseReceiptItCannotSee(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the installed stand-in is a POSIX script")
	}
	for _, test := range []struct {
		name    string
		onPATH  bool
		refused bool
	}{
		{name: "callable", onPATH: true},
		{name: "not on PATH", refused: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			installDir, repo := t.TempDir(), t.TempDir()
			target := filepath.Join(installDir, "reconc")
			other := []byte("#!/bin/sh\nexit 0\n")
			if err := os.WriteFile(target, other, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("RECONC_INSTALL_DIR", installDir)
			t.Setenv("RECONC_HOME", t.TempDir())
			path := t.TempDir()
			if test.onPATH {
				path = installDir + string(os.PathListSeparator) + os.Getenv("PATH")
			}
			t.Setenv("PATH", path)
			var stdout, stderr bytes.Buffer
			err := Run([]string{"init", repo, "--no-hooks"}, "test", &stdout, &stderr)
			if after, readErr := os.ReadFile(target); readErr != nil || !bytes.Equal(after, other) {
				t.Fatalf("init replaced the installed CLI: %v", readErr)
			}
			output := stdout.String() + stderr.String()
			if err != nil {
				output += err.Error()
			}
			if (err != nil) != test.refused || !strings.Contains(output, target) || !strings.Contains(output, "install-cli") {
				t.Fatalf("init: err %v, output:\n%s", err, output)
			}
		})
	}
}

// The running build can be callable already, for example from a build directory
// on PATH. Nothing else is installed, so init installs it as usual.
func TestInitInstallsARunningBuildThatPATHAlreadyFinds(t *testing.T) {
	running, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	installDir, linkDir := t.TempDir(), t.TempDir()
	if err := os.Symlink(running, filepath.Join(linkDir, "reconc")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	t.Setenv("RECONC_INSTALL_DIR", installDir)
	t.Setenv("RECONC_HOME", t.TempDir())
	t.Setenv("PATH", installDir+string(os.PathListSeparator)+linkDir)
	state, err := ensureCurrentUserCLI("init", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "reconc")); err != nil || !strings.Contains(state.Notice, "Installed this build") {
		t.Fatalf("state %+v, installed: %v", state, err)
	}
}

// `go install` and a package put the command elsewhere. A shell finds it there, so a
// second copy that PATH does not reach would help nobody.
func TestInitAcceptsTheRunningBuildFromAnotherDirectory(t *testing.T) {
	running, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	installDir, linkDir := t.TempDir(), t.TempDir()
	if err := os.Symlink(running, filepath.Join(linkDir, "reconc")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	t.Setenv("RECONC_INSTALL_DIR", installDir)
	t.Setenv("RECONC_HOME", t.TempDir())
	for _, path := range []string{linkDir, linkDir + string(os.PathListSeparator) + installDir} {
		t.Setenv("PATH", path)
		state, err := ensureCurrentUserCLI("init", "test")
		if err != nil || state.Notice != "" || !strings.Contains(state.Detail, linkDir) {
			t.Fatalf("PATH %s: state %+v, %v", path, state, err)
		}
		if entries, err := os.ReadDir(installDir); err != nil || len(entries) != 0 {
			t.Fatalf("PATH %s: installed %v, %v", path, entries, err)
		}
	}
}

// A complete installation that PATH does not find yet needs one line in the shell
// profile, and nothing else.
func TestInitNamesTheMissingPATHLine(t *testing.T) {
	installDir := t.TempDir()
	t.Setenv("RECONC_INSTALL_DIR", installDir)
	t.Setenv("RECONC_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	if report, err := usercli.InstallCurrentWithReceipt("", usercli.InstallOptions{Version: "test"}); err != nil || report.Receipt == nil {
		t.Fatalf("install = %+v, %v", report, err)
	}
	if _, err := ensureCurrentUserCLI("init", "test"); err == nil || !strings.Contains(err.Error(), "export PATH=") || strings.Contains(err.Error(), "reconc update") {
		t.Fatalf("init without PATH = %v", err)
	}
}

// A direct release install keeps its owner: bootstrap never replaces it with
// the running build implicitly and names the explicit commands instead.
func TestImplicitReplacementOfADirectInstallIsRefused(t *testing.T) {
	direct, source := usercli.ManagerDirect, usercli.ManagerSource
	for _, test := range []struct {
		name       string
		diagnostic usercli.GlobalDiagnostic
		refused    bool
	}{
		{name: "direct receipt", diagnostic: usercli.GlobalDiagnostic{Owner: &direct, ReceiptValid: true, Status: usercli.DiagnosticStale}, refused: true},
		{name: "source receipt", diagnostic: usercli.GlobalDiagnostic{Owner: &source, ReceiptValid: true, Status: usercli.DiagnosticStale}},
		{name: "no receipt", diagnostic: usercli.GlobalDiagnostic{Status: usercli.DiagnosticStale}},
		{name: "invalid direct receipt", diagnostic: usercli.GlobalDiagnostic{Owner: &direct, Status: usercli.DiagnosticStale}},
	} {
		t.Run(test.name, func(t *testing.T) {
			reason := directInstallReplacementRefusal(&test.diagnostic)
			if (reason != "") != test.refused {
				t.Fatalf("refusal = %q, want refused=%t", reason, test.refused)
			}
			if test.refused && (!strings.Contains(reason, "direct") || !strings.Contains(reason, "reconc update")) {
				t.Fatalf("refusal names no explicit remediation: %q", reason)
			}
		})
	}
}
