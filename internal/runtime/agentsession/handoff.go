package agentsession

import (
	"encoding/json"
	"errors"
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
func quoteDigests(text string) []string {
	words := strings.FieldsFunc(strings.ToLower(text), func(c rune) bool {
		return !unicode.IsLetter(c) && !unicode.IsNumber(c)
	})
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

// rememberPrompt keeps the newest prompts, so a long first one leaves room.
func rememberPrompt(known, added []string) []string {
	seen := make(map[string]struct{}, len(added))
	for _, digest := range added {
		seen[digest] = struct{}{}
	}
	kept := slices.DeleteFunc(slices.Clone(known), func(digest string) bool {
		_, again := seen[digest]
		return again
	})
	kept = append(kept, added...)
	return kept[max(0, len(kept)-maxPromptDigests):]
}

// ContainsQuote reports whether a user prompt holds all of these words together.
func (s SessionState) ContainsQuote(text string) bool {
	digests := quoteDigests(text)
	return len(digests) > 0 && !slices.ContainsFunc(digests, func(digest string) bool {
		return !slices.ContainsFunc(s.PromptDigests, func(known string) bool { return strings.HasPrefix(known, digest) })
	})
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
	id, err := ResolveActiveSessionID(root)
	if err != nil {
		return err
	}
	if id == "" || id != session {
		return errors.New("active session changed")
	}
	_, err = mutateSessionStateResolved(root, session, func(state SessionState) SessionState {
		if state.Handoffs == nil {
			state.Handoffs = make(map[string]Handoff)
		}
		state.Handoffs[rule] = receipt
		clearStopPolicyCacheMetadata(&state)
		return state
	})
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

// AskedOlder is the question whether a failure is older, AskedFlaky whether the test passes
// and fails, AskedNotRun why no test ran, and AskedConflict the one about a test that
// contradicts the task.
const (
	AskedOlder  = "older"
	AskedFlaky  = "flaky"
	AskedNotRun = "not_run"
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
	id, state, err := HandoffSession(root)
	if err != nil || id == "" || session != "" && id != session {
		return nil, ""
	}
	h, ok := state.Handoffs[v.RuleID]
	age := time.Since(h.Completed)
	if !ok || h.RuleDigest != v.HandoffDigest || !answersCommand(h.Command, v) || age < 0 || age >= 24*time.Hour {
		return nil, ""
	}
	baseline, found := loadSessionBaseline(root, id)
	start := baseline.start()
	if !found || start.Head == "" || start.Head != state.StartHead {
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
	var points []string
	for _, p := range h.Points {
		if p.Test == "" || !p.Conflict && p.Observation == "" {
			return nil, ""
		}
		if !p.Conflict && state.NamesTest(p.Test) {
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
