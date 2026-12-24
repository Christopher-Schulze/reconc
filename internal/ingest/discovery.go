// Package ingest is the first stage of the compile pipeline. Given a
// path inside (or at) a repo, it walks up until it finds a reconc
// "policy marker" and returns a DiscoveryResult describing what was
// found and what is missing.
//
// Policy markers (any of which makes a directory count as a repo root):
//
//   - AGENTS.md
//   - start.md
//   - CLAUDE.md (legacy, still recognized)
//   - .reconc.yml / .reconc.yaml
//   - policies/*.yml or policies/*.yaml
//
// Discovery is pure: no network, no global state, no mutation. It is
// the same predicate all CLI commands agree on so doctor, compile,
// check, ci, explain, fix, etc. all land on the same repo root.
package ingest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
)

// ConfigCandidates is the accepted compiler-config filenames (preferred
// first). A repo may have at most one; multiple triggers a warning.
var ConfigCandidates = []string{".reconc.yml", ".reconc.yaml"}

// DefaultPolicyGlobs is the list of glob patterns scanned for additional
// policy fragment files beneath the discovered repo root.
var DefaultPolicyGlobs = []string{"policies/*.yml", "policies/*.yaml"}

// LockfilePath is the repo-relative path where the compiled lockfile lives.
const LockfilePath = ".reconc/policy.lock.json"

const (
	lockfileMissingWarning        = "compiled lockfile not found at " + LockfilePath
	policyFragmentsMissingWarning = "no policy fragments discovered under policies/*.yml or policies/*.yaml"
)

// NotableWarnings leaves out what is normal for a repository whose rules all
// stand in its configuration. A person who reads it with every command would
// overlook the others.
func NotableWarnings(warnings []string) []string {
	return slices.DeleteFunc(slices.Clone(warnings), func(warning string) bool { return warning == policyFragmentsMissingWarning })
}

// DiscoveryResult is the full discovery outcome.
//
// Pointer fields are nil when the corresponding marker was not found;
// this distinguishes "not present" from "present but empty".
type DiscoveryResult struct {
	// StartPath is the absolute path discovery was initiated from.
	StartPath string `json:"start_path"`
	// RepoRoot is the nearest ancestor directory containing a policy
	// marker (or the original start path if nothing was found).
	RepoRoot string `json:"repo_root"`
	// Discovered is true when at least one policy marker was located.
	Discovered bool `json:"discovered"`
	// ClaudePath, AgentsPath, StartMDPath, ConfigPath are repo-relative
	// (or nil if not present).
	ClaudePath   *string `json:"claude_path,omitempty"`
	AgentsPath   *string `json:"agents_path,omitempty"`
	StartMDPath  *string `json:"start_md_path,omitempty"`
	ConfigPath   *string `json:"config_path,omitempty"`
	LockfilePath *string `json:"lockfile_path,omitempty"`

	// ConfigCandidates lists every compiler-config file actually present
	// (in ConfigCandidates order). Multiple = warning.
	ConfigCandidates []string `json:"config_candidates"`

	// PolicyPaths lists every fragment file matched by DefaultPolicyGlobs.
	PolicyPaths []string `json:"policy_paths"`

	// Warnings surfaces actionable drift (missing lockfile, missing
	// policy fragments, multiple config files, etc.) without failing.
	Warnings []string `json:"warnings"`
}

// DiscoverPolicyRepo walks up from startPath until a policy marker is
// found, or the root of the Git repository or of the filesystem is reached.
// Above the root of a linked worktree or submodule only a directory with a
// policy of its own counts, not one that merely has an entry document.
//
// Returns (result, nil) when discovery succeeds (even if Discovered is
// false). Returns (zero, error) only for IO-level failures where
// discovery could not even be attempted (e.g. startPath does not exist).
func DiscoverPolicyRepo(startPath string) (DiscoveryResult, error) {
	return DiscoverPolicyRepoWithContext(context.Background(), startPath)
}

// DiscoverPolicyRepoWithContext walks up from startPath while honoring the
// caller lifecycle between each bounded directory inspection.
func DiscoverPolicyRepoWithContext(ctx context.Context, startPath string) (DiscoveryResult, error) {
	return discoverPolicyRepo(ctx, startPath, false)
}

// DiscoverGoverningPolicyRepo also looks above the root of a Git repository. A
// global hook uses it: a clone inside a governed workspace is governed as well.
func DiscoverGoverningPolicyRepo(startPath string) (DiscoveryResult, error) {
	return discoverPolicyRepo(context.Background(), startPath, true)
}

func discoverPolicyRepo(ctx context.Context, startPath string, aboveRepository bool) (DiscoveryResult, error) {
	if ctx == nil {
		return DiscoveryResult{}, context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return DiscoveryResult{}, err
	}
	abs, err := filepath.Abs(startPath)
	if err != nil {
		return DiscoveryResult{}, fmt.Errorf("resolve start path: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return DiscoveryResult{}, fmt.Errorf("start path not found: %s: %w", abs, err)
	}
	cursor := abs
	if !info.IsDir() {
		cursor = filepath.Dir(abs)
	}
	fallbackRoot := cursor

	aboveCheckout := false
	for {
		if err := ctx.Err(); err != nil {
			return DiscoveryResult{}, err
		}
		result, found, inspectErr := inspectDirectoryWithContext(ctx, cursor, abs)
		if inspectErr != nil {
			return DiscoveryResult{}, inspectErr
		}
		if found && (!aboveCheckout || result.hasPolicy()) {
			return result, nil
		}
		parent := filepath.Dir(cursor)
		git, gitErr := os.Lstat(filepath.Join(cursor, ".git"))
		aboveCheckout = aboveCheckout || gitErr == nil
		if parent == cursor || gitErr == nil && git.IsDir() && !aboveRepository {
			// No marker up to the root of the repository or filesystem.
			return DiscoveryResult{
				StartPath:        abs,
				RepoRoot:         fallbackRoot,
				Discovered:       false,
				ConfigCandidates: []string{},
				PolicyPaths:      []string{},
				Warnings: []string{
					"no CLAUDE.md, AGENTS.md, start.md, compiler config, or policy fragments found while searching parent directories",
				},
			}, nil
		}
		cursor = parent
	}
}

// hasPolicy reports whether the directory has more than an entry document.
func (d DiscoveryResult) hasPolicy() bool {
	return len(d.ConfigCandidates) > 0 || len(d.PolicyPaths) > 0 || d.LockfilePath != nil
}

func inspectDirectoryWithContext(ctx context.Context, dir, originalStart string) (DiscoveryResult, bool, error) {
	if err := ctx.Err(); err != nil {
		return DiscoveryResult{}, false, err
	}
	claude := entryDocument(dir, "CLAUDE.md")
	agents := entryDocument(dir, "AGENTS.md")
	startMD := entryDocument(dir, "start.md")

	configs := []string{}
	for _, name := range ConfigCandidates {
		if isRegularFile(filepath.Join(dir, name)) {
			configs = append(configs, name)
		}
	}

	policies, err := listPolicyFragmentsWithContext(ctx, dir)
	if err != nil {
		return DiscoveryResult{}, false, fmt.Errorf("enumerate policy fragments in %s: %w", dir, err)
	}
	if err := ctx.Err(); err != nil {
		return DiscoveryResult{}, false, err
	}

	hasMarker := claude != nil || agents != nil || startMD != nil ||
		len(configs) > 0 || len(policies) > 0
	if !hasMarker {
		return DiscoveryResult{}, false, nil
	}

	lockfile := filepath.Join(dir, LockfilePath)
	var lockfilePath *string
	if isRegularFile(lockfile) {
		p := LockfilePath
		lockfilePath = &p
	}

	warnings := []string{}
	if len(configs) > 1 {
		warnings = append(warnings, "multiple compiler config files found; using .reconc.yml precedence")
	}
	if claude == nil && agents == nil && startMD == nil {
		warnings = append(warnings, "no CLAUDE.md / AGENTS.md / start.md entry file found; compiling config and policy fragments only")
	}
	if len(policies) == 0 {
		warnings = append(warnings, policyFragmentsMissingWarning)
	}
	if lockfilePath == nil {
		warnings = append(warnings, lockfileMissingWarning)
	}

	var preferredConfig *string
	if len(configs) > 0 {
		c := configs[0]
		preferredConfig = &c
	}

	return DiscoveryResult{
		StartPath:        originalStart,
		RepoRoot:         dir,
		Discovered:       true,
		ClaudePath:       claude,
		AgentsPath:       agents,
		StartMDPath:      startMD,
		ConfigPath:       preferredConfig,
		ConfigCandidates: configs,
		PolicyPaths:      policies,
		LockfilePath:     lockfilePath,
		Warnings:         warnings,
	}, true, nil
}

// AfterCompiledLockfilePublication returns an independent post-publication
// discovery snapshot. It marks only the canonical lockfile condition present
// and removes only the exact warning owned by that condition.
func (d DiscoveryResult) AfterCompiledLockfilePublication() DiscoveryResult {
	out := d
	out.ClaudePath = cloneOptionalString(d.ClaudePath)
	out.AgentsPath = cloneOptionalString(d.AgentsPath)
	out.StartMDPath = cloneOptionalString(d.StartMDPath)
	out.ConfigPath = cloneOptionalString(d.ConfigPath)
	out.ConfigCandidates = cloneStringSlice(d.ConfigCandidates)
	out.PolicyPaths = cloneStringSlice(d.PolicyPaths)
	out.Warnings = make([]string, 0, len(d.Warnings))
	for _, warning := range d.Warnings {
		if warning != lockfileMissingWarning {
			out.Warnings = append(out.Warnings, warning)
		}
	}
	lockfilePath := LockfilePath
	out.LockfilePath = &lockfilePath
	return out
}

func cloneOptionalString(value *string) *string {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneStringSlice(values []string) []string {
	if values == nil {
		return nil
	}
	return append(make([]string, 0, len(values)), values...)
}

// filepathIfRegular returns a pointer to name (not a full path) when the
// file exists and is regular; nil otherwise. The returned string is
// repo-relative by convention so callers can render it without leaking
// the absolute path.
func entryDocument(dir, name string) *string {
	if EntryDocumentAlias(dir, name) {
		return nil
	}
	return filepathIfRegular(dir, name)
}

// EntryDocumentAlias reports whether an entry document of dir is a symlink to
// another entry document next to it. Its content is read there, so the link
// itself is no policy source. Any other symlink stays an error for its reader.
func EntryDocumentAlias(dir, name string) bool {
	info, err := os.Lstat(filepath.Join(dir, name))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return false
	}
	target, err := os.Readlink(filepath.Join(dir, name))
	if err != nil {
		return false
	}
	target = filepath.Clean(target)
	if target == name || target != "CLAUDE.md" && target != "AGENTS.md" && target != "start.md" {
		return false
	}
	resolved, err := os.Lstat(filepath.Join(dir, target))
	return err == nil && resolved.Mode().IsRegular()
}

func filepathIfRegular(dir, name string) *string {
	if isRegularFile(filepath.Join(dir, name)) {
		out := name
		return &out
	}
	return nil
}

// isRegularFile reports whether path exists and is a regular file.
func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular()
}

// listPolicyFragmentsWithContext returns the repo-relative (POSIX-style) paths
// of every regular file matching DefaultPolicyGlobs under dir. Sorted for
// deterministic output and bounded by the caller context between filesystem
// operations; the patterns share one listing of their directory.
func listPolicyFragmentsWithContext(ctx context.Context, dir string) ([]string, error) {
	if ctx == nil {
		return nil, context.Canceled
	}
	expanded, err := boundedPolicyGlobsWithContext(ctx, dir, DefaultPolicyGlobs)
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	for _, matches := range expanded {
		for _, m := range matches {
			rel, err := filepath.Rel(dir, m)
			if err != nil {
				continue
			}
			seen[filepath.ToSlash(rel)] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}
