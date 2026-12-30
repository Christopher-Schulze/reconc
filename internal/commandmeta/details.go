package commandmeta

import (
	"slices"
	"strings"
)

// EverydayCommand is one line of the short help.
type EverydayCommand struct {
	Name    string
	Answers string
}

// Everyday lists the commands of daily use in the order a new user meets them.
func Everyday() []EverydayCommand {
	return []EverydayCommand{
		{Name: "demo", Answers: "what does Reconc do? shows it in seconds"},
		{Name: "init", Answers: "set up this repository"},
		{Name: "status", Answers: "is everything all right?"},
		{Name: "next", Answers: "what is missing? shows the exact command"},
		{Name: "done", Answers: "may this be called finished?"},
		{Name: "exec", Answers: "run a command and record its real result"},
		{Name: "scan", Answers: "how often did an agent finish without a test?"},
		{Name: "doctor", Answers: "inspect the installation and how to repair it"},
	}
}

// IsHidden reports whether name is a dispatched compatibility command without
// a place in the public catalog.
func IsHidden(name string) bool {
	return name == "compile" || name == "grok" || name == "post-task-check"
}

// SuggestFlag returns the flag closest to a mistyped one, or "" if none is.
func SuggestFlag(flags []Flag, name string) string {
	name, _, _ = strings.Cut(strings.TrimSpace(name), "=")
	names := make([]string, 0, len(flags))
	for _, flag := range flags {
		names = append(names, flag.Name)
	}
	return Closest(names, name)
}

// Closest returns the known name closest to a mistyped one, or "" if none is.
func Closest(names []string, name string) string {
	best := ""
	bestDistance := 3
	for _, known := range names {
		distance := editDistance(name, known)
		if distance < bestDistance || distance == bestDistance && best != "" && known < best {
			best = known
			bestDistance = distance
		}
	}
	return best
}

// SuggestValue returns the only value that a shortened name is part of,
// otherwise the one closest to a mistyped name, or "" if none is.
func SuggestValue(values []string, name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	containing := slices.DeleteFunc(slices.Clone(values), func(value string) bool { return !strings.Contains(value, name) })
	if len(containing) == 1 {
		return containing[0]
	}
	return Closest(values, name)
}

const evidenceExitCodes = "Exit codes: 0 = pass or warning, 1 = error, 2 = blocking violation."

// commandDetails holds what the help page of a command says beyond its
// synopsis, summary, options and subcommands.
var commandDetails = map[string]string{
	"adopt": `A warn rule reports an unmet requirement; a block rule also stops the agent
until it is met. All suggestions warn by default; --enforce blocks on the tests.`,
	"agent-intro": "Prints the compact guide; --section fetches one stable section by its id.",
	"assert": `--var binds template variables. Write paths are derived from the rule's
when_paths, so the rule triggers.
` + evidenceExitCodes,
	"audit": `Record decisions with RECONC_AUDIT=1 in the environment of the command.
Location: .reconc/audit.jsonl in the repository, 2 MiB live and two archives.`,
	"bootstrap": `init is the short way. bootstrap separates the same transaction into a saved
plan, its application, its verification and its removal.
An apply without a saved plan takes the same selection flags as plan.`,
	"handoff": `For a rule with handoff: true, check the current failure against the
start of this session. Use --contradicts with the full test name and --task
with four consecutive words from the request to report a conflict. An open
test remains a failure for the commit gate and CI.`,
	"failures": `Run tests in private copies with their normal rights. With --base and
--command no policy or session is required. Compare complete diagnostics
and check entry into changed functions separately. No receipt is written.
Exit 0 for no failures or matching failures with no entry seen, 2 for
another finding or incomplete evidence, 1 for an input or runtime error.`,
	"challenge": `Runs the recorded test command again in a private copy: the old code with the
new tests, and the new code with the old tests if existing tests were edited.
--base names the old version; without it, the start of the session, the last
commit, the upstream branch or the parent commit is used. --build names a
command that fails if a combination does not compile. A noticed change is also
taken back part by part, up to a fixed number of parts; --detail shows the parts
behind that limit and every added Go statement, and never changes the result. If the old code can fail
only because it lacks new names, the tests also run on the new code with its old
behavior (Go, Python, TypeScript, JavaScript); without an answer there, the parts
decide. An unchanged question is answered from its receipt; --refresh runs again.
The project's tests run with their normal rights and effects.
Exit codes: 0 = no finding, 1 = error, 2 = the tests do not notice the change,
never load it, or pass only because they were edited.`,
	"scan": `Reads the local logs of Claude Code and Codex, read-only and without a network
or a model. It needs no setup and no policy. A task is one request up to the
next one. It counts if the agent changed source code and called the work done;
the table shows whether a test passed on the final code. "The log does not say"
is never counted against the agent. The output has counts only: no prompt, path,
project, command or session. --examples names the newest log places without a
passing test and works only in the terminal output. --days defaults to 30.
Exit codes: 0 = scanned, also without any log, 1 = error.`,
	"can": `A binary yes or no for one proposed write.
Exit codes: 0 = yes, 2 = no, 1 = error.`,
	"check": `Judges everything that differs from HEAD with the recorded evidence. Evidence
flags ask a what-if question instead: only they count, and nothing is recorded.
--json and --terse select full or minimal JSON. --auto-claim asserts ci-green in
a known CI environment. --output writes SARIF and JUnit atomically.
` + evidenceExitCodes,
	"ci": `Derive write_paths from the Git diff and check the policy.
--staged judges what the commit contains. Other changes and untracked files may
stay behind, unless a rule asks about them or reads files itself.
--staged rejects explicit command outcome flags; use ` + "`reconc exec`" + `, or
` + "`reconc exec --staged`" + ` in a worktree without other changes.
--base REF [--head REF] judges a pull request range.
--claim and --auto-claim are acknowledgments, not authenticated CI results.
verify-evidence authenticates an offline signed CI snapshot for one exact
candidate; publish only that candidate and only on exit 0.
` + evidenceExitCodes,
	"completion": `Install:
  bash:  reconc completion bash > /usr/local/etc/bash_completion.d/reconc
  zsh:   reconc completion zsh  > /usr/local/share/zsh/site-functions/_reconc
  fish:  reconc completion fish > ~/.config/fish/completions/reconc.fish`,
	"context": `Checks the session entry files and the active TASK. The default budget is 20000
approximate tokens (bytes / 4 per file). Exit 1 when it is exceeded.`,
	"demo": `The agent is scripted; its edits, its tests and every decision of Reconc are
real. Everything happens in a private temporary directory that is removed at the
end. No model, network, account or setup is used. --pace adds time to read.`,
	"diff": "Reports rule, source, envelope and provenance changes.",
	"doctor": `Without a flag it shows which policy files Reconc found. --deep checks the
lockfile, hooks, audit log, references, claims and conflicts. --global checks
the installed binary, its owner, its place on PATH and its receipt.`,
	"done": `Open warnings are listed and do not block; --strict makes them block.
Exit codes: 0 = done, 2 = blocked, 3 = only tests of a checked handoff are open,
1 = error.`,
	"exec": `Runs from the repository root. --staged requires a clean staged-only tree and
binds the success to HEAD and the index. --shell runs one literal command
through the platform shell. The exit code is that of the command.`,
	"explain": `The report comes from fresh evidence, with the flags of ` + "`reconc check`" + `, or from
a saved JSON report. Always exits 0.`,
	"extract": "Reads AGENTS.md or CLAUDE.md; --from selects another file.",
	"fix": `The same plan as ` + "`reconc next --all`" + `: every open step with its commands, claims
and files. Exit codes: 0 = pass or warning, 1 = error, 2 = blocking violation.`,
	"hook": `hook install connects one agent; hook status shows what is connected.
hook install --outdated renews every connected hook that another Reconc version
wrote, for example after an update.
Kimi Code hooks are user-global: install or uninstall kimi-code without a
repository argument.`,
	"impact": `Compiles an additive candidate in memory and compares it with the current policy.
Unreviewed newly allowed or newly blocked actions exit 2 after the report.
--review-deltas acknowledges all of them with one rationale and writes the
manifest for --delta-manifest. Unmatched always means unmatched in this corpus,
never a dead or safe rule.`,
	"init": `A new policy requires the detected test command to pass before an agent may
finish; a terminal asks once, default yes. Existing content is never overwritten.
Without an argument inside a Git checkout, init sets up the whole checkout.
A new repository gets the minimal profile. Control files that Reconc did not
write need an explicit --profile, and nothing is written before that.`,
	"install-cli": `Fails with the exact remedy when the installed CLI is not current on PATH.
--skill-only installs the skill for an owned, current binary.`,
	"manpage": `Install with:
  reconc manpage | sudo tee /usr/local/share/man/man1/reconc.1`,
	"next": `Prints the one next step that brings ` + "`reconc done`" + ` closer. --all prints every
open step. Evidence flags ask a what-if question instead.
Exit codes: 0 = nothing open, 2 = a blocking step is open, 3 = only tests of a
checked handoff are open, 1 = error.`,
	"proof": `Evaluation is read-only. --output writes an artifact; choose a place outside the
repository, or the proof no longer matches it. --format in-toto prints an
unsigned in-toto test result and needs a clean, committed repository.
Exit codes: 0 = pass, 2 = blocked, 1 = error.`,
	"prune": `Bounds sessions, reports, locks, caches, receipts, logs, generated audit
binaries and temporary files that Reconc owns.`,
	"refresh": "Compiles the policy sources into .reconc/policy.lock.json. --strict-conflicts\nexits 1 if rules contradict each other.",
	"repo": `Planning is read-only unless --output is given. Apply needs the exact digest of
the saved plan and changes only files with a Reconc receipt.`,
	"run": `on keeps every supported agent working while the TASK plane has executable work;
off releases Stop.`,
	"session-briefing": `Shows the current TASK, policy blockers, open evidence and remedies. --audit adds
recent decisions and prints the onboarding page of ` + "`reconc start`" + `.`,
	"start":     "The same page as `reconc session-briefing --audit`. --minimal prints three lines.",
	"status":    "Always exits 0.",
	"task":      "Profiles sections-v1 and logbook-v1, selected by task_lifecycle.profile or detected.",
	"template":  "User templates in $RECONC_HOME/templates/ override built-in ones of the same name.",
	"tui":       "Shows policy, completion, sources, rules, audit and session state.",
	"uninstall": "Keeps the skill unless --remove-skill is given.",
	"update": `Checks the binary and the owned skill separately and changes nothing that is
already current. A missing skill is proposed as ` + "`reconc install-cli --skill-only`" + `, never
installed by update.`,
}
