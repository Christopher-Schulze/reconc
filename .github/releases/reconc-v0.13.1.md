# reconc 0.13.1

Installing and updating no longer need the GitHub CLI, agents keep working after
an update, and evidence, shell analysis and setup are more exact throughout.

## Install and update

- The install scripts need no GitHub CLI and no account. The first install trusts
  GitHub over HTTPS and checks the published SHA-256.
- `reconc update` verifies an Ed25519 signature against a key in the installed
  program, online and with `--from-dir`. The release is signed outside GitHub, and
  GitHub publishes it only if its own build has the same bytes.
- A lockfile of another Reconc version stays valid while its rules are unchanged.
  From this version on, a running hook worker continues as the new release.
- `reconc hook install --outdated .` renews all outdated hooks of a repository.
- With Claude Code present, the installer links the skill into its directory.

## Evidence

- A chain such as `go vet ./... && go test ./...` proves the tests in it. Pipes,
  `;` and `||` still prove nothing, and the message says why.
- Tests that passed on exactly the staged content prove the commit.
- A test proves only the content it saw: a stash around the run no longer counts,
  and work committed through the shell still needs its test.
- A Stop that Git or a policy script cannot answer in time holds once, names the
  cause, and then ends visibly as unproven.
- Links, submodules, nested repositories, Git LFS and the ignore rules of the user
  are seen as Git sees them.

## Setup and policy

- `init` finds the test command in more kinds of projects and completes in clones,
  linked worktrees and repositories that ignore `bin/`.
- Sync and removal touch only the entries of Reconc in settings of the user.
- `refresh` refuses rules that can never apply and names file, line and correction.
- While a policy source is broken, an agent may still edit policy sources, so it can
  repair the mistake.

## Hooks, shell and gateway

- Shell analysis follows directories, loops, variables and wrappers, refuses fewer
  harmless commands, and says how to write a refused one clearly.
- The JavaScript adapters run on Node.js as well as on Bun.
- A finished ZCode command without an exit status has no result instead of a failure.
- `reconc hook status` and `reconc status` name the connected agents in few lines.
- The MCP gateway settles every call, never dispatches one twice, and reports what
  really happened. Parallel calls no longer refuse each other.

## Performance

- Hooks, `next`, `check`, `done` and the commit gate start fewer processes and read
  less, most noticeably in large repositories and long sessions. `reconc doctor
  --deep` names the Git settings that help a large repository.

## Upgrade

- `reconc update` of 0.13.0 or earlier needs the GitHub CLI one last time. Without
  it, run the install script.
- Run `reconc hook install --outdated .` in each repository and restart the agents.
  Codex and ZCode may ask to trust the changed hooks again.
- A repository that extends the Go, Python or Rust pack needs `reconc refresh` once.
