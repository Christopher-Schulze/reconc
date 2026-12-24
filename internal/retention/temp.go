package retention

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/jsonl"
	"reconc.dev/reconc/internal/privatefs"
	"reconc.dev/reconc/internal/repositorycontrol"
)

func enforceStateTotal(
	ctx context.Context,
	options Options,
	project, activeID string,
	hasActive bool,
	taintProtection taintResolutionProtection,
	report *Report,
) ClassReport {
	class := ClassReport{Name: "state-total"}
	candidates := []candidate{}
	evidenceProtected := cloneProtectedNames(taintProtection.evidenceNames)
	if hasActive {
		evidenceProtected[activeID] = true
	}
	protectedSessions := protectedSessionNames(evidenceProtected)
	protectedProofs := newestWorktreeProofs(filepath.Join(project, worktreeProofsName), options.Policy.WorktreeProofs, options.Now, report)
	// Full-command text objects and evidence chains referenced by a surviving
	// state file are bounded per session and stay outside the state total;
	// they are removed only together with the state file that owns them.
	owners, ownersKnown := sessionStateOwners(project, report)
	ownership := sessionOwnership{owners: owners, known: ownersKnown}
	dependents := map[string][]candidate{}
	stateIDs := map[string]string{}
	maxAges := map[string]time.Duration{
		"sessions": options.Policy.Sessions.MaxAge, "reports": options.Policy.Reports.MaxAge,
		"locks": options.Policy.Locks.MaxAge, "command-proofs": options.Policy.CommandProofs.MaxAge,
		"worktree-proofs":     options.Policy.WorktreeProofs.MaxAge,
		ChallengeReceiptsName: options.Policy.ChallengeReceipts.MaxAge,
		"session-baselines":   options.Policy.SessionBaselines.MaxAge,
		"session-gaps":        options.Policy.SessionGaps.MaxAge,
		"policy-decisions":    options.Policy.PolicyDecisions.MaxAge, "pre-decisions": options.Policy.PreDecisions.MaxAge,
		"evidence-taint-resolutions": options.Policy.TaintResolutions.MaxAge,
	}
	for _, dir := range []string{"sessions", "reports", "locks", "command-proofs", "worktree-proofs", ChallengeReceiptsName, "session-baselines", "session-gaps", "policy-decisions", "pre-decisions", "evidence-taint-resolutions"} {
		path := filepath.Join(project, dir)
		entries, err := boundedio.ReadDirNoSymlink(path, maxRetentionDirectoryEntries)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				report.Errors = append(report.Errors, fmt.Sprintf("read state directory %s: %v", path, err))
				return class
			}
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				report.Errors = append(report.Errors, fmt.Sprintf("stat state entry %s: %v", filepath.Join(path, entry.Name()), err))
				return class
			}
			if !info.Mode().IsRegular() {
				continue
			}
			active := hasActive && (dir == "sessions" || dir == "reports") && entry.Name() == activeID+".json"
			active = active || dir == "sessions" && (taintProtection.evidenceAll || protectedSessions[entry.Name()])
			active = active || hasActive && dir == "locks" && (entry.Name() == activeID+".lock" || entry.Name() == activeID+".stop-policy.lock")
			active = active || dir == "locks" && entry.Name() == EvidenceTaintLockName
			active = active || dir == "policy-decisions" && entry.Name() == "latest.json"
			active = active || dir == worktreeProofsName && protectedProofs[entry.Name()]
			active = active || hasActive && dir == "session-baselines" && entry.Name() == activeID+".json"
			active = active || hasActive && dir == "pre-decisions" && entry.Name() == activeID+".json"
			active = active || dir == "evidence-taint-resolutions" && (taintProtection.all || taintProtection.names[entry.Name()])
			item := candidate{
				path: filepath.Join(path, entry.Name()), name: dir + "/" + entry.Name(), size: info.Size(), mtime: info.ModTime(),
				active: active, probeLock: dir == "locks", info: info,
				expired: maxAges[dir] > 0 && options.Now.Sub(info.ModTime()) > maxAges[dir],
			}
			if dir == "sessions" {
				protectCommandText(&item, project, evidenceProtected, taintProtection.evidenceAll)
				if id, ok := commandTextSessionID(entry.Name()); ok && ownership.owns(id) {
					dependents[id] = append(dependents[id], item)
					continue
				} else if ok && ownership.known {
					item.orphaned = true
				}
				if id, ok := sessionStateID(entry.Name()); ok {
					stateIDs[item.path] = id
				}
			}
			var inspect stateArtifactInspector
			switch dir {
			case "command-proofs":
				inspect = inspectCommandProof(ctx, options)
			case "pre-decisions":
				inspect = inspectPreDecisionArtifact
			case "evidence-taint-resolutions":
				inspect = inspectTaintResolutionArtifact(options.RepoRoot)
			}
			if inspect != nil && !item.active {
				item.validate = inspect
				if err := inspect(item.path, entry.Name(), info); err != nil {
					if errors.Is(err, errExpiredStateArtifact) {
						item.expired = true
					} else {
						item.active = true
						if !errors.Is(err, errProtectedStateArtifact) {
							report.Errors = append(report.Errors, fmt.Sprintf("inspect state entry %s: %v", item.path, err))
						}
					}
				}
			}
			candidates = append(candidates, item)
			class.BytesBefore += item.size
		}
	}
	evidenceCandidates, ok := evidenceSegmentCandidates(
		filepath.Join(project, "evidence"), evidenceProtected, taintProtection.evidenceAll, report,
	)
	if !ok {
		return class
	}
	for _, item := range evidenceCandidates {
		if ownership.owns(item.name) {
			dependents[item.name] = append(dependents[item.name], item)
			continue
		}
		item.name = "evidence/" + item.name
		item.orphaned = ownership.known
		candidates = append(candidates, item)
		class.BytesBefore += item.size
	}
	class.BytesAfter = class.BytesBefore
	class.FilesKept = len(candidates)
	var protectedBytes int64
	for _, item := range candidates {
		if item.active {
			protectedBytes += item.size
		}
	}
	report.protectedStateBytes = protectedBytes
	// Class passes already reclaim expired data. If protected bytes alone fill
	// the total, deleting more recent state cannot meet the budget.
	unreachable := protectedBytes > options.Policy.StateTotalBytes
	if class.BytesAfter <= options.Policy.StateTotalBytes {
		return class
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].mtime.Equal(candidates[j].mtime) {
			return candidates[i].name < candidates[j].name
		}
		return candidates[i].mtime.Before(candidates[j].mtime)
	})
	removedOwners := []string{}
	for _, item := range candidates {
		if class.BytesAfter <= options.Policy.StateTotalBytes {
			break
		}
		if item.active || unreachable && !item.expired && !item.orphaned || !removeCandidate(item, options.DryRun, report) {
			continue
		}
		class.BytesAfter -= item.size
		class.BytesFreed += item.size
		class.FilesDeleted++
		class.FilesKept--
		if id, ok := stateIDs[item.path]; ok && ownersKnown {
			removedOwners = append(removedOwners, id)
		}
	}
	for _, id := range removedOwners {
		for _, item := range dependents[id] {
			if !removeCandidate(item, options.DryRun, report) {
				continue
			}
			class.BytesBefore += item.size
			class.BytesFreed += item.size
			class.FilesDeleted++
		}
	}
	return class
}

// pruneRepoTemps removes the temporary files that killed processes left in the
// runtime directory of the repository and in its private state directory.
func pruneRepoTemps(options Options, report *Report) ClassReport {
	class := ClassReport{Name: "abandoned-repo-temp"}
	var candidates []candidate
	for _, root := range []string{filepath.Join(options.RepoRoot, ".reconc"), ProjectDir(options.StateRoot, options.RepoRoot)} {
		found, err := abandonedTemps(root)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			report.Errors = append(report.Errors, fmt.Sprintf("walk repo temp root %s: %v", root, err))
			return class
		}
		candidates = append(candidates, found...)
	}
	return pruneExpiredCandidates(class, candidates, options.Now, options.Policy.AbandonedTempAge, options.DryRun, report)
}

func abandonedTemps(root string) ([]candidate, error) {
	var candidates []candidate
	visited := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		visited++
		if visited > maxRetentionWalkEntries {
			return fmt.Errorf("repository temporary tree exceeds %d entries", maxRetentionWalkEntries)
		}
		name := entry.Name()
		if entry.IsDir() {
			if strings.HasSuffix(name, ".build.lock") {
				info, err := entry.Info()
				if err == nil {
					item := candidate{path: path, name: name, mtime: info.ModTime(), dir: true, info: info}
					var treeErr error
					item.size, item.mtime, treeErr = treeSizeAndLatest(path, info.ModTime())
					if treeErr != nil {
						return treeErr
					}
					candidates = append(candidates, item)
				}
				return filepath.SkipDir
			}
			return nil
		}
		if !isOwnedTempName(name) {
			return nil
		}
		info, err := entry.Info()
		if err == nil {
			candidates = append(candidates, candidate{path: path, name: name, size: info.Size(), mtime: info.ModTime(), info: info})
		}
		return nil
	})
	return candidates, err
}

func pruneOwnedTempRoots(options Options, report *Report) ClassReport {
	class := ClassReport{Name: "abandoned-owned-temp"}
	entries, err := readOwnedTempDirectories(options.TempRoot, maxRetentionWalkEntries, maxRetentionDirectoryEntries)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			report.Errors = append(report.Errors, fmt.Sprintf("read temp root %s: %v", options.TempRoot, err))
		}
		return class
	}
	var candidates []candidate
	for _, entry := range entries {
		if !entry.IsDir() || !isOwnedTempRoot(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("stat owned temp %s: %v", filepath.Join(options.TempRoot, entry.Name()), err))
			return class
		}
		if !ownedByCurrentUser(info) {
			// Several people can share the temporary directory of a server.
			continue
		}
		size, latest, err := treeSizeAndLatest(filepath.Join(options.TempRoot, entry.Name()), info.ModTime())
		if errors.Is(err, fs.ErrPermission) {
			// Another user of a shared temporary directory owns it.
			continue
		}
		if err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("walk owned temp %s: %v", filepath.Join(options.TempRoot, entry.Name()), err))
			return class
		}
		candidates = append(candidates, candidate{path: filepath.Join(options.TempRoot, entry.Name()), name: entry.Name(), size: size, mtime: latest, dir: true, info: info})
	}
	return pruneExpiredCandidates(class, candidates, options.Now, options.Policy.AbandonedTempAge, options.DryRun, report)
}

func pruneExpiredCandidates(class ClassReport, candidates []candidate, now time.Time, maxAge time.Duration, dryRun bool, report *Report) ClassReport {
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].mtime.Equal(candidates[j].mtime) {
			return candidates[i].name < candidates[j].name
		}
		return candidates[i].mtime.Before(candidates[j].mtime)
	})
	for _, item := range candidates {
		class.BytesBefore += item.size
		if maxAge > 0 && now.Sub(item.mtime) > maxAge && removeCandidate(item, dryRun, report) {
			class.FilesDeleted++
			class.BytesFreed += item.size
			continue
		}
		class.FilesKept++
		class.BytesAfter += item.size
	}
	return class
}

func enforceRepoTotalContext(ctx context.Context, options Options, report *Report) ClassReport {
	class := ClassReport{Name: "repo-runtime-total"}
	bytesBefore, err := ownedRepoRuntimeBytes(options.RepoRoot)
	class.BytesBefore = bytesBefore
	class.BytesAfter = class.BytesBefore
	if err != nil {
		report.Errors = append(report.Errors, err.Error())
		return class
	}
	if class.BytesAfter <= options.Policy.RepoRuntimeBytes {
		return class
	}
	var removable []candidate
	cache := filepath.Join(options.RepoRoot, ".reconc", "cache")
	entries, err := readOwnedDirectory(cache)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		report.Errors = append(report.Errors, fmt.Sprintf("read runtime cache %s: %v", cache, err))
		return class
	}
	for _, entry := range entries {
		if entry.IsDir() || !isGeneratedBinary(entry) {
			continue
		}
		active, activeErr := generatedBinaryBuildActive(cache, entry.Name(), options.Now, options.Policy.AbandonedTempAge)
		if activeErr != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("inspect generated binary lock %s: %v", entry.Name(), activeErr))
			return class
		}
		if active {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("stat generated binary %s: %v", filepath.Join(cache, entry.Name()), err))
			return class
		}
		removable = append(removable, candidate{path: filepath.Join(cache, entry.Name()), name: entry.Name(), size: info.Size(), mtime: info.ModTime(), info: info})
	}
	base := filepath.Join(options.RepoRoot, ".reconc", "run", "decisions.jsonl")
	maintain := func(lockedLayout *jsonl.Layout) error {
		// Only the plain run-decision ring is eligible for the repo-total
		// budget. The audit ring is a hash chain with a detached head and is
		// never compacted by this generic budget.
		paths, err := jsonl.PathsOldestFirstContext(ctx, base, jsonl.MaxArchiveFiles)
		if err != nil {
			return fmt.Errorf("inspect runtime archive ring: %w", err)
		}
		for _, path := range paths {
			if path == base {
				continue
			}
			index, err := strconv.Atoi(strings.TrimPrefix(path, base+"."))
			if err != nil || index < 1 || index > jsonl.MaxArchiveFiles {
				return fmt.Errorf("runtime archive has invalid canonical index: %s", path)
			}
			info, err := os.Lstat(path)
			if err != nil {
				return fmt.Errorf("stat runtime archive %s: %w", path, err)
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return fmt.Errorf("runtime archive must be a non-symlink regular file: %s", path)
			}
			removable = append(removable, candidate{
				path: path, name: filepath.Base(path), size: info.Size(), mtime: info.ModTime(),
				jsonlArchive: index, info: info,
			})
		}
		sort.Slice(removable, func(i, j int) bool {
			if removable[i].mtime.Equal(removable[j].mtime) {
				return removable[i].name < removable[j].name
			}
			return removable[i].mtime.Before(removable[j].mtime)
		})
		for _, item := range removable {
			if class.BytesAfter <= options.Policy.RepoRuntimeBytes {
				break
			}
			if item.jsonlArchive > 0 && !options.DryRun {
				if lockedLayout == nil {
					return errors.New("runtime archive removal requires the JSONL maintenance lock")
				}
				freed, err := jsonl.RemoveArchiveWithLayout(base, item.jsonlArchive, item.info, *lockedLayout)
				if freed > 0 {
					class.BytesAfter -= freed
					class.BytesFreed += freed
					class.FilesDeleted++
				}
				if err != nil {
					return fmt.Errorf("remove runtime archive %s: %w", item.path, err)
				}
				continue
			}
			if !removeCandidate(item, options.DryRun, report) {
				continue
			}
			class.BytesAfter -= item.size
			class.BytesFreed += item.size
			class.FilesDeleted++
		}
		return nil
	}
	if options.DryRun {
		if err := maintain(nil); err != nil {
			report.Errors = append(report.Errors, err.Error())
		}
		return class
	}
	runDirectory := filepath.Dir(base)
	if _, err := os.Lstat(runDirectory); errors.Is(err, os.ErrNotExist) {
		if err := maintain(nil); err != nil {
			report.Errors = append(report.Errors, err.Error())
		}
		return class
	} else if err != nil {
		report.Errors = append(report.Errors, fmt.Sprintf("inspect runtime directory: %v", err))
		return class
	}
	err = jsonl.WithLayoutMaintenanceContext(
		ctx,
		base,
		repositorycontrol.RunDecisionLayout(base),
		nil,
		func(lockedLayout jsonl.Layout) error { return maintain(&lockedLayout) },
	)
	if err != nil {
		report.Errors = append(report.Errors, fmt.Sprintf("maintain runtime archive ring: %v", err))
	}
	return class
}

func generatedBinaryBuildActive(cacheDir, name string, now time.Time, grace time.Duration) (bool, error) {
	info, err := os.Stat(filepath.Join(cacheDir, name+".build.lock"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return now.Sub(info.ModTime()) <= grace, nil
}

func isOwnedTempName(name string) bool {
	return strings.HasSuffix(name, ".tmp") || strings.Contains(name, ".tmp.") || strings.HasPrefix(name, ".audit-jsonl-")
}

// ownedTempRoots are the directories that Reconc and its templates create below
// the shared temporary directory. A killed process leaves them behind.
var ownedTempRoots = []string{
	"reconc-proof-neg-", "reconc-proof-gocache-",
	"reconc-script-", "reconc-demo-", "reconc-hook-merge-", "reconc-sync-git-objects-",
}

var ownedByCurrentUser = privatefs.OwnedByCurrentUser

func isOwnedTempRoot(name string) bool {
	return slices.ContainsFunc(ownedTempRoots, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
}

func treeSizeAndLatest(root string, initial time.Time) (int64, time.Time, error) {
	var size int64
	latest := initial
	visited := 0
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		visited++
		if visited > maxRetentionWalkEntries {
			return fmt.Errorf("temporary tree exceeds %d entries", maxRetentionWalkEntries)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			size += info.Size()
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
		return nil
	})
	return size, latest, err
}

func ownedRepoRuntimeBytes(repoRoot string) (int64, error) {
	var total int64
	for _, base := range []string{
		filepath.Join(repoRoot, ".reconc", "audit.jsonl"),
		filepath.Join(repoRoot, ".reconc", "run", "decisions.jsonl"),
	} {
		ringBytes, _, err := jsonl.RingSize(base, jsonl.MaxArchiveFiles)
		if err != nil {
			return total, fmt.Errorf("inspect runtime JSONL %s: %w", base, err)
		}
		total += ringBytes
	}
	cacheDir := filepath.Join(repoRoot, ".reconc", "cache")
	entries, err := readOwnedDirectory(cacheDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return total, nil
		}
		return total, fmt.Errorf("read runtime cache %s: %w", cacheDir, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() && isGeneratedBinary(entry) {
			info, err := entry.Info()
			if err != nil {
				return total, fmt.Errorf("stat runtime cache entry %s: %w", filepath.Join(cacheDir, entry.Name()), err)
			}
			total += info.Size()
		}
	}
	return total, nil
}
