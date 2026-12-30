package agentsession

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/retention"
)

func agentMemoryProjectKeyInProjects(projectsRoot, raw string) (string, bool) {
	if raw == "" || !filepath.IsAbs(raw) {
		return "", false
	}
	resolvedRoot, err := pathidentity.ResolveExisting(projectsRoot)
	if err != nil {
		return "", false
	}
	resolved, err := pathidentity.ResolveProspective(filepath.Clean(raw))
	if err != nil {
		return "", false
	}
	return agentMemoryProjectKey(resolvedRoot, resolved)
}

func claudeConfigRoot() (string, bool) {
	if configured := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); configured != "" {
		if !filepath.IsAbs(configured) {
			return "", false
		}
		return filepath.Clean(configured), true
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", false
	}
	return filepath.Join(home, ".claude"), true
}

// agentMemoryProjectKey returns the one project-key segment for a file
// strictly below <projectsRoot>/<project>/memory.
func agentMemoryProjectKey(projectsRoot, cleaned string) (string, bool) {
	rel, err := filepath.Rel(projectsRoot, cleaned)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 3 || parts[0] == "" || parts[0] == "." || parts[1] != "memory" {
		return "", false
	}
	return parts[0], true
}

type claudeProjectKeyMatcher struct {
	exact map[string]bool
	roots []string
}

func (matcher claudeProjectKeyMatcher) allows(projectKey string) bool {
	if matcher.exact[projectKey] {
		return true
	}
	for _, root := range matcher.roots {
		if claudeProjectKeyMatchesFilesystemAliases(root, projectKey) {
			return true
		}
	}
	return false
}

func (matcher *claudeProjectKeyMatcher) addRoot(root string) {
	if matcher.exact == nil {
		matcher.exact = map[string]bool{}
	}
	root = retention.CanonicalizePathCase(root)
	aliases, err := pathidentity.ExistingAliases(root)
	if err != nil {
		addClaudeProjectKey(matcher.exact, root)
		return
	}
	for _, alias := range aliases {
		addClaudeProjectKey(matcher.exact, alias)
	}
	resolved, err := pathidentity.ResolveExisting(root)
	if err == nil {
		for _, existing := range matcher.roots {
			if existing == resolved {
				return
			}
		}
		matcher.roots = append(matcher.roots, resolved)
	}
}

func expectedClaudeProjectKeys(repoRoot string) claudeProjectKeyMatcher {
	return expectedClaudeProjectKeysWithCommonDir(repoRoot, resolveGitCommonDir)
}

func expectedClaudeProjectKeysWithCommonDir(repoRoot string, commonDirFor func(string) (string, bool)) claudeProjectKeyMatcher {
	matcher := claudeProjectKeyMatcher{exact: map[string]bool{}}
	if root, err := filepath.Abs(repoRoot); err == nil {
		matcher.addRoot(root)
		if gitInfo, gitErr := os.Stat(filepath.Join(root, ".git")); gitErr == nil && gitInfo.IsDir() {
			return matcher
		}
	}
	// Claude shares project memory across Git worktrees. The common Git
	// directory identifies the primary worktree without allowing any unrelated
	// ~/.claude/projects entry.
	if common, ok := commonDirFor(repoRoot); ok {
		common = filepath.Clean(common)
		if !filepath.IsAbs(common) {
			common = filepath.Join(repoRoot, common)
		}
		if filepath.Base(common) == ".git" {
			matcher.addRoot(filepath.Dir(common))
		}
	}
	return matcher
}

func resolveGitCommonDir(repoRoot string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), boundedWait(gitInspectionTimeout))
	defer cancel()
	command := gitexec.CommandContext(ctx, repoRoot, nil, "rev-parse", "--git-common-dir")
	output, err := boundedexec.Output(command, maxGitControlFileBytes)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(output)), true
}

func addClaudeProjectKey(keys map[string]bool, root string) {
	keys[claudeProjectKey(root)] = true
	if !strings.HasPrefix(root, string(filepath.Separator)+"private"+string(filepath.Separator)) {
		return
	}
	alias := strings.TrimPrefix(root, string(filepath.Separator)+"private")
	rootInfo, rootErr := os.Stat(root)
	aliasInfo, aliasErr := os.Stat(alias)
	if rootErr == nil && aliasErr == nil && os.SameFile(rootInfo, aliasInfo) {
		keys[claudeProjectKey(alias)] = true
	}
}

func claudeProjectKey(repoRoot string) string {
	var key strings.Builder
	for _, character := range filepath.ToSlash(filepath.Clean(repoRoot)) {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '-' {
			key.WriteRune(character)
		} else {
			key.WriteByte('-')
		}
	}
	return key.String()
}

// withoutAgentMemoryPaths returns paths minus every agent-memory target, every write
// into the Claude Code session scratchpad of this project, and every plan file of
// Claude Code. They are host-owned agent runtime state outside the repository, not
// repository writes.
func withoutAgentMemoryPaths(repoRoot string, paths []string) []string {
	if strings.TrimSpace(repoRoot) == "" {
		return append([]string(nil), paths...)
	}
	var matcher claudeProjectKeyMatcher
	loaded := false
	projectKeys := func() claudeProjectKeyMatcher {
		if !loaded {
			matcher = expectedClaudeProjectKeys(repoRoot)
			loaded = true
		}
		return matcher
	}
	paths = filterClaudeScratchpadPaths(repoRoot, paths, projectKeys)
	configRoot, configOK := claudeConfigRoot()
	if !configOK {
		return append([]string(nil), paths...)
	}
	paths = slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return claudePlanFile(configRoot, path) })
	projectsRoot := filepath.Join(configRoot, "projects")
	return filterAgentMemoryPaths(projectsRoot, paths, projectKeys)
}

// claudePlanFile reports a Markdown file directly in the directory where plan mode
// keeps its plans. The names of plans tell no project.
func claudePlanFile(configRoot, raw string) bool {
	if !filepath.IsAbs(raw) || filepath.Ext(raw) != ".md" {
		return false
	}
	plans, err := pathidentity.ResolveProspective(filepath.Join(configRoot, "plans"))
	if err != nil {
		return false
	}
	resolved, err := pathidentity.ResolveProspective(filepath.Clean(raw))
	return err == nil && filepath.Dir(resolved) == plans && filepath.Ext(resolved) == ".md"
}

// filterClaudeScratchpadPaths drops writes into
// <temp>/claude-<uid>/<project-key>/<session>/scratchpad/... when the project
// key names this repository. The check runs on the symlink-resolved target, so
// a link inside the scratchpad cannot carry a repository write past the policy.
func filterClaudeScratchpadPaths(repoRoot string, paths []string, projectKeys func() claudeProjectKeyMatcher) []string {
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if projectKey, ok := claudeScratchpadProjectKey(repoRoot, path); ok && projectKeys().allows(projectKey) {
			continue
		}
		out = append(out, path)
	}
	return out
}

func claudeScratchpadProjectKey(repoRoot, raw string) (string, bool) {
	if raw == "" || !filepath.IsAbs(raw) || os.Getuid() < 0 {
		return "", false
	}
	resolved, err := pathidentity.ResolveProspective(filepath.Clean(raw))
	if err != nil {
		return "", false
	}
	if root, rootErr := pathidentity.ResolveExisting(repoRoot); rootErr != nil {
		return "", false
	} else if rel, relErr := filepath.Rel(root, resolved); relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	owner := "claude-" + strconv.Itoa(os.Getuid())
	parts := strings.Split(filepath.ToSlash(resolved), "/")
	for index := 0; index+4 < len(parts); index++ {
		if parts[index] == owner && parts[index+1] != "" && parts[index+2] != "" && parts[index+3] == "scratchpad" {
			return parts[index+1], true
		}
	}
	return "", false
}

func filterAgentMemoryPaths(projectsRoot string, paths []string, loadProjectKeys func() claudeProjectKeyMatcher) []string {
	out := make([]string, 0, len(paths))
	var allowedProjectKeys claudeProjectKeyMatcher
	loadedProjectKeys := false
	for _, path := range paths {
		projectKey, candidate := agentMemoryProjectKeyInProjects(projectsRoot, path)
		if !candidate {
			out = append(out, path)
			continue
		}
		if !loadedProjectKeys {
			allowedProjectKeys = loadProjectKeys()
			loadedProjectKeys = true
		}
		if allowedProjectKeys.allows(projectKey) {
			continue
		}
		out = append(out, path)
	}
	return out
}
