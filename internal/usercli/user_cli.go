// Package usercli installs and verifies the interactive Reconc command.
package usercli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"reconc.dev/reconc/buildprovenance"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/schema"
	"reconc.dev/reconc/internal/semver"
)

const (
	FormatVersion  = "reconc.user-cli/v1"
	maxBinaryBytes = 256 << 20
)

type Status struct {
	FormatVersion  string            `json:"format_version"`
	SourcePath     string            `json:"source_path"`
	TargetPath     string            `json:"target_path"`
	ResolvedPath   string            `json:"resolved_path,omitempty"`
	ExpectedSHA256 string            `json:"expected_sha256"`
	Installed      bool              `json:"installed"`
	Executable     bool              `json:"executable"`
	Current        bool              `json:"current"`
	PathVisible    bool              `json:"path_visible"`
	Ready          bool              `json:"ready"`
	NextAction     string            `json:"next_action"`
	Diagnostics    []DiagnosticCheck `json:"diagnostics"`
	// targetDigest is the SHA-256 of TargetPath observed by this inspection,
	// so one diagnosis need not hash the same installed binary again.
	targetDigest string
}

// usable reports a verified binary that no other `reconc` on PATH hides. Its
// directory can still be missing from PATH, as on a new Mac.
func (status *Status) usable() bool {
	return status.Ready || status.Installed && status.Executable && status.Current && !status.PathVisible
}

// BareStatus reports whether the command resolved by bare `reconc` has the
// exact bytes of the currently running executable. Global host integrations
// need this narrower invariant because they cannot use a repository-local
// wrapper path.
type BareStatus struct {
	RunningPath     string `json:"running_path"`
	ResolvedPath    string `json:"resolved_path,omitempty"`
	ExpectedSHA256  string `json:"expected_sha256"`
	ResolvedSHA256  string `json:"resolved_sha256,omitempty"`
	PathVisible     bool   `json:"path_visible"`
	ChecksumCurrent bool   `json:"checksum_current"`
}

type InstallReport struct {
	Status      *Status             `json:"status"`
	Receipt     *Receipt            `json:"receipt,omitempty"`
	ReceiptPath string              `json:"receipt_path,omitempty"`
	Skill       *SkillInstallReport `json:"skill,omitempty"`
	// SkillKept says why a skill directory of somebody else stays in place of the
	// portable skill.
	SkillKept string `json:"skill_kept,omitempty"`
	Changed   bool   `json:"changed"`
}

type SkillInstallMode string

const (
	SkillSkip    SkillInstallMode = "skip"
	SkillInstall SkillInstallMode = "install"
	SkillOnly    SkillInstallMode = "only"
)

type InstallOptions struct {
	Version      string
	Manager      Manager
	Channel      Channel
	ArtifactName string
	ReleaseTag   string
	InstalledAt  time.Time
	SkillMode    SkillInstallMode
	SkillDir     string
}

func InspectCurrent(installDir string) (*Status, error) {
	return inspectCurrentWithOperations(installDir, fileSHA256, inspectExecutableTarget)
}

type executableTargetSnapshot struct {
	digest       string
	sameResolved bool
	resolvedErr  error
}

func inspectCurrentWithOperations(
	installDir string,
	hashSource func(string) (string, error),
	inspectTarget func(string, string) (executableTargetSnapshot, error),
) (*Status, error) {
	source, err := currentExecutable()
	if err != nil {
		return nil, err
	}
	expected, err := hashSource(source)
	if err != nil {
		return nil, err
	}
	directory, err := resolveInstallDirectory(installDir)
	if err != nil {
		return nil, err
	}
	target := filepath.Join(directory, executableName())
	status := &Status{
		FormatVersion: FormatVersion, SourcePath: source, TargetPath: target,
		ExpectedSHA256: expected, Diagnostics: []DiagnosticCheck{},
	}
	if info, statErr := os.Lstat(target); statErr == nil {
		if info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
			status.Installed = true
			status.Executable = runtime.GOOS == "windows" || info.Mode()&0o111 != 0
		}
	} else if !os.IsNotExist(statErr) {
		return nil, fmt.Errorf("inspect user CLI target: %w", statErr)
	}
	candidates, pathDiagnostics, err := pathCandidatesDetailed()
	if err != nil {
		return nil, fmt.Errorf("inspect user CLI PATH: %w", err)
	}
	if len(candidates) > 0 {
		status.PathVisible = true
		status.ResolvedPath = candidates[0]
	}
	if status.Installed {
		targetSnapshot, inspectErr := inspectTarget(target, status.ResolvedPath)
		if inspectErr != nil {
			status.Diagnostics = append(status.Diagnostics, DiagnosticCheck{
				Name: "target-checksum", Status: "fail", Detail: inspectErr.Error(),
			})
		} else {
			status.targetDigest = targetSnapshot.digest
			status.Current = targetSnapshot.digest == expected
			status.Ready = targetSnapshot.sameResolved && status.Current
			if targetSnapshot.resolvedErr != nil {
				status.Diagnostics = append(status.Diagnostics, DiagnosticCheck{
					Name: "resolved-checksum", Status: "fail", Detail: targetSnapshot.resolvedErr.Error(),
				})
			}
		}
	}
	status.Diagnostics = append(status.Diagnostics, pathDiagnostics...)
	status.NextAction = nextAction(status, directory)
	return status, nil
}

func inspectExecutableTarget(target, resolved string) (executableTargetSnapshot, error) {
	return inspectExecutableTargetWithHooks(target, resolved, executableTargetInspectionHooks{})
}

type executableTargetInspectionHooks struct {
	afterHash     func()
	contentHashed func(string, int64)
}

func inspectExecutableTargetWithHooks(target, resolved string, hooks executableTargetInspectionHooks) (executableTargetSnapshot, error) {
	snapshot := executableTargetSnapshot{}
	err := boundedio.WithRegularFileSnapshot(target, maxBinaryBytes, func(targetFile *os.File, targetInfo os.FileInfo) error {
		digest, written, err := binaryDigests.of(targetFile, targetInfo)
		if err != nil {
			return err
		}
		snapshot.digest = digest
		if hooks.contentHashed != nil && written > 0 {
			hooks.contentHashed(target, written)
		}
		if hooks.afterHash != nil {
			hooks.afterHash()
		}
		if resolved == "" {
			return nil
		}
		resolvedErr := boundedio.WithRegularFileSnapshot(resolved, maxBinaryBytes, func(_ *os.File, resolvedInfo os.FileInfo) error {
			snapshot.sameResolved = os.SameFile(targetInfo, resolvedInfo)
			return nil
		})
		if resolvedErr != nil && samePath(target, resolved) {
			snapshot.resolvedErr = fmt.Errorf("verify PATH-resolved executable identity: %w", resolvedErr)
		}
		return nil
	})
	if err != nil {
		return executableTargetSnapshot{}, fmt.Errorf("open or hash %s for checksum: %w", target, err)
	}
	return snapshot, nil
}

func InstallCurrentWithReceipt(installDir string, options InstallOptions) (*InstallReport, error) {
	return installCurrent(installDir, options, true)
}

func installCurrent(installDir string, options InstallOptions, publishReceipt bool) (*InstallReport, error) {
	if options.SkillMode != "" && options.SkillMode != SkillSkip && options.SkillMode != SkillInstall && options.SkillMode != SkillOnly {
		return nil, fmt.Errorf("invalid skill installation mode %q", options.SkillMode)
	}
	if options.SkillMode == SkillOnly && !publishReceipt {
		return nil, errors.New("skill-only installation requires a receipt")
	}
	if (options.SkillMode == SkillSkip || options.SkillMode == "") && options.SkillDir != "" {
		return nil, errors.New("skill directory requires skill installation")
	}
	paths, err := resolveReceiptPaths()
	if err != nil {
		return nil, err
	}
	var report *InstallReport
	var before *Receipt
	err = withReceiptLock(paths, func() (resultErr error) {
		status, inspectErr := InspectCurrent(installDir)
		if inspectErr != nil {
			return inspectErr
		}
		changed := !status.Installed || !status.Executable || !status.Current
		previous, loadErr := loadReceiptFile(paths.receipt)
		before = previous
		if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) && options.SkillMode != SkillSkip && options.SkillMode != "" {
			return fmt.Errorf("inspect existing skill ownership: %w", loadErr)
		}
		if publishReceipt && changed && previous != nil && samePath(previous.BinaryPath, status.TargetPath) &&
			status.PathVisible && !samePath(status.ResolvedPath, status.TargetPath) {
			// No receipt is published for a binary that another one hides, so
			// replacing the owned bytes now would leave that receipt describing
			// bytes that no longer exist.
			return fmt.Errorf("refusing to replace the receipt-owned binary %s because bare `reconc` does not resolve to it; the binary and its receipt are unchanged. %s",
				status.TargetPath, pathPrecedenceRemediation(status))
		}
		if options.SkillMode == SkillOnly && (changed || !status.usable() || previous == nil ||
			!samePath(previous.BinaryPath, status.TargetPath) || previous.ArtifactSHA256 != status.ExpectedSHA256) {
			return errors.New("skill-only installation requires the running binary to match a ready owned installation")
		}
		if err := ensureRealDirectory(filepath.Dir(status.TargetPath)); err != nil {
			return err
		}
		var skill *skillInstallation
		skillKept := ""
		if options.SkillMode == SkillInstall || options.SkillMode == SkillOnly {
			var prepareErr error
			skill, prepareErr = prepareSkillInstallation(options.SkillDir, previous)
			if skill != nil {
				defer func() { resultErr = errors.Join(resultErr, skill.cleanup()) }()
			}
			var foreign *foreignSkillError
			if options.SkillMode == SkillInstall && options.SkillDir == "" && errors.As(prepareErr, &foreign) {
				// The command does not depend on the skill.
				skill, skillKept = nil, foreign.Error()
			} else if prepareErr != nil {
				return prepareErr
			}
		}
		install := func(backup *binaryBackup) error {
			if changed {
				if err := publishBinaryFromFile(status.TargetPath, status.SourcePath, 0o755); err != nil {
					return rollbackInstall(status.TargetPath, backup, true, fmt.Errorf("install user CLI: %w", err))
				}
			}
			verified, err := InspectCurrent(installDir)
			if err != nil {
				return rollbackInstall(status.TargetPath, backup, changed, err)
			}
			if !verified.Installed || !verified.Executable || !verified.Current {
				verificationErr := fmt.Errorf("installed user CLI failed checksum or executable verification: %s", verified.TargetPath)
				return rollbackInstall(status.TargetPath, backup, changed, verificationErr)
			}
			report = &InstallReport{Status: verified, SkillKept: skillKept, Changed: changed}
			if !publishReceipt || !verified.usable() {
				return nil
			}
			var receipt *Receipt
			if options.SkillMode == SkillOnly {
				copyOfPrevious := *previous
				copyOfPrevious.Skill = skill.desired
				copyOfPrevious.Schema = schema.Resolve(schema.InstallationReceipt)
				copyOfPrevious.FormatVersion = ReceiptFormatVersion
				if skill.changed {
					copyOfPrevious.InstalledAt = time.Now().UTC().Format(time.RFC3339)
				}
				copyOfPrevious.ReceiptDigest, err = computeReceiptDigest(&copyOfPrevious)
				if err != nil {
					return err
				}
				receipt = &copyOfPrevious
			} else {
				input, inputErr := installReceiptInput(verified, options, previous)
				if inputErr != nil {
					return rollbackInstall(status.TargetPath, backup, changed, inputErr)
				}
				if skill != nil {
					input.Skill = skill.desired
				} else if previous != nil && skillKept == "" {
					input.Skill = previous.Skill
				}
				if previous != nil && !changed && options.InstalledAt.IsZero() {
					input.InstalledAt, err = time.Parse(time.RFC3339, previous.InstalledAt)
					if err != nil {
						return err
					}
				}
				receipt, err = NewReceipt(input)
				if err != nil {
					return rollbackInstall(status.TargetPath, backup, changed, err)
				}
				if previous != nil && !changed && options.InstalledAt.IsZero() {
					if receipt.ReceiptDigest == previous.ReceiptDigest {
						receipt = previous
					} else {
						input.InstalledAt = time.Now().UTC()
						receipt, err = NewReceipt(input)
						if err != nil {
							return err
						}
					}
				}
			}
			if skill != nil {
				if err := skill.publish(); err != nil {
					return rollbackInstall(status.TargetPath, backup, changed, skill.rollback(err))
				}
				if err := beforeSkillReceiptPublish(paths.receipt); err != nil {
					return rollbackInstall(status.TargetPath, backup, changed, skill.rollback(err))
				}
			}
			receiptChanged, err := writeReceiptUnlocked(paths.receipt, receipt)
			if err != nil {
				if skill != nil {
					err = skill.rollback(err)
				}
				return rollbackInstall(status.TargetPath, backup, changed, err)
			}
			if skill != nil {
				skill.committed = true
				report.Skill = &SkillInstallReport{Path: skill.target, ManifestDigest: skill.desired.ManifestDigest,
					Changed: skill.changed, Discovery: skillDiscoveryDetail(skill.target), ClaudeLink: linkClaudeSkill(skill.target)}
				if link := report.Skill.ClaudeLink; link != nil && link.State == ClaudeSkillLinkCreated {
					report.Changed = true
				}
			}
			report.Receipt = receipt
			report.ReceiptPath = paths.receipt
			report.Changed = report.Changed || receiptChanged || skill != nil && skill.changed
			return nil
		}
		if !changed {
			return install(&binaryBackup{})
		}
		return withBinaryBackup(status.TargetPath, install)
	})
	if err != nil {
		return nil, err
	}
	if report.Receipt != nil {
		removeInterrupted(paths, report.Receipt, before)
	}
	return report, nil
}

// installReceiptInput describes the installed binary. Without a named owner the same bytes
// keep the one they have, a released binary belongs to its release, and every other one
// to its source.
func installReceiptInput(status *Status, options InstallOptions, previous *Receipt) (ReceiptInput, error) {
	version := strings.TrimSpace(options.Version)
	if version == "" {
		return ReceiptInput{}, fmt.Errorf("installation version is required for receipt publication")
	}
	manager := options.Manager
	released := manager == "" && releasedBinary(status.TargetPath, version)
	if manager == "" && previous != nil && previous.Version == version && previous.ArtifactSHA256 == status.ExpectedSHA256 &&
		samePath(previous.BinaryPath, status.TargetPath) && (previous.Manager == ManagerDirect || !released) {
		return ReceiptInput{
			Manager: previous.Manager, Channel: previous.Channel, Version: previous.Version,
			SourceRepository: previous.SourceRepository, ReleaseTag: previous.ReleaseTag,
			ArtifactName: previous.ArtifactName, ArtifactSHA256: previous.ArtifactSHA256, BinaryPath: previous.BinaryPath,
			GOOS: previous.GOOS, GOARCH: previous.GOARCH, SourceDigest: previous.SourceDigest,
			ProvenanceState: previous.ProvenanceState, InstalledAt: options.InstalledAt,
		}, nil
	}
	if manager == "" {
		manager = ManagerSource
		if released {
			manager = ManagerDirect
		}
	}
	switch manager {
	case ManagerSource:
		return sourceReceiptInput(status, version, options.InstalledAt)
	case ManagerDirect:
		channel := options.Channel
		if channel == "" {
			channel = ChannelExact
		}
		artifactName := strings.TrimSpace(options.ArtifactName)
		if artifactName == "" {
			artifactName = fmt.Sprintf("reconc-%s-%s-%s", version, runtime.GOOS, runtime.GOARCH)
			if runtime.GOOS == "windows" {
				artifactName += ".exe"
			}
		}
		releaseTag := strings.TrimSpace(options.ReleaseTag)
		if releaseTag == "" {
			releaseTag = "reconc-v" + version
		}
		return directReceiptInput(status, version, channel, artifactName, releaseTag, ProvenanceEmbeddedVerified, options.InstalledAt)
	default:
		return ReceiptInput{}, fmt.Errorf("unsupported installation owner %q", manager)
	}
}

// releasedBinary reports a binary that carries the verified identity of a stable release.
// Builds from source name their commit instead of a version.
func releasedBinary(path, version string) bool {
	if parsed, err := semver.Parse(version); err != nil || len(parsed.Prerelease) > 0 || strings.Contains(version, "+") {
		return false
	}
	provenance, err := buildprovenance.InspectBinary(path)
	return err == nil && provenance.Version == version
}

func currentExecutable() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve running reconc executable: %w", err)
	}
	resolved, err := pathidentity.ResolveExisting(path)
	if err != nil {
		return "", fmt.Errorf("resolve running reconc executable identity: %w", err)
	}
	return resolved, nil
}

func resolveInstallDirectory(explicit string) (string, error) {
	directory := strings.TrimSpace(explicit)
	if directory == "" {
		directory = strings.TrimSpace(os.Getenv("RECONC_INSTALL_DIR"))
	}
	if directory == "" {
		if runtime.GOOS == "windows" {
			localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
			if localAppData == "" {
				return "", fmt.Errorf("LOCALAPPDATA is unavailable; set RECONC_INSTALL_DIR or --install-dir")
			}
			directory = filepath.Join(localAppData, "Programs", "Reconc", "bin")
		} else {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("resolve user home for CLI install: %w", err)
			}
			directory = filepath.Join(home, ".local", "bin")
		}
	}
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return "", fmt.Errorf("resolve user CLI install directory: %w", err)
	}
	return filepath.Clean(absolute), nil
}

func executableName() string {
	if runtime.GOOS == "windows" {
		return "reconc.exe"
	}
	return "reconc"
}

func nextAction(status *Status, directory string) string {
	for _, diagnostic := range status.Diagnostics {
		if diagnostic.Status == "fail" {
			return "Resolve user CLI diagnostic `" + diagnostic.Name + "` before reinstalling: " + diagnostic.Detail
		}
	}
	install := quote(status.SourcePath) + " install-cli"
	if directory != defaultInstallDirectory() {
		install += " --install-dir " + quote(directory)
	}
	if !status.Installed || !status.Executable || !status.Current {
		return install
	}
	if !status.PathVisible {
		return pathRemediation(directory)
	}
	if !status.Ready {
		return "Move " + quote(directory) + " before " + quote(precedingDirectory(status)) + " on PATH, then open a new terminal."
	}
	return "User CLI is current and directly callable as `reconc`."
}

// precedingDirectory is the PATH entry with the command that a shell finds, as the user
// wrote it. The command itself is often a link into another directory.
func precedingDirectory(status *Status) string {
	if found, err := exec.LookPath("reconc"); err == nil {
		return filepath.Dir(found)
	}
	return filepath.Dir(status.ResolvedPath)
}

// pathPrecedenceRemediation names the PATH change that makes bare `reconc`
// resolve to the install target.
func pathPrecedenceRemediation(status *Status) string {
	directory := filepath.Dir(status.TargetPath)
	if !status.PathVisible {
		return pathRemediation(directory)
	}
	return "Move " + quote(directory) + " before " + quote(precedingDirectory(status)) + " on PATH, then open a new terminal."
}

func defaultInstallDirectory() string {
	directory, err := resolveInstallDirectory("")
	if err != nil {
		return ""
	}
	return directory
}

func pathRemediation(directory string) string {
	if runtime.GOOS == "windows" {
		escaped := strings.ReplaceAll(directory, "'", "''")
		return "Put the install directory first on the user PATH, then open a new terminal: " +
			"$userPath = [Environment]::GetEnvironmentVariable('Path', 'User'); " +
			"[Environment]::SetEnvironmentVariable('Path', (('" + escaped + ";' + $userPath).TrimEnd(';')), 'User')"
	}
	return "Add this line to your shell profile, then open a new terminal: export PATH=" + quote(directory) + ":$PATH"
}

func quote(value string) string {
	return `'` + strings.ReplaceAll(value, `'`, `'\''`) + `'`
}

func fileSHA256(path string) (string, error) {
	digest, _, err := fileSHA256Snapshot(path)
	return digest, err
}

func fileSHA256Snapshot(path string) (string, os.FileInfo, error) {
	var opened os.FileInfo
	var digest string
	err := boundedio.WithRegularFileSnapshot(path, maxBinaryBytes, func(file *os.File, info os.FileInfo) (err error) {
		opened = info
		digest, _, err = binaryDigests.of(file, info)
		return err
	})
	if err != nil {
		return "", nil, fmt.Errorf("open or hash %s for checksum: %w", path, err)
	}
	return digest, opened, nil
}

func ensureRealDirectory(path string) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve user CLI directory: %w", err)
	}
	if info, statErr := os.Lstat(absolute); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("user CLI install path is not a real directory: %s", absolute)
		}
		return nil
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("inspect user CLI directory: %w", statErr)
	}
	if err := os.MkdirAll(absolute, 0o755); err != nil {
		return fmt.Errorf("create user CLI directory: %w", err)
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return fmt.Errorf("verify user CLI directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("user CLI install path is not a real directory: %s", absolute)
	}
	return nil
}
