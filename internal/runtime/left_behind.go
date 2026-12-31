package runtime

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/lazyregexp"
)

// The bounds of one look at what a commit leaves behind.
const (
	maxNestedEntries  = 20_000
	maxEmbedSources   = 2_000
	maxEmbedDirectory = 4_096
	maxManifestBytes  = 1 << 20
)

// projectManifests mark a directory as a project of its own.
var projectManifests = []string{"go.mod", "package.json", "pyproject.toml", "setup.py", "Cargo.toml"}

// neededBehind returns the paths that no pattern of the rule names although its tests
// used them: a Git repository inside of this one, and a file that Go code embeds.
func (scope contentScope) neededBehind(paths, matched []string) []string {
	if scope.submodules == nil || len(scope.patterns) == 0 {
		return nil
	}
	root := scope.submodules.root
	var needed []string
	embeds := embedFinder{root: root, sources: map[string][]string{}}
	for _, behind := range paths {
		if slices.Contains(matched, behind) {
			continue
		}
		if directory, nested := strings.CutSuffix(behind, "/"); nested {
			if scope.holdsRuleFile(root, directory) {
				needed = append(needed, behind)
			}
			continue
		}
		if source := embeds.embeddedBy(behind); source != "" {
			if inside, err := scope.matching([]string{source}); err == nil && len(inside) > 0 {
				needed = append(needed, behind)
			}
		}
	}
	return needed
}

// holdsRuleFile reports a repository of its own with a file of the rule. A worktree of
// this repository holds other work, and a project of its own takes no part in the tests
// here unless a manifest at the root names it.
func (scope contentScope) holdsRuleFile(root, directory string) bool {
	full := filepath.Join(root, filepath.FromSlash(directory))
	if info, err := os.Lstat(filepath.Join(full, ".git")); err != nil || !info.IsDir() {
		return false
	}
	own := slices.ContainsFunc(projectManifests, func(name string) bool {
		_, err := os.Lstat(filepath.Join(full, name))
		return err == nil
	})
	if own && !namedByManifest(root, directory) {
		return false
	}
	found, seen := false, 0
	err := filepath.WalkDir(full, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if seen++; seen > maxNestedEntries {
			found = true
			return filepath.SkipAll
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return nil
		}
		inside, err := scope.matching([]string{filepath.ToSlash(relative)})
		if err != nil || len(inside) > 0 {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found || err != nil
}

// namedByManifest reports whether a manifest at the root names the directory.
func namedByManifest(root, directory string) bool {
	return slices.ContainsFunc(append([]string{"go.work"}, projectManifests...), func(name string) bool {
		body, err := boundedio.ReadRegularFile(filepath.Join(root, name), maxManifestBytes)
		return err == nil && strings.Contains(string(body), directory)
	})
}

var embedDirective = lazyregexp.New(`(?m)^//go:embed[ \t]+(.+)$`)

// embedFinder reads each directory of Go files once.
type embedFinder struct {
	root    string
	sources map[string][]string
	read    int
}

// embeddedBy returns a Go file whose go:embed names the path, or nothing.
func (finder *embedFinder) embeddedBy(behind string) string {
	for directory := path.Dir(behind); ; directory = path.Dir(directory) {
		for _, embed := range finder.of(directory) {
			source, pattern, _ := strings.Cut(embed, "\x00")
			inside := behind
			if directory != "." {
				inside = strings.TrimPrefix(behind, directory+"/")
			}
			// A pattern can name a directory with everything below it.
			for ; inside != "."; inside = path.Dir(inside) {
				if named, err := path.Match(pattern, inside); err == nil && named {
					return source
				}
			}
		}
		if directory == "." {
			return ""
		}
	}
}

func (finder *embedFinder) of(directory string) []string {
	if found, known := finder.sources[directory]; known {
		return found
	}
	finder.sources[directory] = nil
	entries, err := boundedio.ReadDirNoSymlink(filepath.Join(finder.root, filepath.FromSlash(directory)), maxEmbedDirectory)
	if err != nil {
		return nil
	}
	var found []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || finder.read >= maxEmbedSources {
			continue
		}
		finder.read++
		source := path.Join(directory, entry.Name())
		body, err := boundedio.ReadRegularFile(filepath.Join(finder.root, filepath.FromSlash(source)), maxManifestBytes)
		if err != nil {
			continue
		}
		for _, match := range embedDirective.FindAllStringSubmatch(string(body), -1) {
			for _, pattern := range strings.Fields(match[1]) {
				pattern = strings.TrimPrefix(strings.Trim(pattern, "\"`"), "all:")
				found = append(found, source+"\x00"+pattern)
			}
		}
	}
	finder.sources[directory] = found
	return found
}

// putAsideAdvice is what helps for every ordinary file that is not staged.
const putAsideAdvice = "Stage these changes, or put them aside with `git stash push --keep-index --include-untracked`."

// leftBehindAdvice says how the changes get into the commit or out of the way. Staging
// and stashing do nothing for changes inside of another repository, and Git cannot stash
// a file that it knows only by name.
func (scope contentScope) leftBehindAdvice(inputs ExecutionInputs) string {
	var advice []string
	ordinary := false
	for _, behind := range scope.unstaged {
		quoted := renderCommandLine([]string{strings.TrimSuffix(behind, "/")})
		switch {
		case strings.HasSuffix(behind, "/"):
			advice = append(advice, behind+" is a Git repository of its own, so this commit cannot hold its files. Make it a submodule, remove its .git directory and stage it, or let Git ignore it.")
		case scope.submodules != nil && scope.submodules.directory(behind):
			advice = append(advice, "The changes in the submodule "+behind+" need a commit there first, or `git -C "+quoted+" stash push --include-untracked`. Then stage "+behind+" if its commit is another one.")
		case slices.Contains(inputs.NamedOnly, behind):
			advice = append(advice, "Git knows "+behind+" only by name and cannot stash it: stage it with `git add "+quoted+"`, or forget the name with `git reset -q -- "+quoted+"`, then put it aside with `git stash push --keep-index --include-untracked`.")
		case slices.Contains(inputs.StagedOutside, behind):
			advice = append(advice, behind+" is staged, but `git commit` with a path leaves it out: commit without a path, or put it aside with `git stash push -- "+quoted+"`.")
		default:
			ordinary = true
		}
	}
	if ordinary {
		advice = append([]string{putAsideAdvice}, advice...)
	}
	if len(advice) > maxStalePathsShown {
		advice = advice[:maxStalePathsShown]
	}
	return strings.Join(advice, " ")
}

// maxLeftBehindShown bounds the paths that a passing commit names.
const maxLeftBehindShown = 5

// LeftBehindNote names what stays out of a commit although it was there when the commands
// of the rules ran. No rule asks about it, but only a person can tell whether the commit
// works without it. It is empty if nothing stays behind or nothing ran.
func (r *CheckReport) LeftBehindNote() string {
	ran := slices.ContainsFunc(r.Inputs.CommandResults, func(result CommandResult) bool { return result.Outcome == CommandOutcomeSuccess })
	if !ran {
		return ""
	}
	behind := slices.DeleteFunc(slices.Clone(r.Inputs.Unstaged), func(name string) bool {
		if !strings.HasSuffix(name, "/") {
			return false
		}
		// A linked worktree lies beside the work here.
		info, err := os.Lstat(filepath.Join(r.RepoRoot, filepath.FromSlash(name), ".git"))
		return err == nil && !info.IsDir()
	})
	if len(behind) == 0 {
		return ""
	}
	shown := strings.Join(behind[:min(len(behind), maxLeftBehindShown)], ", ")
	if more := len(behind) - maxLeftBehindShown; more > 0 {
		shown += fmt.Sprintf(" and %d more", more)
	}
	return "Not in this commit, but there when the tests ran: " + shown + "."
}
