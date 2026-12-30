package tasklifecycle

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RunDisposition is the bounded TASK state consumed by autonomous run control.
type RunDisposition string

const (
	RunContinue RunDisposition = "continue"
	RunClaim    RunDisposition = "claim"
	RunBlocked  RunDisposition = "blocked"
	RunComplete RunDisposition = "complete"
	RunAbsent   RunDisposition = "absent"
	RunInvalid  RunDisposition = "invalid"
)

const runDependencyBlocker = "queued TASKs have unfinished dependencies"

// RunState is a compact, typed continuation snapshot. It intentionally omits
// completed history, acceptance prose, notes, and other token-heavy fields.
type RunState struct {
	Profile     Profile        `json:"profile,omitempty"`
	Disposition RunDisposition `json:"disposition"`
	TaskID      string         `json:"task_id,omitempty"`
	TaskTitle   string         `json:"task_title,omitempty"`
	TaskPath    string         `json:"task_path,omitempty"`
	SubTask     string         `json:"sub_task,omitempty"`
	Blocker     string         `json:"blocker,omitempty"`
	OpenTasks   int            `json:"open_tasks"`
}

// InspectRunState reads the configured lifecycle once and reduces it to the
// exact information required by the Stop hotpath.
func InspectRunState(repoRoot string) (RunState, error) {
	root, err := canonicalRepoRoot(repoRoot)
	if err != nil {
		return RunState{}, err
	}
	return InspectRunStateResolved(root)
}

// InspectRunStateResolved reads the compact run snapshot from an already
// canonical repository root.
func InspectRunStateResolved(root string) (RunState, error) {
	_, state, err := InspectRunSnapshotResolved(root)
	return state, err
}

// InspectRunSnapshotResolved returns the run snapshot together with the
// configuration it was read with, so a caller that needs both does not load
// .reconc.yml once more.
func InspectRunSnapshotResolved(root string) (Config, RunState, error) {
	cfg, err := LoadConfig(root)
	for attempt := 1; err != nil && attempt < maxConcurrentReadAttempts && taskBoardIdentity(root) != "config:"+err.Error(); attempt++ {
		// The configuration changed while it was read.
		cfg, err = LoadConfig(root)
	}
	if err != nil {
		return Config{}, RunState{}, err
	}
	state, err := inspectRunState(root, cfg)
	return cfg, state, err
}

func inspectRunState(root string, cfg Config) (RunState, error) {
	for attempt := 1; ; attempt++ {
		before := taskBoardIdentityWith(root, cfg)
		state, ok, err := inspectActiveSectionsRunState(root, cfg)
		transient, retry := transientTaskReadFailure(root, err, before)
		if retry && attempt < maxConcurrentReadAttempts {
			if current, loadErr := LoadConfig(root); loadErr == nil {
				cfg = current
			}
			continue
		}
		if retry {
			err = transient
		}
		if ok || err != nil {
			return state, err
		}
		break
	}
	board, err := inspectResolved(root)
	if err != nil {
		return RunState{}, err
	}
	if board == nil {
		return RunState{Disposition: RunAbsent}, nil
	}
	return RunStateFromBoard(board), nil
}

// RunStateFromBoard reduces one validated board to the same pure continuation
// decision used by briefing and run control. It never mutates the board or
// promotes a task.
func RunStateFromBoard(board *Board) RunState {
	if board == nil {
		return RunState{Disposition: RunAbsent}
	}
	openTasks := len(board.Queue) + len(board.Blocked)
	if board.Active != nil {
		openTasks++
		return RunState{
			Profile: board.Profile, Disposition: RunContinue,
			TaskID: board.Active.ID, TaskTitle: board.Active.Title,
			TaskPath: board.Active.Path, SubTask: currentSubTask(board.Active),
			OpenTasks: openTasks,
		}
	}
	if len(board.Queue) > 0 {
		next, err := selectNext(board, "", false)
		if err != nil {
			return RunState{
				Profile: board.Profile, Disposition: RunInvalid,
				Blocker: err.Error(), OpenTasks: openTasks,
			}
		}
		if next != nil {
			return RunState{
				Profile: board.Profile, Disposition: RunClaim,
				TaskID: next.ID, TaskTitle: next.Title, TaskPath: next.Path,
				OpenTasks: openTasks,
			}
		}
		waiting := board.Queue[0]
		return RunState{
			Profile: board.Profile, Disposition: RunBlocked,
			TaskID: waiting.ID, TaskTitle: waiting.Title, TaskPath: waiting.Path,
			Blocker: runDependencyBlocker, OpenTasks: openTasks,
		}
	}
	if len(board.Blocked) > 0 {
		blocked := board.Blocked[0]
		return RunState{
			Profile: board.Profile, Disposition: RunBlocked,
			TaskID: blocked.ID, TaskTitle: blocked.Title, TaskPath: blocked.Path,
			Blocker:   truncateBriefing(strings.TrimSpace(blocked.Blocker)),
			OpenTasks: openTasks,
		}
	}
	return RunState{Profile: board.Profile, Disposition: RunComplete}
}

// inspectActiveSectionsRunState validates only the live sections-v1 row and
// detail. Queue or terminal states fall back to the complete parser. This
// keeps the common Stop path independent of archived history size without
// weakening mutation and terminal validation.
func inspectActiveSectionsRunState(root string, cfg Config) (RunState, bool, error) {
	if !cfg.Enabled {
		return RunState{Disposition: RunAbsent}, true, nil
	}
	if cfg.Profile != ProfileAuto && cfg.Profile != ProfileSections {
		return RunState{}, false, nil
	}
	overviewPath := filepath.Join(root, filepath.FromSlash(cfg.OverviewPath))
	pathGuard := newTaskPathGuard(root, 8)
	paths := []struct {
		label string
		path  string
	}{
		{label: "TASK runtime state", path: filepath.Join(root, filepath.FromSlash(transactionRel))},
		{label: "TASK detail_dir", path: filepath.Join(root, filepath.FromSlash(cfg.DetailDir))},
		{label: "TASK done_dir", path: filepath.Join(root, filepath.FromSlash(cfg.DoneDir))},
		{label: cfg.OverviewPath, path: overviewPath},
	}
	for _, item := range paths {
		if err := pathGuard.reject(item.path); err != nil {
			return RunState{}, false, fmt.Errorf("unsafe %s: %w", item.label, err)
		}
	}
	pendingTransaction, err := transactionExists(root)
	if err != nil {
		return RunState{}, true, err
	}
	if pendingTransaction {
		return RunState{}, false, nil
	}
	overview, err := captureTaskFileSnapshot(overviewPath, true)
	if errors.Is(err, os.ErrNotExist) {
		// Without a configured overview there is no board to read; the complete
		// parser reports a configured one that is missing.
		return RunState{Disposition: RunAbsent}, !cfg.Configured, nil
	}
	if err != nil {
		return RunState{}, false, fmt.Errorf("read %s: %w", cfg.OverviewPath, err)
	}
	if err := pathGuard.revalidate(); err != nil {
		return RunState{}, true, &ValidationError{Issues: concurrentMutationIssue(cfg)}
	}
	body := overview.body
	if cfg.Profile == ProfileAuto && (!bytes.Contains(body, []byte("\n## Active\n")) || bytes.Contains(body, []byte("\nCurrent:"))) {
		return RunState{}, false, nil
	}
	snapshot, ok := scanActiveSectionsRows(body, cfg)
	if !ok || snapshot.Active.Path == "" {
		return RunState{}, false, nil
	}
	snapshots := []taskFileSnapshot{overview}
	subTask, activeSubs, ok, err := inspectRunSectionsDetail(root, cfg, snapshot.Active, pathGuard, &snapshots)
	if err != nil {
		return RunState{}, true, err
	}
	if !ok || activeSubs != 1 || subTask == "" {
		return RunState{}, false, nil
	}
	for _, task := range snapshot.Queue {
		_, activeSubs, valid, detailErr := inspectRunSectionsDetail(root, cfg, task, pathGuard, &snapshots)
		if detailErr != nil {
			return RunState{}, true, detailErr
		}
		if !valid || activeSubs != 0 {
			return RunState{}, false, nil
		}
	}
	for _, task := range snapshot.Blocked {
		_, activeSubs, valid, detailErr := inspectRunSectionsDetail(root, cfg, task, pathGuard, &snapshots)
		if detailErr != nil {
			return RunState{}, true, detailErr
		}
		if !valid || activeSubs > 1 {
			return RunState{}, false, nil
		}
	}
	for _, task := range snapshot.Done {
		// The full parser reports a missing archived detail; defer to it.
		if !runSectionsArchiveExists(root, cfg, task) {
			return RunState{}, false, nil
		}
	}
	if err := pathGuard.revalidate(); err != nil {
		return RunState{}, true, &ValidationError{Issues: concurrentMutationIssue(cfg)}
	}
	if issues := concurrentReadIssues(root, cfg, snapshots, pathGuard); len(issues) > 0 {
		return RunState{}, true, &ValidationError{Issues: issues}
	}
	return RunState{
		Profile: ProfileSections, Disposition: RunContinue,
		TaskID: snapshot.Active.ID, TaskTitle: snapshot.Active.Title, TaskPath: snapshot.Active.Path,
		SubTask: subTask, OpenTasks: snapshot.OpenTasks,
	}, true, nil
}

type runPathGuard = taskPathGuard

type runSection uint8

const (
	runSectionNone runSection = iota
	runSectionActive
	runSectionQueue
	runSectionBlocked
	runSectionDone
)

type runRowIdentity struct {
	id   []byte
	path []byte
}

type runSectionsSnapshot struct {
	Active    Task
	Queue     []Task
	Blocked   []Task
	Done      []Task
	OpenTasks int
}

func scanActiveSectionsRows(body []byte, cfg Config) (runSectionsSnapshot, bool) {
	section := runSectionNone
	sectionSeen := [5]bool{}
	identities := make([]runRowIdentity, 0, 16)
	snapshot := runSectionsSnapshot{}
	doneTasks := 0
	var previousDoneID []byte
	for len(body) > 0 {
		line := body
		if newline := bytes.IndexByte(body, '\n'); newline >= 0 {
			line, body = body[:newline], body[newline+1:]
		} else {
			body = nil
		}
		line = bytes.TrimSuffix(line, []byte("\r"))
		switch {
		case bytes.Equal(line, []byte("## Active")):
			if sectionSeen[runSectionActive] {
				return runSectionsSnapshot{}, false
			}
			section = runSectionActive
			sectionSeen[section] = true
			continue
		case bytes.Equal(line, []byte("## Queue")):
			if sectionSeen[runSectionQueue] {
				return runSectionsSnapshot{}, false
			}
			section = runSectionQueue
			sectionSeen[section] = true
			continue
		case bytes.Equal(line, []byte("## Blocked")):
			if sectionSeen[runSectionBlocked] {
				return runSectionsSnapshot{}, false
			}
			section = runSectionBlocked
			sectionSeen[section] = true
			continue
		case bytes.Equal(line, []byte("## Done")):
			if sectionSeen[runSectionDone] {
				return runSectionsSnapshot{}, false
			}
			section = runSectionDone
			sectionSeen[section] = true
			continue
		}
		if !bytes.HasPrefix(line, []byte("- [")) {
			if bytes.Contains(line, []byte("->")) && missedTaskRow(string(line)) {
				// The full parser names it.
				return runSectionsSnapshot{}, false
			}
			continue
		}
		var wantPrefix []byte
		switch section {
		case runSectionActive:
			wantPrefix = []byte("- [~] ")
		case runSectionQueue:
			wantPrefix = []byte("- [ ] ")
		case runSectionBlocked:
			wantPrefix = []byte("- [!] ")
		case runSectionDone:
			wantPrefix = []byte("- [x] ")
		}
		if len(wantPrefix) == 0 || !bytes.HasPrefix(line, wantPrefix) {
			return runSectionsSnapshot{}, false
		}
		row, ok := parseRunSectionsRow(line[len(wantPrefix):])
		if !ok || !runSectionsTargetAllowed(cfg, row.path, section == runSectionDone) {
			return runSectionsSnapshot{}, false
		}
		for _, identity := range identities {
			if bytes.Equal(identity.id, row.id) || bytes.Equal(identity.path, row.path) {
				return runSectionsSnapshot{}, false
			}
		}
		identities = append(identities, runRowIdentity{id: row.id, path: row.path})
		if section == runSectionDone {
			// The full parser rejects Done rows that are not newest-first; the
			// fast path defers to it instead of disagreeing.
			if previousDoneID != nil && bytes.Compare(row.id, previousDoneID) >= 0 {
				return runSectionsSnapshot{}, false
			}
			previousDoneID = row.id
			doneTasks++
			snapshot.Done = append(snapshot.Done, Task{ID: string(row.id), Path: filepath.ToSlash(string(row.path))})
			continue
		}
		snapshot.OpenTasks++
		task := Task{ID: string(row.id), Title: string(row.title), Path: filepath.ToSlash(string(row.path))}
		switch section {
		case runSectionActive:
			if snapshot.Active.Path != "" {
				return runSectionsSnapshot{}, false
			}
			snapshot.Active = task
		case runSectionQueue:
			snapshot.Queue = append(snapshot.Queue, task)
		case runSectionBlocked:
			snapshot.Blocked = append(snapshot.Blocked, task)
		}
	}
	for section := runSectionActive; section <= runSectionDone; section++ {
		if !sectionSeen[section] {
			return runSectionsSnapshot{}, false
		}
	}
	if doneTasks > cfg.DoneVisible {
		return runSectionsSnapshot{}, false
	}
	return snapshot, true
}

func runSectionsTargetAllowed(cfg Config, target []byte, done bool) bool {
	path := filepath.Clean(filepath.FromSlash(string(target)))
	if filepath.IsAbs(path) {
		return false
	}
	overviewDir := filepath.Dir(filepath.FromSlash(cfg.OverviewPath))
	rel := filepath.Clean(filepath.Join(overviewDir, path))
	detailDir := filepath.Clean(filepath.FromSlash(cfg.DetailDir))
	doneDir := filepath.Clean(filepath.FromSlash(cfg.DoneDir))
	if done {
		return pathWithinDir(rel, doneDir)
	}
	return pathWithinDir(rel, detailDir) && !pathWithinDir(rel, doneDir)
}

type parsedRunRow struct {
	id    []byte
	title []byte
	path  []byte
}

func parseRunSectionsRow(row []byte) (parsedRunRow, bool) {
	if len(row) < 8 || row[0] < '0' || row[0] > '9' || row[1] < '0' || row[1] > '9' || row[2] < '0' || row[2] > '9' || row[3] != ' ' {
		return parsedRunRow{}, false
	}
	separator := bytes.LastIndex(row[4:], []byte(" -> "))
	if separator < 0 {
		return parsedRunRow{}, false
	}
	separator += 4
	title := bytes.TrimSpace(row[4:separator])
	target := row[separator+4:]
	// The full parser anchors the target exactly; surrounding whitespace must
	// send the row there instead of being trimmed into agreement.
	if len(title) == 0 || len(target) == 0 || !bytes.Equal(target, bytes.TrimSpace(target)) || !bytes.HasSuffix(target, []byte(".md")) {
		return parsedRunRow{}, false
	}
	return parsedRunRow{id: row[:3], title: title, path: target}, true
}

func runSectionsArchiveExists(root string, cfg Config, task Task) bool {
	target := filepath.Clean(filepath.FromSlash(task.Path))
	if filepath.IsAbs(target) {
		return false
	}
	abs := filepath.Join(root, filepath.Dir(filepath.FromSlash(cfg.OverviewPath)), target)
	info, err := os.Lstat(abs)
	return err == nil && info.Mode().IsRegular()
}

func inspectRunSectionsDetail(root string, cfg Config, task Task, pathGuard *runPathGuard, snapshots *[]taskFileSnapshot) (string, int, bool, error) {
	target := filepath.Clean(filepath.FromSlash(task.Path))
	overviewDir := filepath.Dir(filepath.FromSlash(cfg.OverviewPath))
	detailDir := filepath.Clean(filepath.FromSlash(cfg.DetailDir))
	doneDir := filepath.Clean(filepath.FromSlash(cfg.DoneDir))
	abs := filepath.Clean(filepath.Join(root, overviewDir, target))
	rel, relErr := filepath.Rel(root, abs)
	if relErr != nil || filepath.IsAbs(target) || !pathWithinDir(rel, detailDir) || pathWithinDir(rel, doneDir) {
		return "", 0, false, nil
	}
	if err := pathGuard.reject(abs); err != nil {
		return "", 0, true, fmt.Errorf("unsafe %s: %w", task.Path, err)
	}
	snapshot, err := captureTaskFileSnapshot(abs, true)
	if err != nil {
		return "", 0, true, fmt.Errorf("read %s: %w", task.Path, err)
	}
	*snapshots = append(*snapshots, snapshot)
	body := snapshot.body
	if err := pathGuard.revalidate(); err != nil {
		return "", 0, true, &ValidationError{Issues: concurrentMutationIssue(cfg)}
	}
	expectedH1 := "# TASK " + task.ID + ": " + task.Title
	if first, _, _ := bytes.Cut(body, []byte{'\n'}); strings.TrimSpace(string(first)) != expectedH1 {
		return "", 0, false, nil
	}
	var headings [][]byte
	inSubTasks := false
	current := ""
	activeSubTasks := 0
	subTasks := 0
	for len(body) > 0 {
		line := body
		if newline := bytes.IndexByte(body, '\n'); newline >= 0 {
			line, body = body[:newline], body[newline+1:]
		} else {
			body = nil
		}
		line = bytes.TrimSuffix(line, []byte("\r"))
		if bytes.HasPrefix(line, []byte("## ")) {
			heading := bytes.TrimSpace(line[3:])
			if len(heading) == 0 || containsByteSlice(headings, heading) {
				return "", 0, false, nil
			}
			headings = append(headings, heading)
			inSubTasks = bytes.Equal(heading, []byte("Sub-Tasks"))
			continue
		}
		if !inSubTasks {
			continue
		}
		trimmed := bytes.TrimSpace(line)
		if !bytes.HasPrefix(trimmed, []byte("- [")) {
			if bytes.IndexByte(trimmed, '[') > 0 && missedSubTask(string(trimmed)) {
				return "", 0, false, nil
			}
			continue
		}
		if len(trimmed) <= 6 || trimmed[0] != '-' || trimmed[1] != ' ' || trimmed[2] != '[' || trimmed[4] != ']' || trimmed[5] != ' ' || (trimmed[3] != ' ' && trimmed[3] != '~' && trimmed[3] != 'x') {
			return "", 0, false, nil
		}
		subTasks++
		if trimmed[3] == '~' {
			current = strings.TrimSpace(string(trimmed[6:]))
			activeSubTasks++
		}
	}
	for _, required := range sectionsForProfile[ProfileSections] {
		if !containsByteSlice(headings, []byte(required)) {
			return "", 0, false, nil
		}
	}
	for _, required := range cfg.Completion.RequiredSections {
		if !containsByteSlice(headings, []byte(required)) {
			return "", 0, false, nil
		}
	}
	if subTasks == 0 || (activeSubTasks > 0 && current == "") {
		return "", 0, false, nil
	}
	return current, activeSubTasks, true, nil
}

func containsByteSlice(values [][]byte, target []byte) bool {
	for _, value := range values {
		if bytes.Equal(value, target) {
			return true
		}
	}
	return false
}
