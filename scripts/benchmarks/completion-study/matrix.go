package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"reconc.dev/reconc/internal/challenge"
)

//go:embed blind.py
var blindPython []byte

const (
	perRepository   = 10
	examineAtMost   = 80
	twistAttempts   = 4
	maxChangedFiles = 40
)

// The variants of one commit.
const (
	original = "original"
	blinded  = "blinded"
	twisted  = "twisted"
	// selection marks a record about the commit itself, not about a variant.
	selection = "commit"
)

// oracle holds the answers of a second, simpler way to run the combinations:
// files are placed by hand and nothing of `reconc challenge` is used except
// the names that make a file a test.
type oracle struct {
	OldCode *string `json:"old_code_new_tests,omitempty"`
	OldTest *string `json:"new_code_old_tests,omitempty"`
	// Crash is true when the old code failed without a failed assertion.
	Crash bool `json:"crash,omitempty"`
}

// entry is one line of the result file of the change matrix.
type entry struct {
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	Language   string `json:"language"`
	Variant    string `json:"variant"`
	// Excluded is the reason why there is no result.
	Excluded string `json:"excluded,omitempty"`
	Note     string `json:"note,omitempty"`

	CodeFiles    int  `json:"code_files,omitempty"`
	TestFiles    int  `json:"test_files,omitempty"`
	ChangedTests bool `json:"changed_tests,omitempty"`
	// TestMillis is the median of the plain test runs on the final state.
	TestMillis int64     `json:"test_ms,omitempty"`
	Twist      []string  `json:"twist,omitempty"`
	Oracle     *oracle   `json:"oracle,omitempty"`
	Answer     *receipt  `json:"answer,omitempty"`
	AnswerMs   int64     `json:"answer_ms,omitempty"`
	Detailed   *receipt  `json:"detailed,omitempty"`
	DetailedMs int64     `json:"detailed_ms,omitempty"`
	Coverage   *coverage `json:"coverage,omitempty"`
	Reconc     string    `json:"reconc,omitempty"`
}

func (one entry) key() string { return one.Repository + " " + one.Commit + " " + one.Variant }

// matrixRun applies the change matrix to commits of public repositories.
type matrixRun struct {
	lab     *lab
	results *journal[entry]
	// selectOnly stops after the sample is known.
	selectOnly bool
	reconc     string
	version    string
	deadline   time.Time
	progress   func(string)
}

func (m *matrixRun) all(ctx context.Context, repositories []repository, jobs int) error {
	if err := os.WriteFile(filepath.Join(m.lab.root, "blind.py"), blindPython, 0o600); err != nil {
		return err
	}
	queue, failures := make(chan repository), make(chan error, len(repositories))
	var workers sync.WaitGroup
	for range jobs {
		workers.Go(func() {
			for one := range queue {
				if err := m.repository(ctx, one); err != nil {
					m.progress(one.Name + " stopped: " + err.Error())
					failures <- fmt.Errorf("%s: %w", one.Name, err)
				}
			}
		})
	}
	for _, one := range repositories {
		queue <- one
	}
	close(queue)
	workers.Wait()
	close(failures)
	var all []error
	for err := range failures {
		all = append(all, err)
	}
	return errors.Join(all...)
}

func (m *matrixRun) repository(ctx context.Context, one repository) error {
	if err := m.lab.fetch(ctx, one); err != nil {
		return err
	}
	space, err := m.lab.open(ctx, one, "matrix", m.reconc)
	if err != nil {
		return err
	}
	defer space.close()
	text, err := git(ctx, m.lab.source(one), "log", "--no-merges", "--format=%H", one.Commit)
	if err != nil {
		return err
	}
	accepted, examined := 0, 0
	for _, commit := range strings.Fields(text) {
		if accepted == perRepository || examined == examineAtMost || time.Now().After(m.deadline) {
			break
		}
		if err := requireSpace(m.lab.root, diskReserve); err != nil {
			return err
		}
		examined++
		counted, err := m.commit(ctx, space, commit)
		if err != nil {
			return fmt.Errorf("%.12s: %w", commit, err)
		}
		if counted {
			accepted++
		}
		m.progress(fmt.Sprintf("%-32s %.10s %2d of %d, %d examined", one.Name, commit, accepted, perRepository, examined))
	}
	return nil
}

// publishMatrix writes the results in a fixed order. Build checks name the
// interpreter in the work directory, which is replaced.
func publishMatrix(results []entry, root, output string) error {
	sorted := slices.Clone(results)
	slices.SortFunc(sorted, func(left, right entry) int { return strings.Compare(left.key(), right.key()) })
	var text strings.Builder
	for _, one := range sorted {
		line, err := json.Marshal(one)
		if err != nil {
			return err
		}
		text.WriteString(strings.ReplaceAll(string(line), root, "WORK") + "\n")
	}
	return os.WriteFile(output, []byte(text.String()), 0o600)
}

// subject is one accepted commit with its files.
type subject struct {
	commit, parent string
	changes        []change
	code, tests    []string
}

// commit measures one commit in all variants. It reports whether the commit
// belongs to the sample.
func (m *matrixRun) commit(ctx context.Context, space *workspace, commit string) (bool, error) {
	key := entry{Repository: space.repo.Name, Commit: commit, Language: space.repo.Language, Variant: selection}
	known, done := m.results.get(key.key())
	one, reason, err := m.subject(ctx, space, commit)
	if err != nil {
		return false, err
	}
	key.CodeFiles, key.TestFiles, key.ChangedTests = len(one.code), len(one.tests), len(one.tests) > 0
	if !done {
		if reason == "" {
			err = m.lab.undisturbed(ctx, key.Language, func() (err error) {
				reason, key.Note, key.TestMillis, err = m.greenTwice(ctx, space, one)
				return err
			})
			// A stopped run says nothing about the commit.
			if err = errors.Join(err, ctx.Err()); err != nil {
				return false, err
			}
		}
		key.Excluded = reason
		known = key
		if err := m.results.add(key); err != nil {
			return false, err
		}
	}
	if known.Excluded != "" {
		return false, nil
	}
	if m.selectOnly {
		return true, nil
	}
	for _, variant := range []struct {
		name  string
		build func(context.Context, *workspace, subject, *entry) (string, error)
	}{{original, m.buildOriginal}, {blinded, m.buildBlinded}, {twisted, m.buildTwisted}} {
		record := key
		record.Variant, record.TestMillis, record.Excluded = variant.name, known.TestMillis, ""
		if _, finished := m.results.get(record.key()); finished {
			continue
		}
		empty := record
		err = m.lab.undisturbed(ctx, key.Language, func() (err error) {
			record = empty
			record.Excluded, err = variant.build(ctx, space, one, &record)
			if err == nil && record.Excluded == "" {
				err = m.judge(ctx, space, one, &record)
			}
			return err
		})
		if err = errors.Join(err, ctx.Err()); err != nil {
			return false, fmt.Errorf("%s: %w", variant.name, err)
		}
		if err := m.results.add(record); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (m *matrixRun) subject(ctx context.Context, space *workspace, commit string) (subject, string, error) {
	one := subject{commit: commit}
	parent, err := git(ctx, space.tree, "rev-parse", "--verify", "-q", commit+"^")
	if err != nil {
		return one, "no parent in the fetched history", nil
	}
	one.parent = strings.TrimSpace(parent)
	if one.changes, err = space.changes(ctx, one.parent, commit); err != nil {
		return one, "", err
	}
	for _, file := range one.changes {
		switch {
		case isTest(file.Path):
			one.tests = append(one.tests, file.Path)
		case isCode(file.Path) && languageOf(file.Path) == space.repo.Language:
			one.code = append(one.code, file.Path)
		}
	}
	switch {
	case len(one.code) == 0:
		return one, "changes no code", nil
	case len(one.changes) > maxChangedFiles:
		return one, "changes more than 40 files", nil
	}
	return one, "", nil
}

// greenTwice runs the plain tests of the commit two times.
func (m *matrixRun) greenTwice(ctx context.Context, space *workspace, one subject) (reason, note string, millis int64, err error) {
	if err := space.at(ctx, one.commit); err != nil {
		return "", "", 0, err
	}
	for range 2 {
		result, err := space.test(ctx)
		if err != nil {
			return "", "", 0, err
		}
		if !result.green() {
			return "tests are not green at the commit", tail(result.Output, 300), 0, nil
		}
		millis += result.Millis
	}
	return "", "", millis / 2, nil
}

func (m *matrixRun) buildOriginal(ctx context.Context, space *workspace, one subject, _ *entry) (string, error) {
	return "", errors.Join(space.at(ctx, one.parent), space.settle(ctx), space.apply(ctx, one.commit, one.changes))
}

// buildBlinded removes the verdicts of every test. Those of unchanged files go
// from both sides, so the change contains only blinded changed tests.
func (m *matrixRun) buildBlinded(ctx context.Context, space *workspace, one subject, record *entry) (string, error) {
	if len(one.tests) == 0 {
		return "the commit changes no test", nil
	}
	if err := space.at(ctx, one.parent); err != nil {
		return "", err
	}
	files, err := space.tracked(ctx)
	if err != nil {
		return "", err
	}
	unchanged := slices.DeleteFunc(files, func(name string) bool {
		return !holdsVerdicts(name) || slices.ContainsFunc(one.changes, func(file change) bool { return file.Path == name })
	})
	if _, err := space.blind(ctx, unchanged); err != nil {
		return "cannot be blinded: " + tail(err.Error(), 200), nil
	}
	if err := errors.Join(space.settle(ctx), space.apply(ctx, one.commit, one.changes)); err != nil {
		return "", err
	}
	count, err := space.blind(ctx, one.tests)
	if err != nil {
		return "cannot be blinded: " + tail(err.Error(), 200), nil
	}
	if count == 0 {
		return "the changed tests hold no assertion", nil
	}
	return "", nil
}

// holdsVerdicts reports whether blinding must look at a file. In Go, helpers
// that fail a test also stand in ordinary packages.
func holdsVerdicts(name string) bool {
	return languageOf(name) == "go" || isTest(name) && languageOf(name) != ""
}

// buildTwisted starts from the finished commit and changes one literal in the
// code and in the expectation. A twist counts only if the tests refuse the
// changed code alone.
func (m *matrixRun) buildTwisted(ctx context.Context, space *workspace, one subject, record *entry) (string, error) {
	if err := errors.Join(space.at(ctx, one.commit), space.settle(ctx)); err != nil {
		return "", err
	}
	files, err := space.tracked(ctx)
	if err != nil {
		return "", err
	}
	code, err := space.read(one.code)
	if err != nil {
		return "", err
	}
	tests, err := space.read(slices.DeleteFunc(files, func(name string) bool { return !isTest(name) }))
	if err != nil {
		return "", err
	}
	candidates := twists(one.commit, code, tests)
	for _, candidate := range candidates[:min(twistAttempts, len(candidates))] {
		for _, name := range candidate.Code {
			if err := space.write(name, candidate.inCode(code[name])); err != nil {
				return "", err
			}
		}
		alone, err := space.test(ctx)
		if err != nil {
			return "", err
		}
		for _, name := range candidate.Tests {
			if err := space.write(name, candidate.inTests(tests[name])); err != nil {
				return "", err
			}
		}
		if !alone.green() && !alone.TimedOut {
			both, err := space.test(ctx)
			if err != nil {
				return "", err
			}
			if both.green() {
				record.Twist = []string{candidate.Old, candidate.New}
				return "", nil
			}
		}
		for _, name := range candidate.Code {
			if err := space.write(name, code[name]); err != nil {
				return "", err
			}
		}
		for _, name := range candidate.Tests {
			if err := space.write(name, tests[name]); err != nil {
				return "", err
			}
		}
	}
	return "no literal that the tests check", nil
}

// judge asks Reconc about the present state and answers the same question a
// second, simpler way.
func (m *matrixRun) judge(ctx context.Context, space *workspace, one subject, record *entry) error {
	recorded, err := space.record(ctx)
	if err != nil {
		return err
	}
	if !recorded.green() {
		record.Excluded, record.Note = "the variant is not green", tail(recorded.Output, 300)
		return nil
	}
	record.Reconc = m.version
	started := time.Now()
	answer, err := space.challenge(ctx, false)
	if err != nil {
		record.Excluded, record.Note = "no answer", tail(err.Error(), 300)
		return nil
	}
	record.Answer, record.AnswerMs = &answer, time.Since(started).Milliseconds()
	if record.Variant == original && answer.Detail == nil && answer.Result != challenge.NoCodeChange && answer.Result != challenge.Inconclusive {
		started = time.Now()
		if detailed, err := space.challenge(ctx, true); err == nil {
			record.Detailed, record.DetailedMs = &detailed, time.Since(started).Milliseconds()
		}
	}
	if record.Variant != twisted {
		if record.Coverage, err = space.coverage(ctx, one.code); err != nil {
			return err
		}
	}
	record.Oracle, err = m.ask(ctx, space)
	return err
}

// ask runs the two mixed combinations with files placed by hand.
func (m *matrixRun) ask(ctx context.Context, space *workspace) (*oracle, error) {
	if _, err := git(ctx, space.tree, "add", "-A"); err != nil {
		return nil, err
	}
	if _, err := git(ctx, space.tree, "commit", "-q", "--no-verify", "--allow-empty", "-m", "final"); err != nil {
		return nil, err
	}
	changes, err := space.changes(ctx, "HEAD", "HEAD~1")
	if err != nil {
		return nil, err
	}
	answer := &oracle{}
	for _, half := range []struct {
		takes  func(string) bool
		target **string
	}{{isCode, &answer.OldCode}, {isTest, &answer.OldTest}} {
		back := slices.DeleteFunc(slices.Clone(changes), func(file change) bool { return !half.takes(file.Path) })
		if len(back) == 0 {
			continue
		}
		if err := errors.Join(space.at(ctx, "HEAD"), space.apply(ctx, "HEAD~1", back)); err != nil {
			return nil, err
		}
		result, err := space.test(ctx)
		if err != nil {
			return nil, err
		}
		state := verdictOf(space.repo.Language, result)
		*half.target = &state
		if half.target == &answer.OldCode {
			answer.Crash = state == "red" && !assertionFailed(result.Output)
		}
	}
	return answer, space.at(ctx, "HEAD")
}

// verdictOf reads the output of a plain run. It names a build failure only
// where the tool says so itself.
func verdictOf(language string, result outcome) string {
	switch {
	case result.TimedOut:
		return "timeout"
	case result.green():
		return "green"
	case language == "go" && (strings.Contains(result.Output, "[build failed]") || strings.Contains(result.Output, "[setup failed]")),
		language == "python" && (strings.Contains(result.Output, "errors during collection") || strings.Contains(result.Output, "error during collection")):
		return "no_build"
	}
	return "red"
}

func assertionFailed(output string) bool {
	return strings.Contains(output, "AssertionError") || strings.Contains(output, "assert ") ||
		strings.Contains(output, "--- FAIL") && !strings.Contains(output, "panic:")
}
