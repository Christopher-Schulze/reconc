package agentsession

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/testresult"
	"reconc.dev/reconc/internal/workstate"
)

func acceptsConflictQuotes(root string) bool {
	body, err := boundedio.ReadRegularFile(filepath.Join(root, policyLockfilePath), stopPolicyLockfileScanBound)
	if err != nil {
		return false
	}
	var lock struct {
		Rules []struct {
			Handoff bool `json:"handoff"`
		} `json:"rules"`
	}
	if json.Unmarshal(body, &lock) == nil {
		for _, rule := range lock.Rules {
			if rule.Handoff {
				return true
			}
		}
	}
	return false
}

// A prompt contributes complete four-word windows. No window crosses a turn.
func quoteWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(c rune) bool {
		return !unicode.IsLetter(c) && !unicode.IsNumber(c)
	})
}

func quoteDigests(text string) []string {
	words := quoteWords(text)
	var result []string
	for i := 3; i < len(words) && len(result) < maxPromptDigests; i++ {
		result = append(result, hashBytes([]byte(strings.Join(words[i-3:i+1], " ")))[:promptDigestLength])
	}
	return result
}

const (
	maxPromptDigests   = 8192
	promptDigestLength = 16
)

// Keep the order and duplicates. An empty entry separates prompts so that
// overlapping windows from different turns cannot make a new quotation.
func rememberPrompt(known, added []string) []string {
	if len(added) == 0 {
		return known
	}
	kept := append(slices.Clone(known), "")
	kept = append(kept, added...)
	if len(kept) > maxPromptDigests+1 {
		kept = kept[len(kept)-maxPromptDigests-1:]
		kept[0] = ""
	}
	return kept
}

// ContainsQuote reports whether a user prompt holds all of these words together.
func (s SessionState) ContainsQuote(text string) bool {
	digests := quoteDigests(text)
	if len(digests) == 0 {
		return false
	}
	if len(digests) == 1 {
		return slices.ContainsFunc(s.PromptDigests, func(known string) bool { return strings.HasPrefix(known, digests[0]) })
	}
	// Older records have no boundaries and can verify only one window.
	first := slices.Index(s.PromptDigests, "")
	if first < 0 || len(digests) == maxPromptDigests && len(quoteWords(text)) > maxPromptDigests+3 {
		return false
	}
	return strings.Contains(strings.Join(s.PromptDigests[first:], " "), strings.Join(digests, " "))
}

// TaskPrompts keeps each checkout's hashes separate. A prompt in the main
// checkout can assign work in a linked one and vice versa.
type TaskPrompts []SessionState

func (s SessionState) TaskPrompts() (TaskPrompts, error) {
	prompts := TaskPrompts{s}
	if !HasLinkedWorktrees(s.RepoRoot) {
		return prompts, nil
	}
	roots, err := linkedWorktreeCheckouts(s.RepoRoot)
	if err != nil {
		return nil, err
	}
	common, err := checkoutCommonDir(s.RepoRoot)
	if err != nil {
		return nil, err
	}
	if filepath.Base(common) == ".git" && filepath.Dir(common) != s.RepoRoot {
		roots = append(roots, filepath.Dir(common))
	}
	for _, root := range roots {
		other, err := readSessionStateResolved(root, s.SessionID)
		if err != nil {
			return nil, err
		}
		if len(other.NamedTests)+len(other.PromptDigests) != 0 {
			prompts = append(prompts, SessionState{
				NamedTests: other.NamedTests, SparedTests: other.SparedTests, PromptDigests: other.PromptDigests,
			})
		}
	}
	return prompts, nil
}

func (p TaskPrompts) NamesTest(test string) bool {
	return slices.ContainsFunc(p, func(s SessionState) bool { return s.NamesTest(test) })
}

func (p TaskPrompts) ContainsQuote(quote string) bool {
	return slices.ContainsFunc(p, func(s SessionState) bool { return s.ContainsQuote(quote) })
}

// A handoff is session-local. Only names and observations survive the run.
type Handoff struct {
	// Asked says what was checked, so that the same question on the same content is not
	// checked again and another one is.
	Asked      string      `json:"asked,omitempty"`
	Refusal    string      `json:"refusal,omitempty"`
	RuleDigest string      `json:"rule_digest"`
	Command    string      `json:"command"`
	Start      string      `json:"start"`
	Content    string      `json:"content"`
	Completed  time.Time   `json:"completed"`
	Points     []OpenPoint `json:"points"`
	Gaps       []string    `json:"gaps,omitempty"`
}

type OpenPoint struct {
	Test        string `json:"test"`
	Conflict    bool   `json:"conflict,omitempty"`
	Observation string `json:"observation,omitempty"`
	// Flaky holds the counts of a test that passed and failed at the start as well.
	Flaky string `json:"flaky,omitempty"`
}

func SaveHandoff(root, session, rule string, receipt Handoff) error {
	root, err := ResolveRepoRoot(root)
	if err != nil {
		return err
	}
	if err := validateSessionID(session); err != nil {
		return err
	}
	_, err = mutateSessionStateResolvedMode(root, session, func(state SessionState) SessionState {
		if state.Handoffs == nil {
			state.Handoffs = make(map[string]Handoff)
		}
		state.Handoffs[rule] = receipt
		clearStopPolicyCacheMetadata(&state)
		return state
	}, false)
	return err
}

// HandoffSession reads the last ended session only when there is no
// active session. It never restores its claims or grants.
func HandoffSession(root string) (string, SessionState, error) {
	id, state, err := InspectActiveSessionState(root)
	if err != nil || id != "" {
		return id, state, err
	}
	id, err = latestSession(root)
	if err != nil || id == "" {
		return "", SessionState{}, err
	}
	state, err = inspectSessionStateResolved(root, id)
	return id, state, err
}

// OpenDetail leaves the policy verdict blocking. Only Stop and the completion
// summary distinguish a checked handoff from other outstanding work.
func OpenDetail(root, session string, v runtime.Violation) string {
	points, _ := handoffResult(root, session, v)
	return strings.Join(points, ". ")
}

const sameAtStart = "same failure at session start"

// SinceHint names the command that shows since when an old failure exists. It takes too long
// for the end of a turn.
func SinceHint(detail string) string {
	if !strings.Contains(detail, sameAtStart) {
		return ""
	}
	return ". Since when it fails: reconc failures . --base HEAD --since"
}

// maxOpenNotice leaves room for the other parts of a Stop message.
const maxOpenNotice = 2 << 10

// openNotice names as many open points as a Stop message can carry.
func openNotice(points []string) string {
	text := ""
	for i, point := range points {
		if i > 0 && len(text)+len(point) > maxOpenNotice {
			return fmt.Sprintf("%s. And %d more, see reconc done", text, len(points)-i)
		}
		if i > 0 {
			text += ". "
		}
		text += point
	}
	return text
}

// AskedOlder asks whether a failure is older. AskedEnvironment requests a fresh
// comparison even after a recorded pass. AskedFlaky asks whether the test passes
// and fails, AskedNotRun why no test ran, and AskedConflict the one about a test that
// contradicts the task.
const (
	AskedOlder       = "older"
	AskedEnvironment = "environment"
	AskedFlaky       = "flaky"
	AskedNotRun      = "not_run"
)

func AskedConflict(test, quote string) string {
	return "conflict " + hashBytes([]byte(test + "\x00" + quote))[:promptDigestLength]
}

// refusalText returns the stored refusal for a question, if it holds for this content.
func refusalText(state SessionState, v runtime.Violation, refused, asked string) string {
	if refused == "" || state.Handoffs[v.RuleID].Asked != asked {
		return ""
	}
	return refused
}

// saveRefusal stores an answer that needed no comparison.
func saveRefusal(root string, state SessionState, v runtime.Violation, asked, refusal string) error {
	baseline, found := loadSessionBaseline(root, state.SessionID)
	command := v.FailedCommand
	if command == "" && len(v.RequiredCommands) > 0 {
		command = v.RequiredCommands[0]
	}
	if !found || command == "" {
		return nil
	}
	start, err := baseline.start().Digest()
	if err != nil {
		return err
	}
	work, err := CaptureWorkContent(root)
	if err != nil {
		return err
	}
	content, err := work.State().Digest()
	if err != nil {
		return err
	}
	return SaveHandoff(root, state.SessionID, v.RuleID, Handoff{
		Asked: asked, RuleDigest: v.HandoffDigest, Command: command, Content: content, Start: start, Completed: time.Now().UTC(), Refusal: refusal,
	})
}

// answersCommand reports whether a handoff was checked with the command that is open: the
// one that failed, or a required one that nobody has run on this content.
func answersCommand(command string, v runtime.Violation) bool {
	if v.FailedCommand != "" {
		return command == v.FailedCommand
	}
	return slices.Contains(v.RequiredCommands, command)
}

// PassedAt returns when a command last passed on exactly this content, if a receipt of the
// repository holds it.
func PassedAt(root string, content workstate.State, command string) (time.Time, bool, error) {
	proofs, err := commandproof.LoadWorktreeProofs(root, time.Now())
	if err != nil {
		return time.Time{}, false, err
	}
	want, err := content.Digest()
	if err != nil {
		return time.Time{}, false, err
	}
	for _, proof := range slices.Backward(proofs) {
		if proof.Command != strings.TrimSpace(command) || len(proof.ChangedDuringRun) > 0 {
			continue
		}
		if digest, err := proof.State.Digest(); err == nil && digest == want {
			return proof.CompletedAt, proof.Outcome == runtime.CommandOutcomeSuccess, nil
		}
	}
	return time.Time{}, false, nil
}

func handoffResult(root, session string, v runtime.Violation) (open []string, refused string) {
	if v.HandoffDigest == "" {
		return nil, ""
	}
	id := session
	var state SessionState
	var err error
	if id == "" {
		id, state, err = HandoffSession(root)
	} else {
		state, err = LoadSessionState(root, id)
	}
	if err != nil || id == "" {
		return nil, ""
	}
	h, ok := state.Handoffs[v.RuleID]
	age := time.Since(h.Completed)
	if !ok || h.RuleDigest != v.HandoffDigest || !answersCommand(h.Command, v) || age < 0 || age >= 24*time.Hour {
		return nil, ""
	}
	start, found := state.Baseline()
	if !found {
		return nil, ""
	}
	base, err := start.Digest()
	if err != nil || base != h.Start {
		return nil, ""
	}
	work, err := CaptureWorkContent(root)
	if err != nil {
		return nil, ""
	}
	current, err := work.State().Digest()
	if err != nil || current != h.Content {
		return nil, ""
	}
	if h.Refusal != "" {
		return nil, testresult.Display(h.Refusal)
	}
	if len(h.Points) == 0 {
		return nil, ""
	}
	for _, name := range v.FailedIDs {
		if !slices.ContainsFunc(h.Points, func(p OpenPoint) bool { return p.Test == name }) {
			return nil, ""
		}
	}
	prompts, err := state.TaskPrompts()
	if err != nil {
		return nil, ""
	}
	var points []string
	for _, p := range h.Points {
		if p.Test == "" || !p.Conflict && p.Observation == "" {
			return nil, ""
		}
		if !p.Conflict && prompts.NamesTest(p.Test) {
			// A prompt after the check made the test part of the task.
			return nil, ""
		}
		reason := "reported conflict, quotation found in the task, meaning unchecked"
		if !p.Conflict {
			reason = fmt.Sprintf(sameAtStart+" (%s), %s", start.Head, testresult.Display(p.Observation))
			if p.Flaky != "" {
				reason = fmt.Sprintf("%s (start: %s), %s", testresult.Display(p.Flaky), start.Head, testresult.Display(p.Observation))
			}
		}
		points = append(points, testresult.Display(p.Test)+": "+reason)
	}
	for _, gap := range h.Gaps {
		points = append(points, "not measured: "+testresult.Display(gap))
	}
	return points, ""
}
