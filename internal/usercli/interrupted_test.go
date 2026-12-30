package usercli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	skillbundle "reconc.dev/reconc/skills/reconc"
)

func isolatedInstallation(t *testing.T) (installDir, skillDir string) {
	t.Helper()
	installDir = t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RECONC_HOME", t.TempDir())
	t.Setenv("RECONC_INSTALL_DIR", installDir)
	t.Setenv("PATH", installDir)
	return installDir, filepath.Join(os.Getenv("HOME"), ".agents", "skills", "reconc")
}

func embeddedSkillDigest(t *testing.T) string {
	t.Helper()
	manifest, err := skillbundle.BuildManifest()
	if err != nil {
		t.Fatal(err)
	}
	return manifest.Digest
}

// dieBeforeReceipt runs an installation that ends after it published the skill.
func dieBeforeReceipt(t *testing.T, install func()) {
	t.Helper()
	previous := beforeSkillReceiptPublish
	beforeSkillReceiptPublish = func(string) error { panic("killed") }
	died := false
	func() {
		defer func() { died = recover() != nil }()
		install()
	}()
	beforeSkillReceiptPublish = previous
	if !died {
		t.Fatal("the installation never came to the receipt")
	}
}

func TestInstallAfterAKilledOne(t *testing.T) {
	installDir, skillDir := isolatedInstallation(t)
	options := InstallOptions{Version: "test", SkillMode: SkillInstall}
	if _, err := InstallCurrentWithReceipt("", options); err != nil {
		t.Fatal(err)
	}
	installOldOwnedSkillForUpdate(t, skillDir)
	replaced := filepath.Join(filepath.Dir(skillDir), ".reconc-skill-backup-17")
	if err := os.CopyFS(filepath.Join(replaced, skillbundle.Name), os.DirFS(skillDir)); err != nil {
		t.Fatal(err)
	}
	dieBeforeReceipt(t, func() { _, _ = InstallCurrentWithReceipt("", options) })

	const random = "0123456789abcdef0123456789abcdef"
	state := filepath.Join(os.Getenv("RECONC_HOME"), installationStateDirName)
	old := filepath.Join(installDir, ".reconc-update-1.candidate")
	oldBackup := filepath.Join(filepath.Dir(skillDir), ".reconc-skill-backup-6")
	left := []string{
		replaced, old,
		filepath.Join(installDir, "."+executableName()+"."+random+".tmp"),
		filepath.Join(installDir, ".reconc-backup-2.private"),
		filepath.Join(filepath.Dir(skillDir), ".reconc-skill-stage-3"),
		filepath.Join(state, "."+receiptFileName+"."+random+".tmp"),
		oldBackup,
	}
	kept := []string{
		filepath.Join(installDir, ".reconc-update-4.candidate"),
		filepath.Join(installDir, ".reconc-notes.private"),
		filepath.Join(filepath.Dir(skillDir), ".reconc-skill-backup-5", skillbundle.Name, "SKILL.md"),
		filepath.Join(filepath.Dir(skillDir), "other", "SKILL.md"),
	}
	written := []string{filepath.Join(left[4], "SKILL.md"), filepath.Join(oldBackup, skillbundle.Name, "SKILL.md")}
	for _, path := range slices.Concat(written, left[1:4], left[5:6], kept) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("half a fi"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	yesterday := time.Now().Add(-leftoverLifetime - time.Hour)
	for _, path := range []string{old, oldBackup} {
		if err := os.Chtimes(path, yesterday, yesterday); err != nil {
			t.Fatal(err)
		}
	}

	report, err := InstallCurrentWithReceipt("", options)
	if err != nil || report.SkillKept != "" || report.Receipt == nil || report.Receipt.Skill == nil || report.Receipt.Skill.ManifestDigest != embeddedSkillDigest(t) {
		t.Fatalf("the next installation: %v %+v", err, report)
	}
	for _, path := range left {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is left behind: %v", path, err)
		}
	}
	for _, path := range kept {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("a file that is still in use, or of somebody else, is gone: %v", err)
		}
	}
}

// The advice after an interrupted update is `reconc install-cli`, or the update again.
func TestRepairAfterAKilledUpdate(t *testing.T) {
	root := repositoryRoot(t)
	oldBinary := buildReleaseBinary(t, root, "1.0.0")
	for _, version := range []string{"1.0.0", "1.1.0"} {
		t.Run(version, func(t *testing.T) {
			newBinary := buildReleaseBinary(t, root, version)
			installDir, skillDir := isolatedInstallation(t)
			installed := filepath.Join(installDir, executableName())
			copyFileForTest(t, oldBinary, installed, 0o755)
			writeDirectTestReceipt(t, installed, "1.0.0")
			installOldOwnedSkillForUpdate(t, skillDir)
			releaseDir := t.TempDir()
			writeLocalReleaseWithSkill(t, releaseDir, newBinary, version)
			dieBeforeReceipt(t, func() {
				_, _ = ApplyUpdate(context.Background(), "1.0.0", UpdateRequest{FromDir: releaseDir})
			})
			if version == "1.0.0" {
				report, err := ApplyUpdate(context.Background(), "1.0.0", UpdateRequest{FromDir: releaseDir})
				if err != nil || report.Status != LifecycleUpdated {
					t.Fatalf("the update again: %v %+v", err, report)
				}
			} else if output, err := exec.Command(installed, "install-cli").CombinedOutput(); err != nil {
				t.Fatalf("install-cli: %v\n%s", err, output)
			}
			receipt, _, err := LoadReceipt()
			if err != nil || receipt.Version != version || receipt.Manager != ManagerDirect || receipt.Skill == nil || receipt.Skill.ManifestDigest != embeddedSkillDigest(t) {
				t.Fatalf("receipt: %v %+v", err, receipt)
			}
		})
	}
}

// A skill that the user changed is theirs. Neither the command nor its updates wait for it.
func TestInstallLeavesAChangedSkillToTheUser(t *testing.T) {
	_, skillDir := isolatedInstallation(t)
	options := InstallOptions{Version: "test", SkillMode: SkillInstall}
	if _, err := InstallCurrentWithReceipt("", options); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(skill, []byte("my own notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallCurrentWithReceipt("", InstallOptions{Version: "test", SkillMode: SkillOnly}); err == nil || !strings.Contains(err.Error(), "move it away") {
		t.Fatalf("an explicit skill installation: %v", err)
	}
	report, err := InstallCurrentWithReceipt("", options)
	if err != nil || report.Receipt == nil || report.Receipt.Skill != nil || !strings.Contains(report.SkillKept, skillDir+" was modified") {
		t.Fatalf("install: %v %+v", err, report)
	}
	if body := string(readTestFile(t, skill)); body != "my own notes\n" {
		t.Fatalf("skill: %q", body)
	}
	diagnostic, err := DiagnoseGlobal("test")
	if err != nil || diagnostic.Blocking() {
		t.Fatalf("diagnosis: %v %+v", err, diagnostic)
	}
	if err := os.Rename(skillDir, skillDir+"-mine"); err != nil {
		t.Fatal(err)
	}
	restored, err := InstallCurrentWithReceipt("", InstallOptions{Version: "test", SkillMode: SkillOnly})
	if err != nil || restored.Receipt.Skill == nil {
		t.Fatalf("the skill again: %v %+v", err, restored)
	}
}
