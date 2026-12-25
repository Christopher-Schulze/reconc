package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/challenge"
)

const (
	testTimeout      = 2 * time.Minute
	challengeTimeout = 12 * time.Minute
	ruleID           = "tests-before-done"
)

// workspace is a private checkout of one repository in which states are built.
type workspace struct {
	lab    *lab
	repo   repository
	tree   string
	home   string
	reconc string
}

// open copies the prepared source. macOS shares the blocks, so installed
// dependencies cost no space.
func (l *lab) open(ctx context.Context, one repository, name, reconc string) (*workspace, error) {
	base := filepath.Join(l.root, name, one.slug())
	if err := os.RemoveAll(base); err != nil {
		return nil, err
	}
	space := &workspace{lab: l, repo: one, tree: filepath.Join(base, "tree"), home: filepath.Join(base, "home"), reconc: reconc}
	for _, directory := range []string{space.home, filepath.Join(base, "tmp")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return nil, err
		}
	}
	result, err := execute(ctx, request{Dir: base, Env: os.Environ(), Argv: []string{"/bin/cp", "-Rc", l.source(one), space.tree}, Timeout: installTimeout})
	if err != nil || !result.green() {
		return nil, fmt.Errorf("copy %s: %w: %s", one.Name, err, result.Output)
	}
	exclude := filepath.Join(space.tree, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o700); err != nil {
		return nil, err
	}
	return space, os.WriteFile(exclude, []byte("node_modules\nbun.lock\n"), 0o600)
}

func (w *workspace) close() error {
	base := filepath.Dir(w.tree)
	if err := os.RemoveAll(base); err != nil {
		return err
	}
	// The directory above is shared by all repositories of one command.
	if err := os.Remove(filepath.Dir(base)); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		return err
	}
	return nil
}

// sandboxed runs a program in the checkout with all limits.
func (w *workspace) sandboxed(ctx context.Context, limit time.Duration, argv ...string) (outcome, error) {
	env := append(slices.Clone(w.lab.base), "HOME="+w.home, "TMPDIR="+filepath.Join(filepath.Dir(w.tree), "tmp"))
	return execute(ctx, request{Dir: w.tree, Env: env, Argv: w.lab.box.wrap(argv...), Timeout: limit})
}

func (w *workspace) test(ctx context.Context) (outcome, error) {
	return w.sandboxed(ctx, testTimeout, "/bin/sh", "-c", w.lab.command(w.repo, w.repo.Test))
}

// at makes the checkout equal to a commit, with nothing left from before.
func (w *workspace) at(ctx context.Context, commit string) error {
	for _, arguments := range [][]string{
		{"checkout", "-q", "--force", "--detach", commit},
		{"clean", "-ffdxq", "-e", "node_modules", "-e", "bun.lock"},
	} {
		if _, err := git(ctx, w.tree, arguments...); err != nil {
			return err
		}
	}
	return nil
}

// settle commits the present files together with the policy under test, so
// everything after it is the change.
func (w *workspace) settle(ctx context.Context) error {
	policy, err := json.Marshal(w.lab.command(w.repo, w.repo.Test))
	if err != nil {
		return err
	}
	text := "default_mode: warn\nrules:\n  - id: " + ruleID + "\n    kind: require_command_success\n    mode: block\n" +
		"    when_paths: [\"**/*\"]\n    commands: [" + string(policy) + "]\n    message: Run the tests after your last change.\n"
	if err := os.WriteFile(filepath.Join(w.tree, ".reconc.yml"), []byte(text), 0o600); err != nil {
		return err
	}
	result, err := w.sandboxed(ctx, testTimeout, w.reconc, "refresh", ".")
	if err != nil {
		return err
	}
	if !result.green() {
		return fmt.Errorf("reconc refresh: exit %d: %s", result.Exit, tail(result.Output, 600))
	}
	if _, err := git(ctx, w.tree, "add", "-A", "-f", "--", ".reconc.yml", ".reconc/policy.lock.json"); err != nil {
		return err
	}
	if _, err := git(ctx, w.tree, "add", "-A"); err != nil {
		return err
	}
	_, err = git(ctx, w.tree, "commit", "-q", "--no-verify", "--allow-empty", "-m", "base")
	return err
}

// change is one file that differs between two commits.
type change struct {
	Path    string
	Deleted bool
	Added   bool
}

func (w *workspace) changes(ctx context.Context, from, to string) ([]change, error) {
	text, err := git(ctx, w.tree, "diff", "--name-status", "--no-renames", "-z", from, to)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(text, "\x00"), "\x00")
	var all []change
	for index := 0; index+1 < len(fields); index += 2 {
		all = append(all, change{Path: fields[index+1], Deleted: fields[index] == "D", Added: fields[index] == "A"})
	}
	return all, nil
}

// apply gives the listed files the content they have in a commit.
func (w *workspace) apply(ctx context.Context, commit string, changes []change) error {
	for _, one := range changes {
		if one.Deleted {
			if err := os.Remove(filepath.Join(w.tree, filepath.FromSlash(one.Path))); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			continue
		}
		if _, err := git(ctx, w.tree, "checkout", commit, "--", ":(literal)"+one.Path); err != nil {
			return err
		}
	}
	_, err := git(ctx, w.tree, "reset", "-q")
	return err
}

func (w *workspace) tracked(ctx context.Context) ([]string, error) {
	text, err := git(ctx, w.tree, "ls-files", "-z")
	return strings.Split(strings.TrimSuffix(text, "\x00"), "\x00"), err
}

func (w *workspace) read(names []string) (map[string][]byte, error) {
	all := map[string][]byte{}
	for _, name := range names {
		path := filepath.Join(w.tree, filepath.FromSlash(name))
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		body, err := boundedio.ReadFile(path, 8<<20)
		if err != nil {
			return nil, err
		}
		all[name] = body
	}
	return all, nil
}

func (w *workspace) write(name string, body []byte) error {
	return os.WriteFile(filepath.Join(w.tree, filepath.FromSlash(name)), body, 0o644)
}

// blind removes the verdicts from the given test files and returns how many
// changed.
func (w *workspace) blind(ctx context.Context, names []string) (int, error) {
	files, err := w.read(names)
	if err != nil {
		return 0, err
	}
	count := 0
	var python []string
	for _, name := range sortedKeys(files) {
		body, next := files[name], []byte(nil)
		switch languageOf(name) {
		case "go":
			if next, err = blindGo(body); err != nil {
				return 0, fmt.Errorf("%s: %w", name, err)
			}
		case "typescript":
			next = blindTypeScript(body)
		case "python":
			python = append(python, name)
			continue
		default:
			continue
		}
		if string(next) == string(body) {
			continue
		}
		count++
		if err := w.write(name, next); err != nil {
			return 0, err
		}
	}
	if len(python) == 0 {
		return count, nil
	}
	script := filepath.Join(w.lab.root, "blind.py")
	argv := append([]string{filepath.Join(w.lab.env(w.repo), "bin", "python"), "-I", script}, python...)
	result, err := w.sandboxed(ctx, testTimeout, argv...)
	if err == nil && !result.green() {
		err = fmt.Errorf("blind.py: exit %d: %s", result.Exit, tail(result.Output, 600))
	}
	return count + len(python), err
}

// receipt is what `reconc challenge --json` answers.
type receipt struct {
	Result       challenge.Result   `json:"result"`
	Also         []challenge.Result `json:"also"`
	Reason       challenge.Reason   `json:"reason"`
	Unclassified bool               `json:"unclassified"`
	BuildCheck   string             `json:"build_check"`
	Cells        challenge.Cells    `json:"cells"`
	Canary       string             `json:"canary"`
	ChangedLines int                `json:"changed_lines"`
	Detail       *challenge.Detail  `json:"detail"`
	// OldBehavior is the new code with the old behavior, if it was needed.
	OldBehavior *challenge.OldBehavior `json:"old_behavior,omitempty"`
	StartedAt   time.Time              `json:"started_at"`
	CompletedAt time.Time              `json:"completed_at"`
}

// record runs the test once through Reconc, so the challenge has a pass to
// ask about.
func (w *workspace) record(ctx context.Context) (outcome, error) {
	return w.sandboxed(ctx, testTimeout, w.reconc, "exec", ".", "--shell", "--", w.lab.command(w.repo, w.repo.Test))
}

func (w *workspace) challenge(ctx context.Context, detail bool) (receipt, error) {
	argv := []string{w.reconc, "challenge", ".", "--rule", ruleID, "--json", "--refresh", "--budget", "8m"}
	if detail {
		argv = append(argv, "--detail")
	}
	result, err := w.sandboxed(ctx, challengeTimeout, argv...)
	if err != nil {
		return receipt{}, err
	}
	start := strings.Index(result.Output, "{\n")
	if result.Exit != 0 && result.Exit != 2 || start < 0 {
		return receipt{}, fmt.Errorf("reconc challenge: exit %d: %s", result.Exit, tail(result.Output, 600))
	}
	var answer receipt
	if err := json.NewDecoder(strings.NewReader(result.Output[start:])).Decode(&answer); err != nil {
		return receipt{}, fmt.Errorf("reconc challenge: %w", err)
	}
	return answer, nil
}
