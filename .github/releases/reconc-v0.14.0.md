# reconc 0.14.0

"That test was already broken" can now be checked. Reconc runs the failing tests on the
code as it was before and says which failures are old and which are new.

## Failing tests

- `reconc failures` compares every failing test with an earlier revision: did it fail
  before with the same message, and does it enter a changed function? It changes
  nothing and records nothing. It works for `go test`, pytest, Vitest, Jest,
  `bun test` and `node --test`, also behind `make` or a package script.
- It never guesses. If a crash, a shared command chain or an unstable test leaves
  something open, the answer says what is unknown.
- With `handoff: true` on a test rule, an agent can leave a test open that failed the
  same way before, or that contradicts the task: `reconc handoff .`. The work then ends
  as `open`, exit code 3, never as done. The commit gate and CI still fail. The switch is
  off by default.
- The Stop message and `reconc next` name the failing tests instead of repeating the
  command.
- The GitHub Action shows a table of old and new failures in the job summary. New input
  `failure-minutes`, new output `failures-path`.

## Challenge

- A change that the tests notice as a whole is now also checked in parts. A changed limit
  that no test notices is found beside a new, tested function, without `--detail`.
- `--detail` and `--refresh` never change the answer for the same content.
- In Go, one build with switches answers for added functions and, with `--detail`, for
  every added statement.
- A dropped or exchanged dependency is judged against the old code with the old
  dependency files.
- An agent that runs exactly the command that `done` names now gets out of the block.
- Challenges of earlier versions no longer count. They are asked for again.

## Codex

- A normal test run of Codex counts, taken from its own session log (Codex CLI 0.180.0).
  `reconc exec` is needed only without that log, for example with `--ephemeral`.

## Fixes

- A commit that holds other content than the tested files is no longer taken for proven
  when the files are reset afterwards.
- A later failure ends an earlier success also in another spelling of the same test.
- `reconc init` accepts inline hooks in `.codex/config.toml`.
- `cd` into the repository counts also with quotes and through a symbolic link.
- A damaged session pointer repairs itself, and an unwritable state folder no longer
  holds an agent.
- Clearer next steps for planned writes, forbidden files, read-only files and runs that
  do not count.

## Speed

- In a session with hundreds of long commands `reconc done` needs
  about a third less time, and a Stop with thousands of changed files about a quarter of
  the time before.

## Upgrade

- `reconc update` is enough. The hooks and lockfiles of 0.13.2 stay valid.
