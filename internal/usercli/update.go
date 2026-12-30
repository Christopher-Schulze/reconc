package usercli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/boundedexec"
	skillbundle "reconc.dev/reconc/skills/reconc"
)

const maxLifecycleCommandOutput = 1 << 20

var beforeDirectUpdatePhase = func(string) error { return nil }

func update(ctx context.Context, currentVersion string, request UpdateRequest, apply bool) (*LifecycleReport, error) {
	operation := "update.check"
	if apply {
		operation = "update.apply"
	}
	observe := updateObserver(request.Progress)
	observe.start(UpdatePhaseInstallation)
	diagnostic, err := DiagnoseGlobal(currentVersion)
	if err != nil {
		return nil, err
	}
	report := lifecycleFromDiagnostic(operation, diagnostic)
	if diagnostic.BinaryBlocking() || diagnostic.Owner == nil {
		report.Status = LifecycleRefused
		report.NextAction = diagnostic.NextAction
		return report, nil
	}
	if *diagnostic.Owner == ManagerSource {
		report.Status = LifecycleRefused
		report.NextAction = "Build the desired source revision, then run its path-qualified `reconc install-cli`."
		if report.BinaryPath != nil && releasedBinary(*report.BinaryPath, currentVersion) {
			report.NextAction = "This release is recorded as a build from source. Run `reconc install-cli` to correct that, then `reconc update` again."
		}
		return report, nil
	}
	if *diagnostic.Owner != ManagerDirect || !diagnostic.ReceiptValid {
		report.Status = LifecycleRefused
		report.NextAction = "A valid direct-install receipt is required; run `reconc doctor --global`."
		return report, nil
	}
	requestedChannel, channelErr := selectedChannel(request)
	if channelErr != nil {
		report.Status = LifecycleRefused
		report.NextAction = channelErr.Error()
		return report, nil
	}
	observe.pass(UpdatePhaseInstallation, installationPhaseDetail(diagnostic))
	observe.start(UpdatePhaseRelease)
	release, err := selectRelease(ctx, request)
	if err != nil {
		report.Status = LifecycleFailed
		report.Checks = append(report.Checks, DiagnosticCheck{
			Name: "release-selection", Status: "fail", Detail: err.Error(),
		})
		report.NextAction = "Correct the release selection or trust failure, then rerun the update."
		return report, nil
	}
	observe.pass(UpdatePhaseRelease, releasePhaseDetail(release))
	target := release.manifest.Version
	report.TargetVersion = &target
	report.Channel = &requestedChannel
	comparison, err := compareVersionStrings(currentVersion, target)
	if err != nil {
		report.Status = LifecycleFailed
		report.NextAction = err.Error()
		return report, nil
	}
	observe.start(UpdatePhaseSkill)
	paths, receiptErr := resolveReceiptPaths()
	if receiptErr != nil {
		report.Status = LifecycleFailed
		report.NextAction = receiptErr.Error()
		return report, nil
	}
	receipt, receiptErr := loadReceiptFile(paths.receipt)
	if receiptErr != nil {
		report.Status = LifecycleFailed
		report.NextAction = "Read the direct-install receipt before comparing component identity: " + receiptErr.Error()
		return report, nil
	}
	skill, targetSkill, skillArchive, skillErr := inspectSelectedSkill(ctx, release, receipt)
	if skillErr != nil {
		report.Status = LifecycleFailed
		report.Checks = append(report.Checks, DiagnosticCheck{Name: "selected-skill", Status: "fail", Detail: skillErr.Error()})
		report.NextAction = "Verify the selected release skill assets, then rerun the update."
		return report, nil
	}
	report.Skill = skill
	observe.pass(UpdatePhaseSkill, skill.State.Describe())
	binaryCurrent := comparison == 0 && receipt.ArtifactSHA256 == release.asset.SHA256
	if comparison > 0 && !request.AllowDowngrade {
		report.Status = LifecycleRefused
		report.NextAction = "Rerun with `--allow-downgrade` to authorize the selected downgrade."
		return report, nil
	}
	if comparison > 0 {
		if err := downgradeKeepsReceiptReadable(target); err != nil {
			report.Status = LifecycleRefused
			report.NextAction = err.Error()
			return report, nil
		}
	}
	unownedSkill := receipt.Skill == nil && (skill.State == SkillMissing || skill.State == SkillUnmanaged)
	switch {
	case unownedSkill:
		// Update maintains only a receipt-owned skill: a no-skill installation
		// updates its binary, and its skill stays an explicit installation that
		// update proposes but never performs.
		targetSkill = nil
		replaceLifecycleCheck(report, DiagnosticCheck{Name: "skill-installation", Status: "warn", Detail: unownedSkillDetail(skill)})
		if binaryCurrent {
			report.Status = LifecycleCurrent
			report.NextAction = unownedSkillNextAction(skill)
			return report, nil
		}
	case skill.State == SkillMissing:
		if skill.Action != nil {
			report.Status = LifecycleUpdateAvailable
			report.NextAction = "Run `reconc install-cli --skill-only` explicitly before updating; the missing skill is not installed silently."
			if apply {
				report.Status = LifecycleRefused
			}
			return report, nil
		}
		report.Checks = append(report.Checks, DiagnosticCheck{Name: "selected-skill", Status: "warn", Detail: "selected release predates the portable skill bundle; only its binary can be updated"})
		if binaryCurrent {
			report.Status = LifecycleRefused
			report.NextAction = "The selected release has no verified skill bundle; its binary is current but the skill cannot be installed from it."
			return report, nil
		}
	case skill.State == SkillUnmanaged || skill.State == SkillModifiedOwned:
		report.Status = LifecycleRefused
		report.NextAction = "The skill at " + skill.Path + " was modified. Run `reconc install-cli` to keep it as it is from now on, or move it away and run `reconc install-cli --skill-only` to restore it. Then update again."
		return report, nil
	case skill.State == SkillUnavailable:
		report.Status = LifecycleRefused
		report.NextAction = "The selected release has no verified skill bundle; choose a release with the portable skill."
		return report, nil
	}
	if binaryCurrent && targetSkill != nil {
		embedded, err := skillbundle.BuildManifest()
		if err != nil || embedded.Digest != targetSkill.ManifestDigest {
			report.Status = LifecycleFailed
			report.NextAction = "The selected skill bundle does not match the current binary's embedded skill; verify the selected release."
			return report, nil
		}
	}
	if binaryCurrent && skill.State == SkillCurrent {
		report.Status = LifecycleCurrent
		report.NextAction = "Global Reconc and its owned skill match the selected release."
		return report, nil
	}
	report.Status = LifecycleUpdateAvailable
	if !binaryCurrent {
		report.Actions = []DiagnosticAction{{
			Kind: "direct-update", Command: updateCommand(request),
			Detail: fmt.Sprintf("replace the receipt-owned direct binary with %s", target),
		}}
	}
	report.NextAction = "Run `" + updateCommand(request) + "` to apply the verified update."
	if !apply {
		return report, nil
	}
	if binaryCurrent {
		return applyOwnedSkillUpdate(ctx, report, release, targetSkill, skillArchive, observe)
	}
	return applyDirectUpdate(ctx, report, release, targetSkill, skillArchive, observe)
}

// unownedSkillDetail states a no-skill installation's skill and the explicit
// step that installs it.
func unownedSkillDetail(skill *SkillUpdateReport) string {
	switch {
	case skill.State == SkillUnmanaged:
		return "a skill directory exists without receipt ownership at " + skill.Path +
			" and stays unchanged; move it aside, then run `reconc install-cli --skill-only` to install the owned skill"
	case skill.Action != nil:
		return "no receipt-owned portable skill; run `reconc install-cli --skill-only` to install it, update never installs it"
	default:
		return "no receipt-owned portable skill, and the selected release ships no skill bundle"
	}
}

func unownedSkillNextAction(skill *SkillUpdateReport) string {
	switch {
	case skill.State == SkillUnmanaged:
		return "Move the skill directory at " + skill.Path + " aside, then run `reconc install-cli --skill-only` to install the owned skill."
	case skill.Action != nil:
		return "Run `reconc install-cli --skill-only` to install the portable skill; update never installs it."
	default:
		return "Global Reconc matches the selected release, which ships no portable skill."
	}
}

// replaceLifecycleCheck replaces the check of the same name, or appends it.
func replaceLifecycleCheck(report *LifecycleReport, check DiagnosticCheck) {
	for index := range report.Checks {
		if report.Checks[index].Name == check.Name {
			report.Checks[index] = check
			return
		}
	}
	report.Checks = append(report.Checks, check)
}

func applyDirectUpdate(ctx context.Context, report *LifecycleReport, release selectedRelease, targetSkill *SkillReceipt, skillArchive ReleaseAsset, observe updateObserver) (*LifecycleReport, error) {
	paths, err := resolveReceiptPaths()
	if err != nil {
		return nil, err
	}
	targetPath := ""
	mutationCommitted := false
	rollbackFailed := false
	var installed, replaced *Receipt
	err = func() error {
		prepared, err := loadReceiptFile(paths.receipt)
		if err != nil {
			return err
		}
		if prepared.Manager != ManagerDirect {
			return errors.New("direct installation ownership changed before update")
		}
		targetPath = prepared.BinaryPath
		// The candidate is downloaded and smoke-tested before the
		// exclusive installation lock, so doctor, install, and hook commands
		// that read the receipt are not blocked for the network and
		// verification time. Every check that guards publication runs again
		// under the lock against the installation this candidate was prepared
		// for.
		return withPrivateTemporaryBinary(filepath.Dir(targetPath), ".reconc-update-*.candidate", func(candidatePath string) error {
			observe.start(UpdatePhaseDownload)
			var skillFiles []skillbundle.File
			if targetSkill != nil && report.Skill.State == SkillStaleOwned {
				files, err := loadSelectedSkillFiles(ctx, release, targetSkill, skillArchive)
				if err != nil {
					return err
				}
				skillFiles = files
			}
			if err := beforeDirectUpdatePhase("materialize"); err != nil {
				return err
			}
			candidateProvenance, err := materializeCandidate(ctx, release, candidatePath, observe)
			if err != nil {
				return err
			}
			observe.passBytes(UpdatePhaseDownload, "SHA-256 verified", release.asset.Size)
			if err := beforeDirectUpdatePhase("smoke"); err != nil {
				return err
			}
			observe.start(UpdatePhaseSmokeTest)
			if err := smokeCandidate(ctx, candidatePath, release.manifest.Version); err != nil {
				return err
			}
			if targetSkill != nil {
				if err := verifyCandidateSkillManifest(ctx, candidatePath, targetSkill); err != nil {
					return err
				}
			}
			observe.pass(UpdatePhaseSmokeTest, "reconc "+release.manifest.Version+" runs")
			return withReceiptLock(paths, func() (resultErr error) {
				receiptSnapshot, err := loadReceiptSnapshot(paths.receipt)
				if err != nil {
					return err
				}
				receipt := receiptSnapshot.receipt
				if receipt.Manager != ManagerDirect {
					return errors.New("direct installation ownership changed before update")
				}
				if receipt.ReceiptDigest != prepared.ReceiptDigest || !samePath(receipt.BinaryPath, targetPath) {
					return errors.New("direct installation changed while the update was prepared; rerun the update")
				}
				var skill *skillInstallation
				if targetSkill != nil {
					if receipt.Skill == nil || !samePath(receipt.Skill.Path, targetSkill.Path) {
						return errors.New("owned skill changed before direct update")
					}
					if report.Skill.State == SkillStaleOwned {
						skill, err = prepareSkillInstallationPayload(targetSkill.Path, receipt, targetSkill, skillFiles)
						if skill != nil {
							defer func() { resultErr = errors.Join(resultErr, skill.cleanup()) }()
						}
						if err != nil {
							return err
						}
					} else if err := verifySkillTree(receipt.Skill.Path, receipt.Skill.Files); err != nil {
						return fmt.Errorf("owned skill changed before direct update: %w", err)
					}
				}
				backup, err := captureBinaryBackup(receipt.BinaryPath)
				if err != nil {
					return err
				}
				return withCapturedBinaryBackup(backup, func(backup *binaryBackup) error {
					binaryPublished := false
					var publishedIdentity os.FileInfo
					rollback := func(cause error) error {
						if skill != nil {
							cause = skill.rollback(cause)
							if err := verifySkillTree(skill.target, skill.previous.Files); err != nil {
								rollbackFailed = true
							}
						}
						if !binaryPublished {
							return cause
						}
						if publishedIdentity == nil {
							backup.retain = true
							rollbackFailed = true
							return errors.Join(cause, fmt.Errorf("published binary identity unavailable; retain previous binary at %s", backup.path))
						}
						expected := &binaryBackup{exists: true, identity: publishedIdentity, digest: release.asset.SHA256}
						if _, err := publishBinaryFromFileIfCurrent(receipt.BinaryPath, backup.path, backup.mode, expected); err != nil {
							backup.retain = true
							rollbackFailed = true
							return errors.Join(cause, fmt.Errorf("restore previous binary from %s: %w", backup.path, err))
						}
						if digest, err := fileSHA256(receipt.BinaryPath); err != nil || digest != backup.digest {
							backup.retain = true
							rollbackFailed = true
							return errors.Join(cause, fmt.Errorf("verify restored binary from %s: %w", backup.path, err))
						}
						return cause
					}
					if !backup.exists || backup.digest != receipt.ArtifactSHA256 {
						return errors.New("direct installation changed before update")
					}
					if err := validateReceiptSnapshot(paths.receipt, receiptSnapshot); err != nil {
						return err
					}
					if err := beforeDirectUpdatePhase("publication"); err != nil {
						return err
					}
					observe.start(UpdatePhasePublish)
					publication, err := publishBinaryFromFileIfCurrent(targetPath, candidatePath, 0o755, backup)
					if err != nil {
						if errors.Is(err, atomicfile.ErrCurrentChanged) {
							return err
						}
						if publication.Outcome != atomicfile.PublicationNotPublished {
							binaryPublished = true
						}
						return rollback(fmt.Errorf("publish update: %w", err))
					}
					binaryPublished = true
					publishedIdentity, err = os.Lstat(targetPath)
					if err != nil || !publishedIdentity.Mode().IsRegular() || publishedIdentity.Mode()&os.ModeSymlink != 0 {
						return rollback(errors.Join(errors.New("published binary identity unavailable"), err))
					}
					updatedDigest, err := fileSHA256(targetPath)
					if err != nil || updatedDigest != release.asset.SHA256 {
						return rollback(errors.New("published update checksum verification failed"))
					}
					// The published bytes match the release digest, so they carry
					// the provenance already verified on the candidate.
					provenance := candidateProvenance
					input := ReceiptInput{
						Manager: ManagerDirect, Channel: channelForRelease(release),
						Version: release.manifest.Version, SourceRepository: releaseRepository,
						ReleaseTag: &release.manifest.Tag, ArtifactName: release.asset.Name,
						ArtifactSHA256: release.asset.SHA256, BinaryPath: receipt.BinaryPath,
						GOOS: provenance.GOOS, GOARCH: provenance.GOARCH,
						SourceDigest: provenance.SourceDigest, ProvenanceState: ProvenanceEmbeddedVerified,
						InstalledAt: time.Now().UTC(),
					}
					input.Skill = targetSkill
					updatedReceipt, err := NewReceipt(input)
					if err != nil {
						return rollback(err)
					}
					if err := validateReceiptSnapshot(paths.receipt, receiptSnapshot); err != nil {
						return rollback(err)
					}
					if skill != nil {
						if err := skill.publish(); err != nil {
							return rollback(err)
						}
						if err := beforeSkillReceiptPublish(paths.receipt); err != nil {
							return rollback(err)
						}
					} else if targetSkill != nil {
						if err := verifySkillTree(targetSkill.Path, targetSkill.Files); err != nil {
							return rollback(err)
						}
					}
					if err := validateReceiptSnapshot(paths.receipt, receiptSnapshot); err != nil {
						return rollback(err)
					}
					if _, err := writeReceiptUnlocked(paths.receipt, updatedReceipt); err != nil {
						return rollback(err)
					}
					if skill != nil {
						skill.committed = true
					}
					mutationCommitted = true
					installed, replaced = updatedReceipt, receipt
					return nil
				})
			})
		})
	}()
	if err != nil {
		report.Status = LifecycleFailed
		report.Changed = mutationCommitted || rollbackFailed
		report.Checks = append(report.Checks, DiagnosticCheck{
			Name: "direct-update", Status: "fail", Detail: err.Error(),
		})
		report.NextAction = "Inspect the binary, skill, receipt, and any retained backup before retrying the failed update."
		return report, nil
	}
	removeInterrupted(paths, installed, replaced)
	if targetSkill != nil {
		observe.pass(UpdatePhasePublish, "binary, skill and receipt")
	} else {
		observe.pass(UpdatePhasePublish, "binary and receipt")
	}
	report.Status = LifecycleUpdated
	report.Changed = true
	if report.Skill != nil && targetSkill != nil {
		report.Skill.State = SkillCurrent
		report.Skill.InstalledManifestDigest = stringPointer(targetSkill.ManifestDigest)
	}
	report.BinaryPath = &targetPath
	report.Checks = append(report.Checks, DiagnosticCheck{
		Name: "direct-update", Status: "pass",
		Detail: fmt.Sprintf("published %s with verified signature and checksum", release.manifest.Version),
	})
	report.NextAction = "Run `reconc hook install --outdated .` in each repository to renew its hooks; `reconc doctor --global` verifies the installation."
	return report, nil
}

func smokeCandidate(ctx context.Context, candidate string, version string) error {
	output, err := boundedexec.CombinedOutput(lifecycleCommand(ctx, candidate, "--version"), maxLifecycleCommandOutput)
	if err != nil {
		return fmt.Errorf("candidate smoke test failed: %w", err)
	}
	if strings.TrimSpace(string(output)) != "reconc "+version {
		return fmt.Errorf("candidate smoke test returned unexpected version %q", strings.TrimSpace(string(output)))
	}
	return nil
}

func updateCommand(request UpdateRequest) string {
	command := "reconc update"
	if strings.TrimSpace(request.Version) != "" {
		command += " --version " + request.Version
	}
	if strings.TrimSpace(request.FromDir) != "" {
		command += " --from-dir " + quote(request.FromDir)
	}
	if request.AllowDowngrade {
		command += " --allow-downgrade"
	}
	return command
}

// minimumReceiptReaderVersion is the first published release that reads
// receipt format ReceiptFormatVersion (introduced in reconc-v0.10.0). The
// running binary rewrites the receipt in that format after a downgrade, so an
// older target would reject its own receipt and lose doctor, update and
// uninstall.
const minimumReceiptReaderVersion = "0.10.0"

func downgradeKeepsReceiptReadable(target string) error {
	comparison, err := compareVersionStrings(target, minimumReceiptReaderVersion)
	if err != nil {
		return err
	}
	if comparison < 0 {
		return fmt.Errorf("reconc %s cannot read the format %s installation receipt this update would leave; downgrade at most to %s, or install %s with its own installer after `reconc uninstall`", target, ReceiptFormatVersion, minimumReceiptReaderVersion, target)
	}
	return nil
}

func compareVersionStrings(current string, target string) (int, error) {
	left, err := parseSemanticVersion(current)
	if err != nil {
		return 0, fmt.Errorf("running version cannot participate in update ordering: %w", err)
	}
	right, err := parseSemanticVersion(target)
	if err != nil {
		return 0, err
	}
	return compareSemanticVersions(left, right), nil
}

func channelForRelease(release selectedRelease) Channel {
	if release.channel != "" {
		return release.channel
	}
	return ChannelStable
}
