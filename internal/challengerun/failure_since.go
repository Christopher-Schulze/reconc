package challengerun

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/testresult"
)

const (
	// maxSinceCommits is how far a search goes back along the first parents.
	maxSinceCommits = 64
	// maxSinceStates bounds the commits whose tests run.
	maxSinceStates = 8
)

// BeginningKind says what a search in the history found.
type BeginningKind string

const (
	// BeganHere is a commit that fails in the same way twice while its parent passes twice or
	// does not have the test.
	BeganHere BeginningKind = "found"
	// BeganWithin is a range of commits that is left.
	BeganWithin BeginningKind = "range"
	// BeganEarlier means that the test failed as far back as the search went.
	BeganEarlier BeginningKind = "earlier"
	// BeganUnknown means that no answer is possible.
	BeganUnknown BeginningKind = "unknown"
)

// Beginning is the commit since which a test fails in the same way.
type Beginning struct {
	Kind BeginningKind `json:"kind"`
	// Commit is the found one, or the oldest one that was seen failing in this way.
	Commit  string `json:"commit,omitempty"`
	Date    string `json:"date,omitempty"`
	Subject string `json:"subject,omitempty"`
	// Agent is the agent that a mark in the message of the commit names. Without a mark it
	// is unknown who made it.
	Agent string `json:"agent,omitempty"`
	// Merged is the number of commits that a merge brings, and MergedByAgent how many of them
	// carry the mark of an agent.
	Merged        int `json:"merged,omitempty"`
	MergedByAgent int `json:"merged_by_agent,omitempty"`
	// Before is the newest commit that did not fail in this way, if one was seen.
	Before string `json:"before,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Untried counts the commits between here and the found one that were not tried. The
	// test could have passed there in between.
	Untried int `json:"untried"`
	// Skipped are commits whose tests could not start.
	Skipped []SkippedCommit `json:"skipped,omitempty"`
}

// SkippedCommit is a state that counts neither as failing nor as passing.
type SkippedCommit struct {
	Commit string `json:"commit"`
	Reason string `json:"reason"`
}

type pastCommit struct{ id, date, subject string }

const agentNames = `claude|codex|copilot|cursor|devin|gemini|aider|opencode|amp|windsurf|jules|openhands|droid|grok|kilo|cline|roo`

// The marks of an agent: a co-author line that holds its name and nothing but words of its
// version, an account of a bot, or a trailer that only agents leave. People can have the same
// first names, so another word behind it makes it a person. No name of a person is kept.
var (
	coAuthor   = lazyregexp.New(`(?im)^co-authored-by:[ \t]*(` + agentNames + `)(?:[ \-](?:code|agent|ai|cli|bot|opus|sonnet|haiku|fable|gpt|pro|flash|max|mini|v?\d[\w.\-]*|\([^)\n]*\)))*[ \t]*<`)
	coBot      = lazyregexp.New(`(?im)^co-authored-by:[^\n<]*\b(` + agentNames + `)\b[^\n<]*\[bot\][ \t]*<`)
	botAccount = lazyregexp.New(`(?i)\b(` + agentNames + `)\b.*\[bot\]$`)
	checkpoint = lazyregexp.New(`(?im)^entire-checkpoint:`)
)

func agentOf(author, message string) string {
	for _, match := range [][]string{coAuthor.FindStringSubmatch(message), coBot.FindStringSubmatch(message), botAccount.FindStringSubmatch(author)} {
		if match != nil {
			return strings.ToUpper(match[1][:1]) + strings.ToLower(match[1][1:])
		}
	}
	if checkpoint.MatchString(message) {
		return "an agent"
	}
	return ""
}

// AgentMark says whether a commit carries the mark of an agent. A merge has none of its own, so
// it counts how many of the commits that it brings have one.
type AgentMark struct {
	// Agent is the first one that was found, or empty.
	Agent string
	// Merged is the number of commits that a merge brings, and ByAgent how many are marked.
	Merged, ByAgent int
}

// maxMergedCommits bounds what is read of one merge.
const maxMergedCommits = 500

// ReadAgentMark reads the mark of one commit.
func ReadAgentMark(ctx context.Context, root, commit string) (AgentMark, error) {
	read := func(arguments ...string) ([]string, error) {
		output, err := git(ctx, root, append([]string{"log", "--no-show-signature", "--no-notes", "--encoding=UTF-8", "--format=%P%x00%an%x00%B%x00"}, arguments...)...)
		if err != nil {
			return nil, fmt.Errorf("read the author of a commit: %w", err)
		}
		return strings.Split(output, "\x00"), nil
	}
	own, err := read("-n", "1", commit, "--")
	if err != nil || len(own) < 3 {
		return AgentMark{}, err
	}
	mark := AgentMark{Agent: agentOf(own[1], own[2])}
	if len(strings.Fields(own[0])) < 2 {
		return mark, nil
	}
	brought, err := read("-n", strconv.Itoa(maxMergedCommits), "--no-merges", commit+"^1.."+commit, "--")
	if err != nil {
		return AgentMark{}, err
	}
	for at := 0; at+2 < len(brought); at += 3 {
		mark.Merged++
		if agent := agentOf(brought[at+1], brought[at+2]); agent != "" {
			mark.ByAgent++
			if mark.Agent == "" {
				mark.Agent = agent
			}
		}
	}
	return mark, nil
}

func firstParents(ctx context.Context, root, base string) ([]pastCommit, error) {
	output, err := git(ctx, root, "log", "--first-parent", "--no-show-signature", "--no-notes", "--encoding=UTF-8",
		"-n", strconv.Itoa(maxSinceCommits+1), "--format=%H%x00%cs%x00%B%x00", base, "--")
	if err != nil {
		return nil, fmt.Errorf("read the history: %w", err)
	}
	fields := strings.Split(output, "\x00")
	var commits []pastCommit
	for at := 0; at+2 < len(fields); at += 3 {
		message := strings.TrimSpace(fields[at+2])
		subject, _, _ := strings.Cut(message, "\n")
		commits = append(commits, pastCommit{id: strings.TrimSpace(fields[at]), date: fields[at+1], subject: testresult.Display(subject)})
	}
	return commits, nil
}

// pastState is how a test ended on an earlier commit, compared with today.
type pastState int

const (
	pastUntried pastState = iota
	pastSame
	// pastFine passes or does not exist.
	pastFine
	pastOther
	pastUnknown
)

// sinceSearch looks for the beginning of one failure.
type sinceSearch struct {
	row    *FailureRow
	states []pastState
	reason []string
}

// bounds returns the oldest commit up to which every tried one fails in the same way, and the
// next older one that was seen otherwise, or 0.
func (search *sinceSearch) bounds() (same, otherwise int) {
	for at := 1; at < len(search.states); at++ {
		switch search.states[at] {
		case pastSame:
			same = at
		case pastFine, pastOther:
			return same, at
		}
	}
	return same, 0
}

// next returns the commit that tells most, or 0 if nothing is left to try.
func (search *sinceSearch) next() int {
	same, otherwise := search.bounds()
	oldest := len(search.states) - 1
	if otherwise == 0 {
		// Most failures are young. Bigger steps find the old ones.
		for _, step := range []int{1, 4, 16, oldest} {
			if at := min(step, oldest); at > same && search.states[at] == pastUntried {
				return at
			}
		}
		otherwise = oldest + 1
	}
	middle, best := (same+otherwise)/2, 0
	for at := same + 1; at < otherwise; at++ {
		if search.states[at] == pastUntried && (best == 0 || max(at-middle, middle-at) < max(best-middle, middle-best)) {
			best = at
		}
	}
	if best > 0 {
		return best
	}
	// The beginning is found. What was not tried before it could hold a younger one.
	longest, from := 0, 0
	for at := 1; at <= same; at++ {
		if search.states[at] != pastUntried {
			from = at
		} else if at-from > longest {
			longest, best = at-from, from+(at-from+1)/2
		}
	}
	return best
}

// findBeginnings looks back for the commit where each old failure began.
func (c *comparison) findBeginnings(ctx context.Context) error {
	commits, err := firstParents(ctx, c.checkout, c.report.Base)
	if err != nil {
		return err
	}
	var searches []*sinceSearch
	for i := range c.report.Tests {
		row := &c.report.Tests[i]
		if row.Match == testresult.Same && row.ID != c.conflict {
			searches = append(searches, newSinceSearch(row, len(commits)))
		}
	}
	if err := searchBeginnings(ctx, commits, searches, func(at int, searches []*sinceSearch) error {
		return c.tryCommit(ctx, commits[at].id, at, searches)
	}); err != nil {
		return err
	}
	for _, search := range searches {
		if since := search.row.Since; since.Kind == BeganHere {
			mark, err := ReadAgentMark(ctx, c.checkout, since.Commit)
			if err != nil {
				return err
			}
			since.Agent, since.Merged, since.MergedByAgent = mark.Agent, mark.Merged, mark.ByAgent
		}
	}
	return nil
}

// searchBeginnings tries at most maxSinceStates commits and then both sides of every found
// beginning once more. try fills in how the tests end on one commit.
func searchBeginnings(ctx context.Context, commits []pastCommit, searches []*sinceSearch, try func(int, []*sinceSearch) error) error {
	for range maxSinceStates {
		at := 0
		for _, search := range searches {
			if at = search.next(); at > 0 {
				break
			}
		}
		if at == 0 || ctx.Err() != nil {
			break
		}
		if err := try(at, searches); err != nil {
			return err
		}
	}
	for _, search := range searches {
		same, otherwise := search.bounds()
		if otherwise == same+1 && search.states[otherwise] == pastFine && ctx.Err() == nil {
			again := newSinceSearch(search.row, len(commits))
			for _, at := range []int{same, otherwise} {
				if at > 0 {
					if err := try(at, []*sinceSearch{again}); err != nil {
						return err
					}
				}
			}
			if again.states[same] != pastSame || again.states[otherwise] != pastFine {
				search.row.Since = &Beginning{Kind: BeganUnknown, Reason: "the test does not end the same way each time on " + short(commits[same].id) + " and its parent"}
				continue
			}
		}
		search.row.Since = search.answer(commits)
	}
	return nil
}

// newSinceSearch starts from the commit of the comparison, where two runs failed like today.
func newSinceSearch(row *FailureRow, commits int) *sinceSearch {
	search := &sinceSearch{row: row, states: make([]pastState, commits), reason: make([]string, commits)}
	search.states[0] = pastSame
	return search
}

func (search *sinceSearch) answer(commits []pastCommit) *Beginning {
	same, otherwise := search.bounds()
	found := commits[same]
	answer := &Beginning{Kind: BeganWithin, Commit: found.id, Date: found.date, Subject: found.subject}
	for at, state := range search.states {
		if state == pastUnknown {
			answer.Skipped = append(answer.Skipped, SkippedCommit{Commit: commits[at].id, Reason: search.reason[at]})
		}
		if state == pastUntried && at < same {
			answer.Untried++
		}
	}
	switch {
	case otherwise == 0 && same == len(commits)-1:
		answer.Kind = BeganEarlier
		answer.Reason = "it failed as far back as the search went"
	case otherwise == 0:
		answer.Reason = "no commit was seen where it did not fail"
	case search.states[otherwise] == pastOther:
		answer.Before, answer.Reason = commits[otherwise].id, "before that it failed in another way"
	case otherwise == same+1:
		answer.Kind, answer.Before = BeganHere, commits[otherwise].id
	default:
		answer.Before, answer.Reason = commits[otherwise].id, "the commits between could not all be tried"
	}
	return answer
}

// tryCommit runs the tests of the searches that still need it on one commit.
func (c *comparison) tryCommit(ctx context.Context, commit string, at int, searches []*sinceSearch) error {
	unknown := func(reason string) {
		for _, search := range searches {
			search.states[at], search.reason[at] = pastUnknown, reason
		}
	}
	changes, err := changedFiles(ctx, c.checkout, commit)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(changes, func(file changedFile) bool { return file.submodule }) {
		unknown("it has another submodule")
		return nil
	}
	past := comparison{private: c.private, links: c.links, checkout: c.checkout, below: c.below, changes: changes, script: c.script, offline: true,
		report: &FailureReport{Base: commit, Command: c.report.Command}, startPrefix: "since-" + strconv.Itoa(at) + "-"}
	defer func() {
		for _, start := range past.starts {
			_ = retention.RemoveTree(start.home)
		}
	}()
	var ids []string
	for _, search := range searches {
		ids = append(ids, search.row.ID)
	}
	seen, err := past.run(ctx, runPlan{old: true, ids: ids})
	c.report.Runs += past.report.Runs
	if err != nil {
		if ctx.Err() != nil {
			unknown("the time was over")
			return nil
		}
		return err
	}
	for _, search := range searches {
		id := search.row.ID
		item, ran := seen.report.Cases[id]
		gap := gapFor(seen.report.Gaps, id)
		switch {
		case gap == testresult.NoTests || gap == "" && !ran:
			search.states[at] = pastFine
		case gap != "":
			search.states[at], search.reason[at] = pastUnknown, testresult.Display(gap)
		case item.State != testresult.Failed && item.State != testresult.Crashed:
			search.states[at] = pastFine
		case item.Diagnostic == c.alone[id].Diagnostic && item.State == c.alone[id].State && item.Diagnostic != "":
			search.states[at] = pastSame
		case item.Diagnostic == "":
			search.states[at], search.reason[at] = pastUnknown, "the message of the test is incomplete"
		default:
			search.states[at] = pastOther
		}
	}
	return nil
}

func short(commit string) string { return commit[:min(len(commit), 12)] }

// Text is the answer in one line.
func (b Beginning) Text() string {
	commit := fmt.Sprintf("%s (%s) %s", short(b.Commit), b.Date, b.Subject)
	text := ""
	switch b.Kind {
	case BeganHere:
		text = "fails since " + commit
		switch {
		case b.MergedByAgent > 0:
			text += fmt.Sprintf(", %d of its %d merged commits made with %s", b.MergedByAgent, b.Merged, b.Agent)
		case b.Agent != "":
			text += ", made with " + b.Agent
		}
	case BeganEarlier:
		text = "failed already in " + commit + ", as far back as this looked"
	case BeganWithin:
		text = "failed already in " + commit + "; " + b.Reason
		if b.Before != "" {
			text += " (" + short(b.Before) + ")"
		}
	default:
		text = "cannot tell since when: " + b.Reason
	}
	if b.Untried > 0 && b.Kind == BeganHere {
		text += fmt.Sprintf("; %d commits after it were not tried", b.Untried)
	}
	if len(b.Skipped) > 0 {
		names := make([]string, 0, len(b.Skipped))
		for _, one := range b.Skipped {
			names = append(names, short(one.Commit))
		}
		text += "; its tests could not start in " + strings.Join(names, ", ")
	}
	return text
}

// offlineSettings keep the tools of an old commit from fetching what it needs.
var offlineSettings = [][2]string{{"GOPROXY", "off"}, {"PIP_NO_INDEX", "1"}, {"npm_config_offline", "true"}, {"UV_OFFLINE", "1"}}

func takeOffline(environment []string) []string {
	for _, setting := range offlineSettings {
		environment = setVariable(environment, setting[0], setting[1])
	}
	return environment
}
