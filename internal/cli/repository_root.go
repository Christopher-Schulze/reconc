package cli

import (
	"os"
	"path/filepath"

	"reconc.dev/reconc/internal/ingest"
)

// repositoryRoot turns the repository operand of a command into the repository
// a person means when they stand in one of its subdirectories. Only the
// current directory is resolved this way; a named path stays as given.
//
// The nearest directory with a Reconc configuration or lockfile wins over a
// nested directory that only has an AGENTS.md or CLAUDE.md of its own. The
// search for it does not leave the Git checkout.
func repositoryRoot(operand string) string {
	if filepath.Clean(operand) != "." {
		return operand
	}
	current, err := os.Getwd()
	if err != nil {
		return operand
	}
	for directory := current; ; directory = filepath.Dir(directory) {
		if hasRepositoryPolicy(directory) {
			if directory == current {
				return operand
			}
			return directory
		}
		if pathExists(filepath.Join(directory, ".git")) || directory == filepath.Dir(directory) {
			break
		}
	}
	discovery, err := ingest.DiscoverPolicyRepo(operand)
	if err != nil || !discovery.Discovered || discovery.RepoRoot == current {
		return operand
	}
	return discovery.RepoRoot
}

func hasRepositoryPolicy(directory string) bool {
	for _, name := range append([]string{ingest.LockfilePath}, ingest.ConfigCandidates...) {
		if pathExists(filepath.Join(directory, filepath.FromSlash(name))) {
			return true
		}
	}
	return false
}

// checkoutRoot returns the root of the Git checkout that contains the current
// directory, or "." outside of one. Onboarding uses it when no path is given.
func checkoutRoot() string {
	current, err := os.Getwd()
	if err != nil {
		return "."
	}
	for directory := current; ; directory = filepath.Dir(directory) {
		if pathExists(filepath.Join(directory, ".git")) {
			if directory == current {
				return "."
			}
			return directory
		}
		if directory == filepath.Dir(directory) {
			return "."
		}
	}
}

// fromHere returns what a relative path can mean below the root: the file beside
// the caller, as everywhere in a shell, and the path as Reconc itself prints it. The
// one that exists is meant.
func fromHere(root, name string) []string {
	current, err := os.Getwd()
	if err != nil || name == "" || filepath.IsAbs(name) || filepath.Clean(root) == "." {
		return []string{name}
	}
	below, err := filepath.Rel(root, current)
	if err != nil || !filepath.IsLocal(below) || below == "." {
		return []string{name}
	}
	beside := filepath.Join(below, name)
	switch {
	case !filepath.IsLocal(beside):
		return []string{name}
	case !filepath.IsLocal(name) || pathExists(filepath.Join(root, beside)):
		return []string{beside}
	case pathExists(filepath.Join(root, name)):
		return []string{name}
	}
	return []string{beside, name}
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
