//go:build !windows

package usercli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// claudeHome gives a test its own home with the default skill directory and
// returns the home and the Claude Code link path below it.
func claudeHome(t *testing.T, withClaude bool) (home, skill, link string) {
	t.Helper()
	home = t.TempDir()
	installDir := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RECONC_HOME", t.TempDir())
	t.Setenv("RECONC_INSTALL_DIR", installDir)
	t.Setenv("PATH", installDir)
	if withClaude {
		mkdirForTest(t, filepath.Join(home, ".claude"))
	}
	return home, filepath.Join(home, ".agents", "skills", "reconc"), filepath.Join(home, ".claude", "skills", "reconc")
}

func mkdirForTest(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func installSkillForTest(t *testing.T, options InstallOptions) *InstallReport {
	t.Helper()
	options.Version = "test"
	report, err := InstallCurrentWithReceipt("", options)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestInstallLinksTheSkillForClaudeCode(t *testing.T) {
	_, skill, link := claudeHome(t, true)
	first := installSkillForTest(t, InstallOptions{SkillMode: SkillInstall})
	if got := first.Skill.ClaudeLink; got == nil || got.State != ClaudeSkillLinkCreated || got.Path != link {
		t.Fatalf("first install reports %+v", got)
	}
	if target, err := os.Readlink(link); err != nil || target != skill {
		t.Fatalf("link leads to %q, %v", target, err)
	}
	if again := installSkillForTest(t, InstallOptions{SkillMode: SkillInstall}); again.Changed || again.Skill.ClaudeLink.State != ClaudeSkillLinkCurrent {
		t.Fatalf("second install = %+v, %+v", again, again.Skill.ClaudeLink)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if later := installSkillForTest(t, InstallOptions{SkillMode: SkillOnly}); !later.Changed || later.Skill.ClaudeLink.State != ClaudeSkillLinkCreated {
		t.Fatalf("a missing link was not added: %+v", later.Skill.ClaudeLink)
	}
}

func TestInstallUsesTheConfiguredClaudeDirectory(t *testing.T) {
	_, skill, link := claudeHome(t, true)
	configured := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configured)
	installSkillForTest(t, InstallOptions{SkillMode: SkillInstall})
	if target, err := os.Readlink(filepath.Join(configured, "skills", "reconc")); err != nil || target != skill {
		t.Fatalf("configured directory links to %q, %v", target, err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("the default directory was changed: %v", err)
	}
}

func TestInstallLeavesClaudeCodeAlone(t *testing.T) {
	for name, test := range map[string]struct {
		withClaude bool
		options    func(*testing.T) InstallOptions
	}{
		"without Claude Code": {false, func(*testing.T) InstallOptions { return InstallOptions{SkillMode: SkillInstall} }},
		"without the skill":   {true, func(*testing.T) InstallOptions { return InstallOptions{SkillMode: SkillSkip} }},
		"with another destination": {true, func(t *testing.T) InstallOptions {
			return InstallOptions{SkillMode: SkillInstall, SkillDir: filepath.Join(t.TempDir(), "reconc")}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			home, _, _ := claudeHome(t, test.withClaude)
			report := installSkillForTest(t, test.options(t))
			if report.Skill != nil && report.Skill.ClaudeLink != nil {
				t.Errorf("reported %+v", report.Skill.ClaudeLink)
			}
			entries, err := os.ReadDir(filepath.Join(home, ".claude"))
			if test.withClaude && (err != nil || len(entries) != 0) || !test.withClaude && !os.IsNotExist(err) {
				t.Errorf("the Claude Code directory changed: %v, %v", entries, err)
			}
		})
	}
}

func TestAnExistingClaudeEntryStays(t *testing.T) {
	const relative = "../../.agents/skills/reconc"
	for name, test := range map[string]struct {
		make  func(*testing.T, string, string) error
		state ClaudeSkillLinkState
	}{
		"own directory":         {func(t *testing.T, _, link string) error { mkdirForTest(t, link); return nil }, ClaudeSkillLinkPreserved},
		"own file":              {func(_ *testing.T, _, link string) error { return os.WriteFile(link, []byte("mine"), 0o644) }, ClaudeSkillLinkPreserved},
		"link to nothing":       {func(_ *testing.T, home, link string) error { return os.Symlink(filepath.Join(home, "gone"), link) }, ClaudeSkillLinkPreserved},
		"own link to the skill": {func(_ *testing.T, _, link string) error { return os.Symlink(relative, link) }, ClaudeSkillLinkCurrent},
	} {
		t.Run(name, func(t *testing.T) {
			home, _, link := claudeHome(t, true)
			mkdirForTest(t, filepath.Dir(link))
			if err := test.make(t, home, link); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(link)
			if err != nil {
				t.Fatal(err)
			}
			if got := installSkillForTest(t, InstallOptions{SkillMode: SkillInstall}).Skill.ClaudeLink; got == nil || got.State != test.state {
				t.Errorf("state = %+v, want %s", got, test.state)
			}
			report, err := Uninstall(context.Background(), "test", UninstallRequest{RemoveSkill: true})
			if err != nil || report.Status != LifecycleUninstalled {
				t.Fatalf("uninstall = %+v, %v", report, err)
			}
			if after, err := os.Lstat(link); err != nil || !os.SameFile(before, after) {
				t.Errorf("the entry changed: %v", err)
			}
		})
	}
}

func TestASharedSkillDirectoryNeedsNoLink(t *testing.T) {
	home, skill, link := claudeHome(t, true)
	mkdirForTest(t, filepath.Dir(skill))
	if err := os.Symlink(filepath.Dir(skill), filepath.Join(home, ".claude", "skills")); err != nil {
		t.Fatal(err)
	}
	report := installSkillForTest(t, InstallOptions{SkillMode: SkillInstall})
	if report.Skill.ClaudeLink == nil || report.Skill.ClaudeLink.State != ClaudeSkillLinkCurrent {
		t.Fatalf("state = %+v", report.Skill.ClaudeLink)
	}
	if info, err := os.Lstat(link); err != nil || !info.IsDir() {
		t.Fatalf("the installed skill was replaced: %v, %v", info, err)
	}
}

func TestAFailedLinkKeepsTheInstallation(t *testing.T) {
	home, _, _ := claudeHome(t, true)
	if err := os.WriteFile(filepath.Join(home, ".claude", "skills"), []byte("a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := installSkillForTest(t, InstallOptions{SkillMode: SkillInstall})
	if !report.Status.Ready || report.Receipt == nil || report.Receipt.Skill == nil ||
		report.Skill.ClaudeLink == nil || report.Skill.ClaudeLink.State != ClaudeSkillLinkFailed {
		t.Fatalf("install = %+v, link %+v", report, report.Skill.ClaudeLink)
	}
}

func TestUninstallRemovesItsClaudeLinkWithTheSkill(t *testing.T) {
	for _, removeSkill := range []bool{false, true} {
		t.Run(map[bool]string{false: "skill stays", true: "skill goes"}[removeSkill], func(t *testing.T) {
			_, _, link := claudeHome(t, true)
			installSkillForTest(t, InstallOptions{SkillMode: SkillInstall})
			report, err := Uninstall(context.Background(), "test", UninstallRequest{RemoveSkill: removeSkill})
			if err != nil || report.Status != LifecycleUninstalled {
				t.Fatalf("uninstall = %+v, %v", report, err)
			}
			if _, err := os.Lstat(link); removeSkill != os.IsNotExist(err) {
				t.Fatalf("link after uninstall: %v", err)
			}
		})
	}
}

func TestUpdateAddsTheClaudeLink(t *testing.T) {
	binary := buildReleaseBinary(t, repositoryRoot(t), "1.0.0")
	_, skill, link := claudeHome(t, true)
	installed := filepath.Join(os.Getenv("RECONC_INSTALL_DIR"), executableName())
	copyFileForTest(t, binary, installed, 0o755)
	writeDirectTestReceipt(t, installed, "1.0.0")
	installOldOwnedSkillForUpdate(t, skill)
	releaseDir := t.TempDir()
	writeLocalReleaseWithSkill(t, releaseDir, binary, "1.0.0")
	request := UpdateRequest{FromDir: releaseDir}
	if _, err := CheckUpdate(context.Background(), "1.0.0", request); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("a check created the link: %v", err)
	}
	// The first update replaces the skill, the second finds everything current.
	for _, want := range []LifecycleStatus{LifecycleUpdated, LifecycleCurrent} {
		report, err := ApplyUpdate(context.Background(), "1.0.0", request)
		if err != nil || report.Status != want || !report.Changed {
			t.Fatalf("update = %+v, %v; want %s", report, err, want)
		}
		if target, err := os.Readlink(link); err != nil || target != skill {
			t.Fatalf("link after %s leads to %q, %v", want, target, err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}
