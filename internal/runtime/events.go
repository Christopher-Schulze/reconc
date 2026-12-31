package runtime

import (
	"maps"
	"slices"
	"time"
)

const (
	CommandOutcomeSuccess = "success"
	CommandOutcomeFailure = "failure"

	// ExplicitEvidenceEpoch marks command outcomes asserted directly by an
	// operator or CI invocation. They are current for the complete evaluation
	// snapshot, unlike session outcomes captured before later writes.
	ExplicitEvidenceEpoch uint64 = 1<<64 - 1
)

// CommandResult is one observed command-execution outcome.
type CommandResult struct {
	Command       string `json:"command"`
	Outcome       string `json:"outcome"` // "success" or "failure"
	EvidenceEpoch uint64 `json:"evidence_epoch,omitempty"`
	// Content replaces the epoch when the repository content the command ran on
	// is known. It is derived for one evaluation and never serialized.
	Content *ContentBinding `json:"-"`
	// Located marks a Command that Reconc spelled from the repository root. It
	// proves an outcome, but it is not the text the agent ran.
	Located bool `json:"-"`
	// CompletedAt orders results that come from different records. It is zero
	// when the record has no time.
	CompletedAt time.Time `json:"-"`
}

// ranInSession reports whether Command is text the evaluated session ran. A
// known binding belongs to a receipt, which may come from another session.
func (result CommandResult) ranInSession() bool {
	return !result.Located && (result.Content == nil || result.Content.Unknown)
}

// ContentBinding relates a command success to the present repository content.
type ContentBinding struct {
	Failures []string
	// Unknown marks a success whose content can no longer be established.
	Unknown bool
	// ChangedSince lists paths that differ from the content the command ran on.
	ChangedSince []string
	// ChangedDuringRun lists paths that changed while the command ran.
	ChangedDuringRun []string
}

// ExecutionInputs is the canonical, normalized runtime evidence:
// what the agent (or harness) READ, WROTE, RAN, ASSERTED, and how
// each command turned out.
//
// The fields are ordered so that policy.evaluator can read them with
// minimal allocation and so that JSON output stays compact.
type ExecutionInputs struct {
	ReadPaths      []string          `json:"read_paths"`
	WritePaths     []string          `json:"write_paths"`
	WriteEpochs    map[string]uint64 `json:"write_epochs,omitempty"`
	Commands       []string          `json:"commands"`
	Claims         []string          `json:"claims"`
	CommandResults []CommandResult   `json:"command_results"`

	// UnfinishedCommands ran, but the host could not report how they ended.
	// They only explain a missing result and are never serialized.
	UnfinishedCommands []string `json:"-"`
	// ContentUnknown says why no result can be bound to the present content. It
	// only explains a missing result.
	ContentUnknown string `json:"-"`
	// UnboundPath is the changed path ContentUnknown speaks of, if it is one.
	UnboundPath string `json:"-"`
	// CommittedWrites maps session writes a commit already contains to their
	// epochs. The commit gate judged them, so only require_command_success
	// still asks for a test of their content.
	CommittedWrites map[string]uint64 `json:"-"`

	// GitPaths names the write paths that come from Git. Git names the entry
	// itself, so a symbolic link counts as the link and never as its target.
	GitPaths map[string]struct{} `json:"-"`
	// OtherRevision is true if the judged content is a revision that is not checked
	// out, so the files on disk do not tell which of its paths are gone.
	OtherRevision bool `json:"-"`
	// Unstaged are the paths that a commit leaves behind: their content in the worktree is
	// not the one that is committed. The commands ran with it.
	Unstaged []string `json:"-"`
	// NamedOnly are those of them that Git knows only by name, after `git add -N`.
	NamedOnly []string `json:"-"`
	// StagedOutside are those of them that are staged, but not in a commit of named paths.
	StagedOutside []string `json:"-"`

	// ReadsUnknown is true if nothing recorded what was read, as in a commit that no
	// agent session makes. Rules about reading then ask for nothing.
	ReadsUnknown bool `json:"-"`

	// Challenges answers for rules that require a challenge. It is nil on
	// routes that do not judge the worktree, which then do not ask.
	Challenges ChallengeSource `json:"-"`

	// everyWrite is the complete write set while WritePaths holds only the
	// writes inside of the scope of the rule under evaluation.
	everyWrite []string
}

// includingCommitted adds the committed writes to the judged ones.
func (inputs ExecutionInputs) includingCommitted() ExecutionInputs {
	if len(inputs.CommittedWrites) == 0 {
		return inputs
	}
	epochs := maps.Clone(inputs.WriteEpochs)
	if epochs == nil {
		epochs = map[string]uint64{}
	}
	paths := slices.Clone(inputs.WritePaths)
	// Git named them, and it names a submodule as one path.
	named := maps.Clone(inputs.GitPaths)
	if named == nil {
		named = make(map[string]struct{}, len(inputs.CommittedWrites))
	}
	for path, epoch := range inputs.CommittedWrites {
		named[path] = struct{}{}
		epochs[path] = max(epochs[path], epoch)
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	inputs.WritePaths, inputs.WriteEpochs, inputs.GitPaths = paths, epochs, named
	return inputs
}

// Empty returns a zero-value ExecutionInputs with non-nil empty slices.
// Helpful for tests and as a starting point for builders.
func Empty() ExecutionInputs {
	return ExecutionInputs{
		ReadPaths:      []string{},
		WritePaths:     []string{},
		WriteEpochs:    map[string]uint64{},
		Commands:       []string{},
		Claims:         []string{},
		CommandResults: []CommandResult{},
	}
}

// MergedWith returns a new ExecutionInputs with the fields of e
// followed by other. Order is preserved (e first, then other) and no
// deduplication is performed - duplicates are the caller's
// responsibility. Used by the CLI to merge explicit
// --read/--write/--command/--claim flags with an events-file payload.
func (e ExecutionInputs) MergedWith(other ExecutionInputs) ExecutionInputs {
	return ExecutionInputs{
		ReadPaths:      appendCopy(e.ReadPaths, other.ReadPaths),
		WritePaths:     appendCopy(e.WritePaths, other.WritePaths),
		WriteEpochs:    mergeWriteEpochs(e.WriteEpochs, other.WriteEpochs),
		Commands:       appendCopy(e.Commands, other.Commands),
		Claims:         appendCopy(e.Claims, other.Claims),
		CommandResults: appendCommandResults(e.CommandResults, other.CommandResults),
		GitPaths:       e.GitPaths,
		OtherRevision:  e.OtherRevision,
		Unstaged:       e.Unstaged,
		NamedOnly:      e.NamedOnly,
		StagedOutside:  e.StagedOutside,
		ReadsUnknown:   e.ReadsUnknown,
		Challenges:     e.Challenges,
	}
}

// --- helpers ---

func appendCopy(a, b []string) []string {
	out := make([]string, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	return out
}

func appendCommandResults(a, b []CommandResult) []CommandResult {
	out := make([]CommandResult, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	return out
}

func mergeWriteEpochs(a, b map[string]uint64) map[string]uint64 {
	out := make(map[string]uint64, len(a)+len(b))
	for path, epoch := range a {
		out[path] = epoch
	}
	for path, epoch := range b {
		if epoch > out[path] {
			out[path] = epoch
		}
	}
	return out
}
