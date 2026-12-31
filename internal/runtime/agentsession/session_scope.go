package agentsession

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/privatefs"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/workstate"
)

// maxConcurrentSessions bounds the other sessions one evaluation reads to
// attribute a change nobody reported in this session.
const maxConcurrentSessions = 32

func sessionBaselinePath(root, sessionID string) string {
	return filepath.Join(projectDir(root), "session-baselines", sessionFileKey(sessionID)+".json")
}

// sessionBaseline is the content a session starts from and the time it was
// observed. Without a head the content could not be recorded, because Git did
// not answer in time or reports too many changes. The session then answers for
// every changed file that is newer than that time.
type sessionBaseline struct {
	workstate.State
	ObservedAtUnixNano int64 `json:"observed_at_unix_nano,omitempty"`
	// Unproven are paths of which a commit of this session holds other content
	// than the one that was judged. Taking the file back brings it forward.
	Unproven []string `json:"unproven,omitempty"`
	// Began is the content at the start of the session once the state above is
	// another one: that of a passing Stop, or that of the session it continues.
	Began *workstate.State `json:"began,omitempty"`
	// Inherited is true if the session continues unverified work of another one.
	Inherited bool `json:"inherited,omitempty"`
}

// start is the content at the start of the session.
func (baseline sessionBaseline) start() workstate.State {
	if baseline.Began != nil {
		return *baseline.Began
	}
	return baseline.State
}

// saveSessionBaseline records the content a new session starts from. Outside
// Git there is none, and the session answers only for the writes its host
// reports. A session that continues unverified work also answers for what changed
// since the baseline of the session before.
func saveSessionBaseline(root, sessionID string, startedAt time.Time, snapshot stopPolicyGitSnapshot, continued *sessionBaseline) error {
	if err := removeSessionBaseline(root, sessionID); err != nil {
		return err
	}
	current, err := workStateFromSnapshot(root, snapshot, nil)
	if err != nil && !gitMetadataPresent(root) {
		return nil
	}
	baseline := sessionBaseline{State: current.state, ObservedAtUnixNano: startedAt.UnixNano()}
	if continued != nil {
		baseline = *continued
		baseline.Began, baseline.Inherited = &current.state, true
	}
	return writeSessionBaseline(root, sessionID, baseline)
}

func writeSessionBaseline(root, sessionID string, baseline sessionBaseline) error {
	path := sessionBaselinePath(root, sessionID)
	data, err := json.Marshal(baseline)
	if err == nil && len(data) > commandreceipt.WorktreeMaxSize {
		baseline.Began = nil
		data, err = json.Marshal(baseline)
	}
	if err == nil && len(data) > commandreceipt.WorktreeMaxSize {
		data, err = json.Marshal(sessionBaseline{ObservedAtUnixNano: baseline.ObservedAtUnixNano})
	}
	if err != nil {
		return fmt.Errorf("marshal session baseline: %w", err)
	}
	if err := ensurePrivateStateDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("create session baseline directory: %w", err)
	}
	if _, err := privatefs.WritePrivateOrderedIfChanged(path, data, 0o600); err != nil {
		return fmt.Errorf("write session baseline: %w", err)
	}
	return nil
}

func removeSessionBaseline(root, sessionID string) error {
	if err := os.Remove(sessionBaselinePath(root, sessionID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove session baseline: %w", err)
	}
	return nil
}

func loadSessionBaseline(root, sessionID string) (sessionBaseline, bool) {
	data, err := boundedio.ReadRegularFile(sessionBaselinePath(root, sessionID), commandreceipt.WorktreeMaxSize)
	if err != nil {
		return sessionBaseline{}, false
	}
	var baseline sessionBaseline
	if err := json.Unmarshal(data, &baseline); err != nil || baseline.Head == "" && baseline.ObservedAtUnixNano == 0 {
		return sessionBaseline{}, false
	}
	return baseline, true
}

// sessionScope decides which changed paths a session answers for.
type sessionScope struct {
	root      string
	sessionID string
	baseline  sessionBaseline
	known     bool
	openedAt  time.Time
	// alone keeps the scope from asking what the session did in other checkouts.
	alone bool

	snapshot stopPolicyGitSnapshot
	changed  []string
	dirty    map[string]struct{}
	// current has no head when the content cannot be recorded.
	current  workstate.State
	observed bool
	// asFound is true if nothing is left of what the session changed.
	asFound bool
	// committed holds what commits made here changed, up to committedAt.
	committed   map[string]struct{}
	committedAt string
	// origins are the checkouts from which unverified work of the session arrived.
	origins map[string]struct{}
}

func newSessionScope(root, sessionID string) *sessionScope {
	scope := &sessionScope{root: root, sessionID: sessionID, openedAt: time.Now()}
	if sessionID != "" {
		scope.baseline, scope.known = loadSessionBaseline(root, sessionID)
	}
	return scope
}

// apply adds the changes no host reported to the recorded writes and names the
// recorded writes a commit already contains.
func (scope *sessionScope) apply(state SessionState, snapshot stopPolicyGitSnapshot, scanCache *stopPolicyScanCache) SessionState {
	if !scope.known || !snapshot.StatusOK || !scope.observe(snapshot, scanCache) || len(scope.changed) == 0 || scope.asFound {
		return state
	}
	recorded := make(map[string]string, len(state.WritePaths))
	for index, path := range repositoryRelativePaths(scope.root, state.WritePaths) {
		recorded[path] = state.WritePaths[index]
	}
	var unreported, clean, undone []string
	for _, path := range scope.changed {
		written, reported := recorded[path]
		_, dirty := scope.dirty[path]
		switch {
		case !dirty && slices.Contains(scope.baseline.Unproven, path):
			undone = append(undone, path)
		case dirty && !reported:
			unreported = append(unreported, path)
		case !dirty && reported && state.WriteEpochs[written] > state.VerifiedEpoch:
			state.committedPaths = append(state.committedPaths, written)
		case !dirty:
			// Reported or not: a passing Stop judged another content.
			clean = append(clean, path)
		}
	}
	scope.origins = map[string]struct{}{}
	committed := append(scope.writtenHere(clean), undone...)
	own := pathSet(withoutForeignWrites(scope.root, scope.sessionID, slices.Concat(unreported, committed)))
	if len(own) == 0 {
		return state
	}
	foreign := func(path string) bool {
		_, mine := own[path]
		return !mine
	}
	unreported = slices.DeleteFunc(unreported, foreign)
	committed = slices.DeleteFunc(committed, foreign)
	// An unreported change may be newer than any result without a receipt.
	epoch := state.EvidenceEpoch
	if epoch < runtime.ExplicitEvidenceEpoch-1 {
		epoch++
	}
	state.WriteEpochs = cloneWriteEpochs(state.WriteEpochs)
	for path := range own {
		state.WriteEpochs[path] = epoch
	}
	state.committedPaths = append(state.committedPaths, committed...)
	state.gitPaths, state.origins = unreported, slices.Sorted(maps.Keys(scope.origins))
	state.WritePaths = sortedUniqueExact(append(append([]string{}, state.WritePaths...), unreported...))
	return state
}

const (
	maxReflogTail        = 256 << 10
	maxReflogComparisons = 16
)

// writtenHere keeps the paths that hold the content of HEAD through this session: one
// of its commits changed them, it took them back, or it wrote them in another checkout
// without a passing Stop there. The others arrived by a pull, a merge, or a checkout.
func (scope *sessionScope) writtenHere(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	here := scope.committedHere(slices.Clone(paths))
	committed := pathSet(here)
	rest := slices.DeleteFunc(slices.Clone(paths), func(path string) bool { _, known := committed[path]; return known })
	if len(rest) == 0 {
		return here
	}
	arrived := map[string]struct{}{}
	if scope.baseline.Head != scope.current.Head {
		between, err := pathsBetweenCommits(scope.root, scope.baseline.Head, scope.current.Head)
		if err != nil {
			return paths
		}
		arrived = pathSet(between)
	}
	var elsewhere map[string][]string
	start := scope.baseline.start()
	for _, path := range rest {
		if _, commits := arrived[path]; !commits {
			if found, dirty := start.Paths[path]; dirty && found == scope.baseline.Paths[path] && !scope.baseline.Inherited {
				// The change that is gone was there before the session.
				continue
			}
		} else {
			if scope.alone {
				continue
			}
			if elsewhere == nil {
				elsewhere = unverifiedElsewhere(scope.root, scope.sessionID)
			}
			checkouts, own := elsewhere[path]
			if !own {
				continue
			}
			for _, checkout := range checkouts {
				scope.origins[checkout] = struct{}{}
			}
		}
		here = append(here, path)
	}
	return here
}

// maxProjectDirs bounds the projects that one search for other checkouts looks at.
const maxProjectDirs = 4096

// unverifiedElsewhere lists what the session wrote in other checkouts and no passing
// Stop judged, such as the branch of an agent's worktree. The worktree may be gone, and
// then no Stop can judge the work there anymore. Every path comes with its checkouts.
func unverifiedElsewhere(root, sessionID string) map[string][]string {
	unverified := map[string][]string{}
	statePath := sessionStatePath(root, sessionID)
	projects := filepath.Dir(projectDir(root))
	inProject, err := filepath.Rel(projectDir(root), statePath)
	if err != nil {
		return unverified
	}
	entries, err := boundedio.ReadDirNoSymlink(projects, maxProjectDirs)
	if err != nil {
		return unverified
	}
	for _, entry := range entries {
		other := filepath.Join(projects, entry.Name(), inProject)
		if other == statePath {
			continue
		}
		if _, err := os.Lstat(other); err != nil {
			continue
		}
		checkout := recordedIdentity(other).RepoRoot
		if !filepath.IsAbs(checkout) || sessionStatePath(checkout, sessionID) != other {
			continue
		}
		for _, path := range unverifiedIn(checkout, sessionID, other) {
			unverified[path] = append(unverified[path], checkout)
		}
	}
	return unverified
}

// unverifiedIn lists the unverified work of a session in one checkout by paths
// relative to it.
func unverifiedIn(checkout, sessionID, statePath string) []string {
	if _, err := os.Lstat(checkout); err == nil {
		state, err := inspectSessionStateResolved(checkout, sessionID)
		if err != nil {
			return nil
		}
		if state, err = loadCompleteSessionEvidence(checkout, state); err != nil {
			return nil
		}
		// That checkout may in turn have received work from here.
		scope := newSessionScope(checkout, sessionID)
		scope.alone = true
		writes, committed := scope.unverified(state, completionPolicyGitSnapshotFor(checkout))
		return repositoryRelativePaths(checkout, append(writes, committed...))
	}
	// Only what the host reported is left of a checkout that is gone.
	data, err := boundedio.ReadRegularFile(statePath, maxLegacySessionStateBytes)
	if err != nil {
		return nil
	}
	var state SessionState
	if err := json.Unmarshal(data, &state); err != nil || state.SessionID != sessionID {
		return nil
	}
	if complete, err := loadCompleteSessionEvidence(checkout, state); err == nil {
		state = complete
	}
	resolver := pathidentity.NewProspectiveResolver()
	var open []string
	for _, path := range state.WritePaths {
		if state.WriteEpochs[path] <= state.VerifiedEpoch {
			continue
		}
		if filepath.IsAbs(path) {
			// The checkout is recorded without links, but a host reports paths as it
			// was started, for example below /tmp on macOS.
			resolved, err := resolver.Resolve(path)
			if err != nil {
				continue
			}
			relative, err := filepath.Rel(checkout, resolved)
			if err != nil {
				continue
			}
			path = relative
		}
		open = append(open, filepath.ToSlash(path))
	}
	return open
}

// committedHere keeps the paths that a commit made in this checkout since the
// baseline changed. A commit Git cannot compare keeps every path.
func (scope *sessionScope) committedHere(paths []string) []string {
	if scope.committed == nil || scope.committedAt != scope.snapshot.Head {
		committed, comparable := scope.localChanges()
		if !comparable {
			return paths
		}
		scope.committed, scope.committedAt = committed, scope.snapshot.Head
	}
	return slices.DeleteFunc(paths, func(path string) bool {
		_, here := scope.committed[path]
		return !here
	})
}

// localChanges lists what the commits made here since the baseline changed. It
// reports false when Git cannot compare them.
func (scope *sessionScope) localChanges() (map[string]struct{}, bool) {
	since := time.Unix(0, scope.baseline.ObservedAtUnixNano)
	if scope.baseline.ObservedAtUnixNano == 0 {
		info, err := os.Lstat(sessionBaselinePath(scope.root, scope.sessionID))
		if err != nil {
			return map[string]struct{}{}, true
		}
		since = info.ModTime()
	}
	comparisons := localCommits(scope.root, scope.baseline.Head, since)
	if len(comparisons) > maxReflogComparisons {
		return nil, false
	}
	changed := map[string]struct{}{}
	for _, comparison := range comparisons {
		names, err := differingPaths(scope.root, "diff-tree", comparison...)
		if err != nil {
			return nil, false
		}
		for _, name := range names {
			changed[name] = struct{}{}
		}
	}
	return changed, true
}

// localCommits returns the arguments that compare the commits HEAD's reflog
// says were made here since HEAD was at start. Consecutive commits are one
// comparison.
func localCommits(root, start string, since time.Time) [][]string {
	gitDir, err := resolveGitDir(root)
	if err != nil {
		return nil
	}
	tail, err := readTail(filepath.Join(gitDir, "logs", "HEAD"), maxReflogTail)
	if err != nil {
		return nil
	}
	var comparisons [][]string
	joined := false
	for line := range strings.Lines(tail) {
		identity, message, found := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		fields := strings.Fields(identity)
		if !found || len(fields) < 4 {
			continue
		}
		seconds, err := strconv.ParseInt(fields[len(fields)-2], 10, 64)
		if err != nil || seconds < since.Unix() {
			continue
		}
		before, after := fields[0], fields[1]
		if after == start && seconds == since.Unix() {
			// The reflog counts seconds, so this entry can be older than the start.
			comparisons, joined = nil, false
			continue
		}
		switch {
		case strings.HasPrefix(message, "commit (merge)"):
			// Only what differs from every parent was written here.
			comparisons = append(comparisons, []string{"-c", "-r", "--no-commit-id", after, "--"})
			joined = false
		case strings.HasPrefix(message, "commit"), strings.HasPrefix(message, "revert"), strings.HasPrefix(message, "rebase (continue)"):
			if joined && comparisons[len(comparisons)-1][2] == before {
				comparisons[len(comparisons)-1][2] = after
				continue
			}
			if strings.Trim(before, "0") == "" {
				before = workstate.Unborn
			}
			base, err := comparableTree(root, before)
			if err != nil {
				base = before
			}
			comparisons = append(comparisons, []string{"-r", base, after, "--"})
			joined = true
		default:
			joined = false
		}
	}
	return comparisons
}

func readTail(path string, limit int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	info, err := file.Stat()
	if err == nil && info.Size() > limit {
		_, err = file.Seek(-limit, io.SeekEnd)
	}
	var body []byte
	if err == nil {
		body, err = io.ReadAll(io.LimitReader(file, limit))
	}
	return string(body), errors.Join(err, file.Close())
}

// judgedAt returns when a passing Stop judged exactly the present content, or
// zero when anything changed since.
func (scope *sessionScope) judgedAt(state SessionState) time.Time {
	if !scope.known || !scope.observed || len(scope.changed) > 0 {
		return time.Time{}
	}
	for _, epoch := range state.WriteEpochs {
		if epoch > state.VerifiedEpoch {
			return time.Time{}
		}
	}
	info, err := os.Lstat(sessionBaselinePath(scope.root, scope.sessionID))
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// verified moves the baseline to the content a passing Stop judged. Work that
// passed is existing content from then on.
func (scope *sessionScope) verified() error {
	if !scope.observed || len(scope.changed) == 0 && scope.baseline.Head != "" {
		return nil
	}
	began := scope.baseline.start()
	judged := sessionBaseline{
		State: scope.current, ObservedAtUnixNano: scope.openedAt.UnixNano(), Unproven: scope.unproven(), Inherited: scope.baseline.Inherited,
	}
	if began.Head != "" {
		judged.Began = &began
	}
	return writeSessionBaseline(scope.root, scope.sessionID, judged)
}

// unproven lists the changed files whose committed content nobody judged.
func (scope *sessionScope) unproven() []string {
	open := map[string]bool{}
	for _, path := range scope.baseline.Unproven {
		open[path] = true
	}
	if here, comparable := scope.localChanges(); comparable && scope.baseline.Head != scope.current.Head {
		for path := range here {
			open[path] = true
		}
	}
	var result []string
	for path := range open {
		if _, dirty := scope.current.Paths[path]; dirty {
			result = append(result, path)
		}
	}
	slices.Sort(result)
	return result
}

func (scope *sessionScope) observe(snapshot stopPolicyGitSnapshot, scanCache *stopPolicyScanCache) bool {
	if scope.observed && scope.snapshot == snapshot {
		return true
	}
	current, unknown := workStateFromSnapshot(scope.root, snapshot, scanCache)
	var paths, changed []string
	if unknown == nil {
		paths = slices.Collect(maps.Keys(current.state.Paths))
	} else {
		full := snapshot
		if full.StatusMode != "all" {
			full = completionPolicyGitSnapshotFor(scope.root)
		}
		if !full.StatusOK {
			return false
		}
		paths = dirtyPathsFromStatus(full.Status)
	}
	switch {
	case unknown == nil && scope.baseline.Head != "":
		var err error
		if changed, err = changedSince(scope.root, scope.baseline.State, current); err != nil {
			changed = notInBaseline(scope.baseline.State, current.state)
		}
	case scope.baseline.ObservedAtUnixNano != 0:
		changed = pathsNewerThan(scope.root, paths, time.Unix(0, scope.baseline.ObservedAtUnixNano))
	default:
		return false
	}
	scope.asFound = false
	if began := scope.baseline.Began; began != nil && !scope.baseline.Inherited && unknown == nil && len(changed) > 0 {
		if began.Head == current.state.Head && len(paths) == 0 {
			// Only the commit is left that the session started on.
			scope.asFound = true
		} else {
			left, err := changedSince(scope.root, *began, current)
			scope.asFound = err == nil && len(left) == 0
		}
	}
	scope.dirty = make(map[string]struct{}, len(paths))
	for _, path := range paths {
		scope.dirty[path] = struct{}{}
	}
	scope.snapshot, scope.changed, scope.current, scope.observed = snapshot, changed, current.state, true
	return true
}

// notInBaseline lists the present changes that the session did not begin with.
// It stands in for the comparison when the commit it began with is gone.
func notInBaseline(began, present workstate.State) []string {
	var changed []string
	for path, identity := range present.Paths {
		if earlier, known := began.Paths[path]; !known || earlier != identity || !trustedContentIdentity(identity) {
			changed = append(changed, path)
		}
	}
	slices.Sort(changed)
	return changed
}

// pathsNewerThan keeps the paths that changed at or after a time. A deleted
// path counts when its directory changed. Whole seconds are compared, because
// some file systems record no fractions.
func pathsNewerThan(root string, paths []string, since time.Time) []string {
	since = since.Truncate(time.Second)
	newer := []string{}
	for _, path := range paths {
		full := filepath.Join(root, filepath.FromSlash(path))
		info, err := os.Lstat(full)
		if errors.Is(err, os.ErrNotExist) {
			info, err = os.Lstat(filepath.Dir(full))
		}
		if err != nil || !fileChangeTime(info).Before(since) {
			newer = append(newer, path)
		}
	}
	slices.Sort(newer)
	return newer
}

// withoutForeignWrites drops paths that another session of this worktree wrote
// while this one was at work and has not verified yet. A child agent works for its
// parent, and what changed after the end of a session is not its write.
func withoutForeignWrites(root, sessionID string, paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	entries, err := boundedio.ReadDirNoSymlink(filepath.Dir(sessionStatePath(root, sessionID)), 4*maxConcurrentSessions)
	if err != nil {
		return paths
	}
	baseline, err := os.Lstat(sessionBaselinePath(root, sessionID))
	if err != nil {
		return paths
	}
	foreign := map[string]struct{}{}
	own := filepath.Base(sessionStatePath(root, sessionID))
	read := 0
	for _, entry := range entries {
		if entry.Name() == own || !strings.HasSuffix(entry.Name(), ".json") || read == maxConcurrentSessions {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().Before(baseline.ModTime()) {
			// Whatever it wrote is part of the content this session began with.
			continue
		}
		read++
		statePath := filepath.Join(filepath.Dir(sessionStatePath(root, sessionID)), entry.Name())
		identity := recordedIdentity(statePath)
		if identity.ParentSession == sessionID || validateSessionID(identity.SessionID) != nil || sessionStatePath(root, identity.SessionID) != statePath {
			continue
		}
		for _, path := range openWrites(root, identity.SessionID) {
			if identity.EndedAtUnixNano == 0 || !changedAfter(root, path, time.Unix(0, identity.EndedAtUnixNano)) {
				foreign[path] = struct{}{}
			}
		}
	}
	kept := make([]string, 0, len(paths))
	for _, path := range paths {
		if _, belongs := foreign[path]; !belongs {
			kept = append(kept, path)
		}
	}
	return kept
}

// changedAfter reports whether a file that exists changed after a time.
func changedAfter(root, path string, moment time.Time) bool {
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(path)))
	return err == nil && fileChangeTime(info).After(moment)
}

// sessionIdentity says which session of which checkout a state belongs to.
type sessionIdentity struct {
	RepoRoot        string `json:"repo_root"`
	SessionID       string `json:"session_id"`
	ParentSession   string `json:"parent_session"`
	EndedAtUnixNano int64  `json:"ended_at_unix_nano"`
}

// recordedIdentity is empty for an unreadable state.
func recordedIdentity(statePath string) sessionIdentity {
	var identity sessionIdentity
	data, err := boundedio.ReadRegularFile(statePath, maxLegacySessionStateBytes)
	if err != nil || json.Unmarshal(data, &identity) != nil {
		return sessionIdentity{}
	}
	return identity
}

// openWrites lists what a session reported and no passing Stop judged. It reads the
// state without its lock, and an unreadable session has nothing.
func openWrites(root, sessionID string) []string {
	state, err := inspectSessionStateResolved(root, sessionID)
	if err != nil {
		return nil
	}
	if state, err = loadCompleteSessionEvidence(root, state); err != nil {
		return nil
	}
	var open []string
	for _, path := range state.WritePaths {
		if state.WriteEpochs[path] > state.VerifiedEpoch {
			open = append(open, path)
		}
	}
	return repositoryRelativePaths(root, open)
}
