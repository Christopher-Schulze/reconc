# Workflow and evidence

## Daily Agent Loop

Run this compact loop around actual work:

```bash
reconc session-briefing . --json
```

This one read-only response carries `format_version`, TASK/Sub-Task, policy
delta, exact remediation, and repository-run state. Fetch static detail only
when needed with `reconc agent-intro --section <section-id>`.

Before an individual edit, get the first typed remediation without a separate
check-and-next round trip:

```bash
reconc next . --write path/changed.go --json
```

This is an iterative decision, not a complete violation list. Include only
evidence that actually occurred; interpret an action by its `kind`, executing
`argv` directly or `shell` as a literal script in `cwd`, subject to its
`authorization` and `required_evidence` fields. Evidence flags ask a what-if
question that is never recorded. At the end of a task, use `check` without flags
to expose every violation of the real changes with the recorded evidence:

```bash
reconc check .
```

If blocked or unclear:

```bash
reconc next .
```

Before claiming completion:

```bash
reconc done .
```

The running build can export that same candidate as portable reviewer evidence
without running missing commands or persisting a new policy decision:

```bash
reconc proof . --format markdown
```

If a file is needed, choose an `--output` destination outside the evaluated
repository. A new unignored in-repository report changes the candidate after
the snapshot. A JSON artifact can be checked with `reconc proof verify FILE
--repo REPO --json`: distinguish bundle integrity from current candidate match.

For autonomous repository execution:

```bash
reconc run on
reconc run status
reconc run off
```

Repository mode is durable for this repository, not machine-global. Claude
Code, Codex, GitHub Copilot, Cursor, Devin CLI, Antigravity CLI, ZCode, and Kimi Code
CLI expose synchronous Stop continuation. Oh My Pi exposes awaited native
main-session Stop continuation capped at eight accepted requests. OpenCode and
Kilo Code use inferred end-of-run continuation (`session.idle`, or OpenCode 2.x
execution events), so their host continuation remains best-effort and
fail-open.
Pi 1.x continues natively at the awaited `agent_before_settle` boundary;
older Pi uses inferred fail-open `agent_settled` continuation, where
`sendUserMessage` provides no delivery acknowledgement. Both allow at most ten
continuations per session.
Grok Build has hard native PreToolUse. Reconc also emits exact native Stop
blocks without a leader, but accepts synchronous enforcement only when the
installed Grok hook guide advertises blocking Stop decision control. Passive
Stop distributions may use optional leader steering over the Unix socket or
Windows named pipe. Only delivered
interjections consume the 32-attempt no-progress series; capability-proven
native hosts suppress duplicate interjection.
Only a changed material-event snapshot or a clean Stop resets that series;
reason wording alone does not. Spawned Grok children receive exactly one
`RECONC_GROK_STEER=0` entry after inherited duplicates are removed; it disables
only leader steering. Managed activation
requires exact hook/wrapper artifacts and route tokens. Deep doctor reports
native Stop capability and separately probes protocol 1 plus `_x.ai/interject`.
Typed `continue` and `claim` states continue; an empty active slot claims queued
executable work. Complete, absent, blocked, and invalid/non-executable state
reaches terminal Stop after persisting its distinct automatic disable reason;
only an explicit user stop authorizes `run off`. Resolve a blocked TASK and run
`reconc run on .` to resume. An interrupt or six repeated no-progress
continuations releases only the current invocation. Prompt text, session
boundaries, runtime changes, and application restarts never mutate the durable
switch. Pre-write, TASK mutation, pre-commit, and terminal Stop gates remain
authoritative.

If `reconc task status .` finds a configured TASK control plane, also run
`reconc task check-done .` and use `reconc task promote .` only after every
real Sub-Task and configured evidence field is complete. Use `task block`,
`resume`, or `split` for actual state changes; never hand-edit multiple TASK
files into a half-transition.

Treat `done` as the minimal task-finish gate:

- `done`: task may be closed
- `blocked: ...`: do the next action first
- exit code `2`: blocking policy remains

For staged git work, prefer:

```bash
reconc exec . --staged -- go test ./...
reconc ci . --staged \
  --read docs/documentation.md
```

Tests that passed already prove the commit, whether `reconc exec` or the agent hook
recorded them, so do not repeat them. Other changes and untracked files may stay out of
the commit, unless they are files of the test rule: the refusal names those. Without such
a run, stage the intended candidate and run the tests with `reconc exec`. With `--staged` it
needs a worktree without other changes, and it publishes command
success only when the real exit code is zero and HEAD plus the staged index remain
unchanged. `ci --command-success` proves no commit. A later relevant
write, restage, or commit requires evidence for the new candidate. Manual
`check` flags are inputs to that evaluation, not command execution receipts.

## Evidence Rules

Pass only evidence that actually happened:

- `--write`: files you changed or intend to change
- `--read`: files you really read before editing
- `--command-success`: commands that really completed successfully
- `--claim`: claims that are true in this session, such as `ci-green`

Never fake evidence to satisfy policy. If policy asks for a command, run the
command or report why it cannot be run.

When unsure which paths to pass, use the changed files from `git status` or
`git diff --name-only`. Do not pass broad path globs just to make the check
look complete.

## Common Commands

Use the shortest command that answers the current question:

```bash
reconc session-briefing . --json # versioned session/reentry handshake
reconc status .              # one-line health
reconc task status .         # bounded current TASK context
reconc task validate .       # typed control-plane validation
reconc check .               # all violations of the real changes
reconc next .                # the one next step toward done
reconc done .                # final task gate
reconc proof . --format markdown # portable reviewer evidence
reconc doctor --global       # global installation and ownership truth
reconc doctor . --deep       # deeper diagnostics
reconc sources . --json      # body-free effective source provenance
reconc audit verify . --json # retained audit chain integrity
reconc hook status . --json  # exact platform activation truth
reconc hook evidence-status . --json # persistent evidence-taint truth
reconc why mcp .             # compiled MCP mappings and unclassified mode
reconc run status .          # run mode and typed TASK disposition
reconc ci . --base HEAD~1 --head HEAD
reconc preset list
reconc preset show agent
reconc agent-intro           # built-in guide for humans and agents
```

Inspection, evaluation, planning, and rendering commands never refresh policy
implicitly. Explicit `--output` flags may publish the requested report or
plan, and `RECONC_AUDIT=1` lets enforcement commands append chained decision
evidence. Policy or control-state mutation is explicit through `refresh`,
`init`, `bootstrap apply|remove`, `repo sync apply|resolve|recover`,
`install-cli`, `update`, `uninstall`, `adopt --apply`, hook installation,
uninstallation, scaffold sync, claim/evidence resolution/runtime routes,
`exec`, TASK mutators, `run on|off|reset`, and `prune`.
