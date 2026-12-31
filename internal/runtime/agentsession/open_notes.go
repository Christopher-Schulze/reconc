package agentsession

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/privatefs"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/testresult"
	"reconc.dev/reconc/internal/workstate"
)

const (
	// maxOpenNotes bounds the notes of one repository. The oldest go first.
	maxOpenNotes     = 100
	maxOpenNoteBytes = 8 << 20
	// maxNoteFiles bounds the files of one turn that a note follows, maxNoteCommits the
	// commits since then that are searched, and maxNoteGreens the green runs it keeps.
	maxNoteFiles   = 40
	maxNoteCommits = 64
	maxNoteGreens  = 8
	maxNoteLeft    = 8
	// maxNotesShown is what the start of a session names.
	maxNotesShown = 3
)

// OpenTest is a test that was left failing. It is a note for people and agents and never
// evidence: no gate reads it, and the check of a reason does not either.
type OpenTest struct {
	Test    string    `json:"test"`
	Rule    string    `json:"rule"`
	Command string    `json:"command"`
	At      time.Time `json:"at"`
	// Checked is true if the failure was compared with the start and may stay open, with what
	// was seen. Otherwise a turn left it red and nobody checked it.
	Checked bool   `json:"checked,omitempty"`
	Seen    string `json:"seen,omitempty"`
	// Refused is true if the agent gave a reason that the check did not confirm.
	Refused bool `json:"refused,omitempty"`
	// Commit is HEAD where it was seen last, and Start HEAD at the start of that work.
	Commit string `json:"commit"`
	Start  string `json:"start"`
	// Files are the changed files of the rule as the turn left them.
	Files map[string]noteFile `json:"files,omitempty"`
	// Red is the content on which it failed, and Greens are contents on which it passed since.
	Red    workstate.State `json:"red"`
	Greens []noteGreen     `json:"greens,omitempty"`
}

// noteFile holds Git object names. An empty one is a missing file. Left has a further entry
// for every later turn that changed the file and left the test red.
type noteFile struct {
	Left   []string `json:"left"`
	Before string   `json:"before"`
}

// noteGreen is the content of the files of the rule on which the test passed. Others are the
// files beside them that changed, if the repair can only lie there.
type noteGreen struct {
	Covered string            `json:"covered"`
	Others  map[string]string `json:"others,omitempty"`
}

type openNotes struct {
	Notes []OpenTest `json:"notes"`
	// Dropped counts the notes that did not fit.
	Dropped int `json:"dropped,omitempty"`
}

// openNotesPath is one file for all worktrees of a repository. It is empty outside of Git.
func openNotesPath(root string) string {
	common, err := checkoutCommonDir(root)
	if err != nil || common == "" {
		return ""
	}
	if filepath.Base(common) == ".git" {
		common = filepath.Dir(common)
	}
	return filepath.Join(projectDir(common), "open-tests.json")
}

func readOpenNotes(path string) (openNotes, error) {
	var notes openNotes
	if path == "" {
		return notes, nil
	}
	body, err := boundedio.ReadRegularFile(path, maxOpenNoteBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return notes, nil
	}
	if err == nil {
		err = json.Unmarshal(body, &notes)
	}
	if err != nil {
		return openNotes{}, fmt.Errorf("read the notes about open tests: %w", err)
	}
	return notes, nil
}

// changeOpenNotes rewrites the notes under their lock.
func changeOpenNotes(root string, change func(*openNotes) error) error {
	path := openNotesPath(root)
	if path == "" {
		return nil
	}
	return withStateLock(path+".lock", "open tests", func() error {
		notes, err := readOpenNotes(path)
		if err != nil {
			// A damaged file helps nobody. It holds no evidence.
			notes = openNotes{}
		}
		if err := change(&notes); err != nil {
			return err
		}
		if extra := len(notes.Notes) - maxOpenNotes; extra > 0 {
			slices.SortStableFunc(notes.Notes, func(a, b OpenTest) int { return a.At.Compare(b.At) })
			notes.Notes, notes.Dropped = notes.Notes[extra:], notes.Dropped+extra
		}
		if len(notes.Notes) == 0 {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove the notes about open tests: %w", err)
			}
			return nil
		}
		body, err := json.Marshal(notes)
		if err != nil {
			return fmt.Errorf("marshal the notes about open tests: %w", err)
		}
		if _, err := privatefs.WritePrivateIfChanged(path, body, 0o600); err != nil {
			return fmt.Errorf("write the notes about open tests: %w", err)
		}
		return nil
	})
}

// RemoveOpenNotes deletes the notes of a repository.
func RemoveOpenNotes(root string) error {
	path := openNotesPath(root)
	if path == "" {
		return nil
	}
	for _, name := range []string{path, path + ".lock"} {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the notes about open tests: %w", err)
		}
	}
	return nil
}

func hasOpenNotes(root string) bool {
	path := openNotesPath(root)
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return err == nil
}

// noteView answers what the present checkout holds. It asks Git only for what a note needs.
type noteView struct {
	root, head string
	dirty      []string
	rules      []policy.Rule
	covers     func(policy.Rule, []string) ([]string, error)
	trees      map[string]map[string]string
}

func newNoteView(root string) (*noteView, error) {
	compiled, _, err := runtime.NewEvaluator().CurrentCompiledPolicyEvaluator(root)
	if err != nil {
		return nil, err
	}
	snapshot := completionPolicyGitSnapshotFor(root)
	if !snapshot.StatusOK {
		return nil, errors.New("cannot read the Git status")
	}
	head, err := headObjectID(snapshot.Head)
	if err != nil {
		return nil, err
	}
	return &noteView{
		root: root, head: head, dirty: dirtyPathsFromStatus(snapshot.Status), rules: compiled.CommandSuccessRules(), covers: compiled.CommandRulePaths,
		trees: map[string]map[string]string{},
	}, nil
}

func (view *noteView) rule(id string) (policy.Rule, bool) {
	index := slices.IndexFunc(view.rules, func(rule policy.Rule) bool { return rule.ID == id })
	if index < 0 {
		return policy.Rule{}, false
	}
	return view.rules[index], true
}

// blobs returns the Git object names of files in the worktree.
func (view *noteView) blobs(paths []string) (map[string]string, error) {
	found := make(map[string]string, len(paths))
	var present []string
	for _, path := range paths {
		found[path] = ""
		if info, err := os.Lstat(filepath.Join(view.root, filepath.FromSlash(path))); err == nil && info.Mode().IsRegular() {
			present = append(present, path)
		}
	}
	for batch := range slices.Chunk(present, 200) {
		output, err := gitCommandOutput(view.root, append([]string{"hash-object", "--"}, batch...)...)
		if err != nil {
			return nil, fmt.Errorf("identify files: %w", err)
		}
		names := strings.Fields(output)
		if len(names) != len(batch) {
			return nil, errors.New("git identified other files than asked")
		}
		for index, path := range batch {
			found[path] = names[index]
		}
	}
	return found, nil
}

// tree lists every file of a commit, or of the worktree for "".
func (view *noteView) tree(commit string) (map[string]string, error) {
	if tree, known := view.trees[commit]; known {
		return tree, nil
	}
	revision := commit
	if revision == "" {
		revision = view.head
	}
	output, err := gitCommandOutput(view.root, "ls-tree", "-r", "-z", revision)
	if err != nil {
		return nil, fmt.Errorf("list a commit: %w", err)
	}
	tree := map[string]string{}
	for record := range strings.SplitSeq(output, "\x00") {
		if what, path, found := strings.Cut(record, "\t"); found {
			if fields := strings.Fields(what); len(fields) == 3 {
				tree[path] = fields[2]
			}
		}
	}
	if commit == "" {
		blobs, err := view.blobs(view.dirty)
		if err != nil {
			return nil, err
		}
		for path, blob := range blobs {
			if delete(tree, path); blob != "" {
				tree[path] = blob
			}
		}
	}
	view.trees[commit] = tree
	return tree, nil
}

// covered identifies the content of all files of a rule.
func (view *noteView) covered(rule policy.Rule, commit string) (string, error) {
	tree, err := view.tree(commit)
	if err != nil {
		return "", err
	}
	paths := make([]string, 0, len(tree))
	for path := range tree {
		paths = append(paths, path)
	}
	if paths, err = view.covers(rule, paths); err != nil {
		return "", err
	}
	slices.Sort(paths)
	var b strings.Builder
	for _, path := range paths {
		b.WriteString(path + "\x00" + tree[path] + "\x00")
	}
	return hashBytes([]byte(b.String())), nil
}

func (view *noteView) contains(commit string) bool {
	if commit == "" {
		return false
	}
	_, err := gitCommandOutput(view.root, "merge-base", "--is-ancestor", commit, "HEAD")
	return err == nil
}

// commitsSince lists the newest commits behind start.
func (view *noteView) commitsSince(start string) []string {
	output, err := gitCommandOutput(view.root, "rev-list", "-n", strconv.Itoa(maxNoteCommits), start+"..HEAD", "--")
	if err != nil {
		return nil
	}
	return strings.Fields(output)
}

// here reports whether the work that left the test red is part of this checkout: for a
// checked failure the commit where it was seen, and otherwise one of the files as the turn
// left it, now or in a commit since. On the same commit any difference counts, because the
// work goes on there.
func (view *noteView) here(note OpenTest) (bool, error) {
	if note.Checked {
		return view.contains(note.Start), nil
	}
	if len(note.Files) == 0 {
		// The turn changed no file of the rule in the end, so the failure lies in the commit.
		return view.contains(note.Commit), nil
	}
	paths := make([]string, 0, len(note.Files))
	for path := range note.Files {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	present, err := view.blobs(paths)
	if err != nil {
		return false, err
	}
	for _, path := range paths {
		if file := note.Files[path]; slices.Contains(file.Left, present[path]) || view.head == note.Commit && present[path] != file.Before {
			return true, nil
		}
	}
	for _, path := range paths {
		for _, left := range note.Files[path].Left {
			if left == "" {
				continue
			}
			found, err := gitCommandOutput(view.root, "log", "-n", "1", "--format=%H", "--no-show-signature", "--find-object="+left, note.Start+"..HEAD", "--", path)
			if err == nil && strings.TrimSpace(found) != "" {
				return true, nil
			}
		}
	}
	return false, nil
}

// repaired reports whether this checkout, or a commit since the start, holds content on
// which the test passed.
func (view *noteView) repaired(note OpenTest, rule policy.Rule) (bool, error) {
	if len(note.Greens) == 0 {
		return false, nil
	}
	for _, commit := range append([]string{""}, view.commitsSince(note.Start)...) {
		covered, err := view.covered(rule, commit)
		if err != nil {
			return false, err
		}
		for _, green := range note.Greens {
			if green.Covered != covered {
				continue
			}
			tree, err := view.tree(commit)
			if err != nil {
				return false, err
			}
			equal := true
			for path, blob := range green.Others {
				equal = equal && tree[path] == blob
			}
			if equal {
				return true, nil
			}
		}
	}
	return false, nil
}

// shown reports whether a note concerns this checkout. A hidden one stays: it comes back
// with the work it belongs to.
func (view *noteView) shown(note OpenTest) (bool, error) {
	rule, known := view.rule(note.Rule)
	if !known {
		return false, nil
	}
	here, err := view.here(note)
	if err != nil || !here {
		return false, err
	}
	repaired, err := view.repaired(note, rule)
	return !repaired, err
}

func (note OpenTest) key() string { return hashBytes([]byte(note.Rule + "\x00" + note.Test)) }

// notesHere names the notes that concern this checkout when a turn begins, and its HEAD.
func notesHere(root string) (keys []string, head string) {
	if !hasOpenNotes(root) {
		return nil, ""
	}
	notes, err := readOpenNotes(openNotesPath(root))
	if err != nil {
		return nil, ""
	}
	view, err := newNoteView(root)
	if err != nil {
		return nil, ""
	}
	for _, note := range notes.Notes {
		if shown, err := view.shown(note); err == nil && shown {
			keys = append(keys, note.key())
		}
	}
	return keys, view.head
}

// kept reports whether a note that was shown when the turn began still concerns this
// checkout, although the turn rewrote and committed the files. It does not after a change to
// another commit, or if every file is again as it was before the failure.
func (view *noteView) kept(note OpenTest, state SessionState) (bool, error) {
	if !slices.Contains(state.NotesHere, note.key()) || view.switched(state.NotesHead) {
		return false, nil
	}
	rule, known := view.rule(note.Rule)
	if !known {
		return false, nil
	}
	paths := make([]string, 0, len(note.Files))
	for path := range note.Files {
		paths = append(paths, path)
	}
	present, err := view.blobs(paths)
	if err != nil || !slices.ContainsFunc(paths, func(path string) bool { return present[path] != note.Files[path].Before }) {
		return false, err
	}
	repaired, err := view.repaired(note, rule)
	return !repaired, err
}

// switched reports whether HEAD went to another existing commit since it was at head. A new
// branch on the same commit is no such change.
func (view *noteView) switched(head string) bool {
	if head == view.head {
		return false
	}
	output, err := gitCommandOutput(view.root, "log", "-g", "-n", "200", "--no-show-signature", "--format=%H %gs", "HEAD", "--")
	if err != nil {
		return true
	}
	entries := strings.Split(strings.TrimSpace(output), "\n")
	for index, entry := range entries {
		commit, action, _ := strings.Cut(entry, " ")
		if commit == head {
			return false
		}
		if index+1 < len(entries) && strings.HasPrefix(action, "checkout: moving") {
			if before, _, _ := strings.Cut(entries[index+1], " "); before != commit {
				return true
			}
		}
	}
	return true
}

// leaveNotes updates the notes when a turn ends: what is still open here follows the files
// that this turn changed. accepted may stay open after a check, and left stays red.
func leaveNotes(root, sessionID string, accepted, left []runtime.Violation) error {
	left = slices.DeleteFunc(slices.Clone(left), func(v runtime.Violation) bool { return v.FailedCommand == "" })
	if len(accepted) == 0 && len(left) == 0 && !hasOpenNotes(root) || openNotesPath(root) == "" {
		return nil
	}
	// The check of a reason in this Stop stored its answer after the Stop read the session.
	state, err := loadSessionStateResolved(root, sessionID)
	if err != nil {
		return err
	}
	view, err := newNoteView(root)
	if err != nil {
		return err
	}
	work, err := CaptureWorkContent(root)
	if err != nil {
		return err
	}
	start := state.StartHead
	if start == "" {
		start = view.head
	}
	now := time.Now().UTC()
	return changeOpenNotes(root, func(notes *openNotes) error {
		visible := map[string]bool{}
		for index := range notes.Notes {
			note := &notes.Notes[index]
			shown, err := view.shown(*note)
			if err != nil {
				return err
			}
			if !shown && !note.Checked {
				if shown, err = view.kept(*note, state); err != nil {
					return err
				}
			}
			visible[note.key()] = shown
			if shown && !note.Checked {
				if err := view.follow(note); err != nil {
					return err
				}
			}
		}
		add := func(note OpenTest) {
			note.At, note.Commit, note.Red, note.Start = now, view.head, work.State(), start
			index := slices.IndexFunc(notes.Notes, func(known OpenTest) bool { return known.key() == note.key() })
			if index < 0 {
				notes.Notes = append(notes.Notes, note)
				return
			}
			if known := notes.Notes[index]; visible[note.key()] {
				// It is the same failure, so it keeps its age and the files of earlier turns.
				note.At, note.Start, note.Greens = known.At, known.Start, known.Greens
				for path, file := range known.Files {
					if note.Files != nil {
						note.Files[path] = file.with(note.Files[path].Left)
					}
				}
			}
			notes.Notes[index] = note
		}
		for _, violation := range accepted {
			handoff := state.Handoffs[violation.RuleID]
			for _, point := range handoff.Points {
				seen := point.Observation
				if point.Conflict {
					seen = "conflict with the task"
				} else if point.Flaky != "" {
					seen = point.Flaky
				}
				add(OpenTest{Test: point.Test, Rule: violation.RuleID, Command: handoff.Command, Checked: true, Seen: seen})
			}
		}
		for _, violation := range left {
			_, refusal := handoffResult(root, sessionID, violation)
			names := violation.FailedIDs
			if len(names) == 0 {
				names = []string{""}
			}
			for _, name := range names {
				files, err := view.filesOf(state.StartHead, violation.MatchedPaths)
				if err != nil {
					return err
				}
				add(OpenTest{Test: name, Rule: violation.RuleID, Command: violation.FailedCommand, Files: files, Refused: refusal != ""})
			}
		}
		return nil
	})
}

// with adds later contents of a file. The content before the failure is none.
func (file noteFile) with(later []string) noteFile {
	left := slices.Clone(file.Left)
	for _, blob := range later {
		if blob != file.Before && !slices.Contains(left, blob) {
			left = append(left, blob)
		}
	}
	file.Left = left[max(0, len(left)-maxNoteLeft):]
	return file
}

// filesOf records changed files as they are now and as they were at the start.
func (view *noteView) filesOf(start string, paths []string) (map[string]noteFile, error) {
	paths = slices.Clone(paths[:min(len(paths), maxNoteFiles)])
	present, err := view.blobs(paths)
	if err != nil {
		return nil, err
	}
	before := map[string]string{}
	if start != "" {
		if before, err = view.tree(start); err != nil {
			return nil, err
		}
	}
	files := make(map[string]noteFile, len(paths))
	for _, path := range paths {
		if present[path] != before[path] {
			files[path] = noteFile{Left: []string{present[path]}, Before: before[path]}
		}
	}
	return files, nil
}

// follow takes over the present content of the files of a note.
func (view *noteView) follow(note *OpenTest) error {
	paths := make([]string, 0, len(note.Files))
	for path := range note.Files {
		paths = append(paths, path)
	}
	present, err := view.blobs(paths)
	if err != nil {
		return err
	}
	for _, path := range paths {
		note.Files[path] = note.Files[path].with([]string{present[path]})
	}
	if len(paths) > 0 {
		note.Commit = view.head
	}
	return nil
}

// noteGreenRun stores the content on which a command passed with every note that it answers
// and that is shown here. A run on another branch leaves the others alone. changed are the
// paths that changed while the command ran.
func noteGreenRun(root, command string, changedDuringRun []string) error {
	if !hasOpenNotes(root) {
		return nil
	}
	view, err := newNoteView(root)
	if err != nil {
		return err
	}
	work, err := CaptureWorkContent(root)
	if err != nil {
		return err
	}
	return changeOpenNotes(root, func(notes *openNotes) error {
		for index := range notes.Notes {
			note := &notes.Notes[index]
			rule, known := view.rule(note.Rule)
			if !known || !view.answers(*note, rule, command) {
				continue
			}
			if moved, err := view.covers(rule, changedDuringRun); err != nil || len(moved) > 0 {
				return err
			}
			shown, err := view.shown(*note)
			if err != nil {
				return err
			}
			if !shown {
				continue
			}
			covered, err := view.covered(rule, "")
			if err != nil {
				return err
			}
			green := noteGreen{Covered: covered}
			changed, err := work.ChangedSince(note.Red)
			if err != nil {
				return err
			}
			ofRule, err := view.covers(rule, changed)
			if err != nil {
				return err
			}
			if len(ofRule) == 0 && len(changed) > 0 {
				if green.Others, err = view.blobs(changed[:min(len(changed), maxNoteFiles)]); err != nil {
					return err
				}
			}
			note.Greens = append(note.Greens, green)
			note.Greens = note.Greens[max(0, len(note.Greens)-maxNoteGreens):]
		}
		return nil
	})
}

// answers reports whether a success of command answers a note. For a rule that covers
// dependent packages the command for the packages of the note is enough.
func (view *noteView) answers(note OpenTest, rule policy.Rule, command string) bool {
	if runtime.ProvesCommandRule(view.root, rule, command) {
		return true
	}
	paths := make([]string, 0, len(note.Files))
	for path := range note.Files {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	if len(paths) == 0 {
		return false
	}
	advised := runtime.WorkspaceTestCommand(view.root, rule, paths)
	return advised != "" && runtime.RunnableCommand(view.root, command) == advised
}

// OpenTests lists the notes that concern this checkout, the oldest first, and how many older
// ones were dropped. gone are tests whose name stands nowhere any more; their notes end.
func OpenTests(root string) (shown, gone []OpenTest, dropped int, err error) {
	path := openNotesPath(root)
	notes, err := readOpenNotes(path)
	if err != nil || len(notes.Notes) == 0 {
		return nil, nil, 0, err
	}
	view, err := newNoteView(root)
	if err != nil {
		return nil, nil, 0, err
	}
	for _, note := range notes.Notes {
		visible, err := view.shown(note)
		if err != nil {
			return nil, nil, 0, err
		}
		switch {
		case !visible:
		case note.Test != "" && !view.names(note.Test):
			gone = append(gone, note)
		default:
			shown = append(shown, note)
		}
	}
	slices.SortStableFunc(shown, func(a, b OpenTest) int { return a.At.Compare(b.At) })
	if len(gone) > 0 {
		err = changeOpenNotes(root, func(notes *openNotes) error {
			notes.Notes = slices.DeleteFunc(notes.Notes, func(note OpenTest) bool {
				return slices.ContainsFunc(gone, func(one OpenTest) bool { return one.Test == note.Test && one.Rule == note.Rule })
			})
			return nil
		})
	}
	return shown, gone, notes.Dropped, err
}

// names reports whether the name of a test still stands in a file.
func (view *noteView) names(test string) bool {
	_, name, found := strings.Cut(test, "::")
	if !found {
		name = test
	}
	if levels := strings.Split(name, " > "); len(levels) > 1 {
		name = levels[len(levels)-1]
	} else {
		if levels := strings.Split(name, "::"); len(levels) > 1 {
			name = levels[len(levels)-1]
		}
		name, _, _ = strings.Cut(name, "[")
		name, _, _ = strings.Cut(name, "/")
	}
	_, err := gitCommandOutput(view.root, "grep", "-q", "-F", "--untracked", "-e", name)
	return err == nil
}

// Text describes a note in a few words.
func (note OpenTest) Text() string {
	name := note.Test
	if name == "" {
		name = "`" + note.Command + "`"
	}
	name = testresult.Display(name)
	day := note.At.Local().Format(time.DateOnly)
	if note.Checked {
		return fmt.Sprintf("%s left open after a check on %s (%s)", name, day, testresult.Display(note.Seen))
	}
	if note.Refused {
		return fmt.Sprintf("%s left red on %s, its reason was not confirmed", name, day)
	}
	return fmt.Sprintf("%s left red on %s, not checked", name, day)
}

// openNotesLine is what the start of a session says about earlier work.
func openNotesLine(root, runtimeName string) string {
	if runtimeName != "claude" && runtimeName != "codex" || !hasOpenNotes(root) {
		return ""
	}
	// Retention drops the state of a repository that nobody uses.
	now := time.Now()
	touched := os.Chtimes(openNotesPath(root), now, now)
	shown, gone, dropped, err := OpenTests(root)
	if err = errors.Join(err, touched); err != nil {
		return "The notes about open tests of earlier work cannot be read: " + testresult.Display(err.Error())
	}
	if len(shown)+len(gone) == 0 {
		return ""
	}
	var parts []string
	for _, note := range shown[:min(len(shown), maxNotesShown)] {
		parts = append(parts, note.Text())
	}
	if more := len(shown) - maxNotesShown; more > 0 {
		parts = append(parts, fmt.Sprintf("%d more", more))
	}
	line := ""
	if len(parts) > 0 {
		line = "Failing tests of earlier work here, for your information: " + strings.Join(parts, "; ") + ". `reconc status .` lists them."
	}
	if dropped > 0 {
		line += fmt.Sprintf(" %d older ones were dropped.", dropped)
	}
	if len(gone) > 0 {
		var names []string
		for _, note := range gone[:min(len(gone), maxNotesShown)] {
			names = append(names, testresult.Display(note.Test))
		}
		line = strings.TrimSpace(line + " No longer there, so no longer noted: " + strings.Join(names, ", ") + ".")
	}
	return line
}

// openNotesDiagnostic reports a note that was not written. The Stop itself is decided.
func openNotesDiagnostic(err error) string {
	if err == nil {
		return ""
	}
	return " The note about open tests was not written: " + testresult.Display(err.Error())
}
