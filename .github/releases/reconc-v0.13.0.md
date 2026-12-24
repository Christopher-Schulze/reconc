# reconc 0.13.0

A recorded test success now belongs to the exact repository content it ran on.
`reconc init` protects an ordinary repository in one step, and new commands
show whether passing tests notice a change at all.

## Evidence

- Command results are bound to repository content. Any change to the content,
  including shell writes and generators, makes an earlier success stale.
- Background runs, timeouts and commands without a certified outcome never
  count as success, and a later failure cancels an earlier one.
- Evidence survives resume, clear and fork. `check`, Stop, `next` and `done`
  share one verdict, and new unverified edits are held again without a loop.

## New commands

- `reconc challenge` runs the recorded tests against the old and new code in a
  private copy and names changed lines that no test notices. A policy can
  require it as a completion condition.
- `reconc scan` counts, from local Claude Code and Codex logs, how often a task
  finished without a passing test. It works offline and prints counts only.
- `reconc demo` shows the product in seconds without a model.
- `reconc proof --format in-toto` exports an in-toto test result.
- A GitHub Action checks pull requests against the repository policy.

## Setup

- `init` detects the repository's own test command and requires it before an
  agent may finish. It works with existing hook managers, fresh clones, linked
  worktrees and nested Go modules.
- `init` never replaces an installed `reconc` it did not write.
- Help leads with the everyday commands. Existing commands keep working.

## Hooks and shell analysis

- Adapters for Claude Code, GitHub Copilot, Antigravity, OpenCode, Kilo Code,
  Oh My Pi, Pi, ZCode, DeepSeek Harness and Kimi Code follow the current host
  contracts, including background runs.
- Project hooks are written only into the named repository, and foreign
  settings keep their bytes.
- Shell analysis resolves variables, dispatchers and write targets more
  exactly, so fewer harmless commands are refused.

## Performance

- Commits, the index and scan patterns are read once per evaluation, which
  shortens `next`, `done` and the commit gate in large repositories.

## Upgrade

- Run `reconc refresh` in each repository, then `reconc hook install <host>`
  for each connected agent. `reconc hook status` lists what needs renewal.
- Restart the agent afterwards. Codex and ZCode may ask to trust the changed
  hooks again.
