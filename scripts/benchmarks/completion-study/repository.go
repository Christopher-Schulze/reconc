package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
)

const (
	historyDepth   = 400
	installTimeout = 10 * time.Minute
)

// repository is one public project at a fixed commit.
type repository struct {
	Name string `json:"name"`
	// Role is "sample", or "development" for the projects the scripts were
	// written against. The latter never count.
	Role     string `json:"role"`
	Language string `json:"language"`
	License  string `json:"license"`
	Commit   string `json:"commit"`
	// Install runs once with network. {env} is a directory for a virtual
	// environment outside the checkout.
	Install []string `json:"install"`
	// Test runs in the checkout without network.
	Test string `json:"test"`
	// Coverage writes a report in CoverageFormat to {out}.
	Coverage       string `json:"coverage"`
	CoverageFormat string `json:"coverage_format"`
	// URL replaces the GitHub address of Name, for tests.
	URL string `json:"url,omitempty"`
}

func (one repository) slug() string { return strings.ReplaceAll(one.Name, "/", "_") }

func loadRepositories(path string) ([]repository, error) {
	body, err := boundedio.ReadFile(path, 1<<20)
	if err != nil {
		return nil, err
	}
	var all []repository
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	fixed := regexp.MustCompile(`^[0-9a-f]{40}$`)
	for _, one := range all {
		if !fixed.MatchString(one.Commit) || one.License == "" || one.Test == "" || one.Role != "sample" && one.Role != "development" {
			return nil, fmt.Errorf("%s: %s needs a full commit, a license, a test command and a role", path, one.Name)
		}
	}
	return all, nil
}

// lab owns the work directory of the study.
type lab struct {
	root string
	box  sandbox
	// base is the environment of every sandboxed process, without secrets.
	base []string
	// goCache is the build cache that all Go programs on the machine share.
	goCache string
	// cacheRest is the time without a change after which it counts as usable.
	cacheRest time.Duration
}

func newLab(ctx context.Context, root string) (*lab, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	output, err := boundedexec.Output(exec.CommandContext(ctx, "go", "env", "GOCACHE", "GOMODCACHE"), maxOutputBytes)
	if err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	caches := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(caches) != 2 {
		return nil, errors.New("go env: unexpected answer")
	}
	readable := []string{caches[1]}
	if pythons, err := boundedexec.Output(exec.CommandContext(ctx, "uv", "python", "dir"), maxOutputBytes); err == nil {
		readable = append(readable, strings.TrimSpace(string(pythons)))
	}
	box, err := newSandbox(root, home, []string{caches[0]}, readable)
	if err != nil {
		return nil, err
	}
	if err := box.prove(ctx, root, home); err != nil {
		return nil, err
	}
	return &lab{root: root, box: box, goCache: caches[0], cacheRest: cacheRest, base: []string{
		// The binary under test comes before any installed one.
		"PATH=" + filepath.Join(root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"), "LANG=en_US.UTF-8", "TZ=UTC",
		"GOCACHE=" + caches[0], "GOMODCACHE=" + caches[1], "GOPROXY=off", "GOTOOLCHAIN=local", "GOFLAGS=-trimpath", "GOTELEMETRY=off",
		"PYTHONDONTWRITEBYTECODE=1", "PYTHONHASHSEED=0",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=study", "GIT_AUTHOR_EMAIL=study@example.test",
		"GIT_COMMITTER_NAME=study", "GIT_COMMITTER_EMAIL=study@example.test",
	}}, nil
}

func (l *lab) source(one repository) string { return filepath.Join(l.root, "source", one.slug()) }
func (l *lab) env(one repository) string    { return filepath.Join(l.root, "env", one.slug()) }

func (l *lab) command(one repository, text string) string {
	return strings.ReplaceAll(text, "{env}", l.env(one))
}

// fetch clones a repository at its fixed commit and installs what its tests
// need. A finished fetch is not repeated.
func (l *lab) fetch(ctx context.Context, one repository) error {
	source, ready := l.source(one), l.env(one)+".ready"
	if _, err := os.Stat(ready); err == nil {
		return nil
	}
	if err := requireSpace(l.root, diskReserve); err != nil {
		return err
	}
	for _, directory := range []string{source, filepath.Dir(l.env(one))} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return err
		}
	}
	for _, arguments := range [][]string{
		{"init", "-q"},
		{"fetch", "-q", "--depth", fmt.Sprint(historyDepth), cmp.Or(one.URL, "https://github.com/"+one.Name), one.Commit},
		{"checkout", "-q", "--force", one.Commit},
	} {
		if _, err := git(ctx, source, arguments...); err != nil {
			return err
		}
	}
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TMPDIR=" + os.TempDir(), "LANG=en_US.UTF-8",
		// A shallow clone has no tag from which a version could be derived.
		"SETUPTOOLS_SCM_PRETEND_VERSION=99.0.0"}
	for _, line := range one.Install {
		result, err := execute(ctx, request{Dir: source, Env: env, Argv: []string{"/bin/sh", "-c", l.command(one, line)}, Timeout: installTimeout})
		if err != nil {
			return err
		}
		if !result.green() {
			return fmt.Errorf("%s: install %q: exit %d: %s", one.Name, line, result.Exit, tail(result.Output, 2000))
		}
	}
	if one.Language == "go" {
		if err := l.modules(ctx, source, env); err != nil {
			return fmt.Errorf("%s: %w", one.Name, err)
		}
	}
	return os.WriteFile(ready, []byte(one.Commit+"\n"), 0o600)
}

// modules downloads the dependencies of every go.mod in the fetched history,
// because older commits need other versions. A module that is gone excludes
// only the commits that need it.
func (l *lab) modules(ctx context.Context, source string, env []string) error {
	text, err := git(ctx, source, "log", "--format=%H", "--", "go.mod", "go.sum")
	if err != nil {
		return err
	}
	directory := source + ".modules"
	defer os.RemoveAll(directory)
	seen := map[string]bool{}
	for _, commit := range strings.Fields(text) {
		module, err := git(ctx, source, "show", commit+":go.mod")
		if err != nil || seen[module] {
			continue
		}
		seen[module] = true
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return err
		}
		sums, err := git(ctx, source, "show", commit+":go.sum")
		if err != nil {
			sums = ""
		}
		for name, body := range map[string]string{"go.mod": module, "go.sum": sums} {
			if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0o600); err != nil {
				return err
			}
		}
		if _, err := execute(ctx, request{Dir: directory, Env: append(slices.Clone(env), "GOTOOLCHAIN=local"), Argv: []string{"go", "mod", "download"}, Timeout: installTimeout}); err != nil {
			return err
		}
	}
	return nil
}

func tail(text string, size int) string {
	if len(text) > size {
		return text[len(text)-size:]
	}
	return text
}

// adopt copies the binary under test into the work directory, where the
// sandbox can read it, and returns its version line.
func (l *lab) adopt(ctx context.Context, path string) (string, string, error) {
	body, err := boundedio.ReadFile(path, 256<<20)
	if err != nil {
		return "", "", err
	}
	target := filepath.Join(l.root, "bin", "reconc")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(target, body, 0o700); err != nil {
		return "", "", err
	}
	version, err := execute(ctx, request{Dir: l.root, Env: append(l.base, "HOME="+l.root), Argv: []string{target, "version"}, Timeout: time.Minute})
	if err != nil || !version.green() {
		return "", "", fmt.Errorf("%s version: %w: %s", path, err, version.Output)
	}
	return target, strings.TrimSpace(strings.SplitN(version.Output, "\n", 2)[0]), nil
}
