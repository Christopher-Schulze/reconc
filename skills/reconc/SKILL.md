---
name: reconc
description: Work in a repository with a .reconc.yml, resolve a Reconc block of an edit, a commit, or a finish, or handle a user request for Reconc setup, diagnosis, or proof of completion. Provides the CLI workflow and precise hook, CI, and MCP boundaries.
---

# reconc

## Core workflow

`reconc` compiles repository policy into a deterministic contract and checks
real agent evidence against it. It does not invent acceptance criteria,
priorities, approvals, or test results.

1. **Inspect** the versioned machine briefing.
2. **Select** the exact next action by `kind`: use its `argv` or literal
   `shell`, plus `cwd`, authorization, and required evidence. Never parse the
   display text into a command.
3. **Gather** only truthful reads, writes, command outcomes, and claims.
4. **Handle** a block with the emitted remediation before writing or retrying.
5. **Prove** the completed candidate with the final gate and report the evidence.

For authorized repository changes, use this loop:

```bash
reconc session-briefing . --json
reconc check .
reconc next .
reconc done .
```

Run the required command after your last edit. Changing a covered file ends
the proof. Hooks record normal runs, but `| tail` or `|| true` hides the result.
Codex counts a run with a matching session log (CLI 0.180.0 format).
Without that log, including with `--ephemeral`, use `reconc exec`.
Under Devin CLI, DeepSeek Harness, and ZCode a normal run does not count:
there, and without hooks, run `reconc exec . --shell -- '<command>'`.

`authorization` names who may decide and never grants permission. Running the
project's own tests belongs to the change you were asked for. Ask before a
command with effects outside the repository, and before you state a claim or
accept a finding in the name of the user.

On a block, stop the write, read `violations[].recommended_action`, and run
`reconc next .`. Tests that passed also prove the commit, unless files of their
rule stay unstaged; otherwise use `reconc exec . -- <command>`, and check with
`reconc ci . --staged`. Run
`reconc proof . --format markdown` when a portable reviewer record is needed.
After green tests, `reconc challenge . --detail` names unnoticed lines.
Add a test or explain a refactoring. Never weaken tests. Only the user may
accept findings. With `handoff: true`, leave a failing test that is not yours
and say why in your last message; for a conflict quote the task. Reconc checks
it. Other hosts: `reconc handoff .`.
Exit `0` passes or warns, `1` means error, `2` blocks. Exit `3` from `done`
means open. Report the failing tests.

For an iterative pre-write decision, `reconc next . --write <path> --json`
answers a what-if question with the first typed remediation; nothing is recorded.
A required read comes before the edit, a required command after the last one.
Use `reconc check .` without flags for every violation of the real changes.

## Trigger and contract

For a read-only review, use the briefing and needed inspection commands only.
Missing or stale policy is a finding, not permission to initialize or refresh.
Follow existing user authorization for mutations; a suggested action does not
grant it. Do not bootstrap the Reconc product source repository itself.

The CLI is sufficient without this skill or an MCP connection. The skill
teaches the workflow; native hooks enforce supported live boundaries; CI checks
the selected Git candidate. The optional `reconc mcp gateway` gates explicitly
routed downstream tools, not every action of the host. Read the platform
reference before choosing or configuring that integration.

Never fake evidence, bypass a block, or claim native enforcement
without live `reconc hook status . --json` proof. When autonomous TASK work is
requested, operate the repository run switch yourself; do not ask the user to
type Reconc commands.

## Lazy references

Fetch only the detail required for the current decision:

```bash
reconc agent-intro --list-sections
reconc agent-intro --section <section-id>
```

The skill's own references are:

- [install and bootstrap](references/install-and-bootstrap.md)
- [workflow and evidence](references/workflow-and-evidence.md)
- [platform integration](references/platform-integration.md)
- [completion and boundaries](references/completion-and-boundaries.md)

The registry currently covers Claude Code, Codex, GitHub Copilot, Cursor,
OpenCode, Devin CLI, Antigravity CLI, Kilo Code, Oh My Pi, DeepSeek Harness,
Pi Coding Agent, ZCode, Grok Build, and Kimi Code CLI. Hosts differ in which
events they send and what those prove: read the platform reference before you
claim that a host enforces something.

## Boundaries

Inspection and evaluation do not refresh policy implicitly. Refresh, init,
bootstrap apply/remove, repository sync, hook installation, TASK mutation,
run-state mutation, and prune are explicit state changes. Git pre-commit and
the CLI remain the deterministic backstop when a host cannot enforce natively.
