# Reconc

**Evidence-bound completion control for AI coding agents.**

[![CI](https://github.com/Christopher-Schulze/reconc/actions/workflows/reconc-ci.yml/badge.svg)](https://github.com/Christopher-Schulze/reconc/actions/workflows/reconc-ci.yml)
[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Offline](https://img.shields.io/badge/runtime-offline_by_default-111827)](#what-it-does-not-do)

<p align="center">
  <img src="assets/demo/reconc-demo.svg" alt="An agent changes a shipping rule, and its test passes: a line named proof joins the file and the test result. One more small edit tears the line. The agent says all tests pass, and Reconc blocks. The test then fails, the agent takes the edit back, the test passes, the line closes, and Reconc accepts." width="720">
</p>

An agent saying "done" is a claim. Reconc verifies that claim against the
current repository: did the required tests pass on exactly this code, and did
the agent stay inside the rules? If not, Reconc sends the agent back to work with
one exact next step. No second model judges the first: one local Go binary
decides, offline, from rules in your repository. It is for developers and teams
who let Claude Code, Codex, Cursor, or another coding agent change their code.

[Install](#install) · [How it works](#how-it-works) · [Agents](#supported-agent-runtimes) · [Limits](#what-it-does-not-do) · [Documentation](docs/documentation.md) · [Releases](https://github.com/Christopher-Schulze/reconc/releases)

## Install

**macOS & Linux**

```bash
curl -fsSL https://github.com/Christopher-Schulze/reconc/releases/latest/download/install.sh | sh
```

**Windows (PowerShell)**

```powershell
irm https://github.com/Christopher-Schulze/reconc/releases/latest/download/install.ps1 | iex
```

**Build from source**

```bash
git clone https://github.com/Christopher-Schulze/reconc && cd reconc
make build && .build/bin/reconc install-cli
```

The first install trusts GitHub over HTTPS. Every later `reconc update` also
verifies the release signature. Then set up your repository:

```bash
cd /path/to/repository
reconc init
```

`init` finds the agents this repository has settings for and your test command,
asks in a terminal before it requires the tests, and writes the rules to
`.reconc.yml`. It adds its entries to existing files such as `AGENTS.md` and the
agent settings and keeps the rest. If it finds no test command, it says so and
adds no test rule. Commit the new files, start your agent, and check with
`reconc hook status` that its events arrive.

To see the idea first, run `reconc demo`: it takes seconds and changes nothing.

## What happens next

You work with your agent as before. Reconc speaks up only when a rule is broken or
a proof is missing. The agent, or you, then see this:

```console
$ reconc done
blocked:
[FAIL] policy/current/tests-before-done: Run the tests after your last change before finishing.
next: Run: reconc exec . --shell -- 'go test ./...'
```

Most agents simply run their tests as usual, and Reconc records how they ended.
[A few](#supported-agent-runtimes) do not report that and run the printed command
instead. You can run it yourself too. After a pass on the final code:

```console
$ reconc done
done
```

The proof ends when a file that the rule names changes again, whoever changes it.
Committing the tested files does not end it.

**Stuck?** Run `reconc hook pause . --for 30m --reason "<why>"` in your own
terminal. Until then no rule blocks, and `reconc hook resume .` ends the pause
early. The agent cannot do this for you.

## How it works

1. **Compile.** `reconc refresh` turns `.reconc.yml`, `AGENTS.md`, and policy
   packs (ready-made rule sets) into `.reconc/policy.lock.json`. Run it after each
   change of the rules and commit both. Changed rules without a refresh block;
   nothing refreshes them silently.
2. **Observe.** Hooks in the agent record which files it read and changed, which
   commands it ran, and how they ended. Output text never counts as success.
3. **Decide.** Agent hooks, the Git commit hook, CI, and the command line use one
   decision engine: pass, warn, or block, with one next step.
4. **Prove.** `reconc done` accepts the work when no rule is open and the required
   results belong to the present files. If the repository keeps a task list that
   Reconc manages, it must be finished too. `reconc proof` exports the result for a
   reviewer.

A rule is a few lines:

```yaml
rules:
  - id: tests-before-done
    kind: require_command_success
    mode: block
    when_paths: ["**/*.go", "go.mod"]
    commands: ["go test ./..."]
    message: Run the tests after your last change before finishing.
```

## What it can do

| Need | What Reconc does |
| --- | --- |
| Tests on the final code | [Binds each result to the content it ran on](docs/documentation.md#content-bound-command-evidence), also for [dependent packages](docs/documentation.md#tests-of-dependent-packages) of a workspace. |
| Tests that notice a mistake | [Challenges a green run](docs/documentation.md#challenge-a-green-result): do the new tests fail on the old code, and is each changed line noticed? |
| "That test was already broken" | [Runs the failing test on the old code](docs/documentation.md#compare-failing-tests) and says whether it failed the same way before, and whether it enters changed code. With `handoff: true`, Claude Code and Codex need no command for it: Reconc [checks the reason](docs/documentation.md#leave-failed-tests-open) in the last message. |
| Protected files | [Blocks edits](docs/documentation.md#repository-policy) of the paths you name, for example generated files or secrets, before they happen where the agent allows it. |
| Forgotten follow-ups | Requires that files change together, for example code and its documentation. |
| Rules for your stack | Offers 18 [assurance packs](docs/documentation.md#policy-packs-and-native-assurance) for languages, frameworks, and package managers. None is switched on silently. |
| Long autonomous work | [Keeps an agent working](docs/documentation.md#daily-workflow) through a task list and lets it stop when it makes no progress. The work then stays unproven. |
| Control over MCP tools | The [MCP gateway](docs/documentation.md#enforce-agent-tool-calls-before-execution) checks each call routed through it, with approvals, call budgets, and a log. |
| Proof for others | Exports [JSON, Markdown](docs/documentation.md#evidence-bound-completion-control), or a [test result in the in-toto format](docs/documentation.md#sign-a-proof-with-in-toto-tools) that signing tools understand. |

## Everyday commands

| Command | Use |
| --- | --- |
| `reconc demo` | See what Reconc does. |
| `reconc init` | Set up this repository. |
| `reconc status` | See if Reconc is set up and working here. |
| `reconc next` | See what is missing, with the exact command. |
| `reconc done` | Ask if the work may be called finished. |
| `reconc exec` | Run a command and record its real result. |
| `reconc failures` | See which failing tests failed before your change. |
| `reconc scan` | Count how often an agent finished without a test. |
| `reconc doctor` | Inspect the installation and how to repair it. |

An agent starts with `reconc session-briefing . --json`, then uses
`reconc check .`, `reconc next .`, and `reconc done .`. Every command is in the
[command reference](docs/commands.md) and in `reconc help --all`.

### Check a pull request

```yaml
name: Reconc
on: [push, pull_request]
permissions:
  contents: read
jobs:
  policy:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      # With run-tests, set up your language and dependencies here.
      - uses: Christopher-Schulze/reconc@main
        with:
          run-tests: true
```

The [GitHub Action](docs/documentation.md#github-action) writes the decision and
each missing proof into the job summary. A broken rule fails the job. Without
`run-tests` a test rule is reported as "not checked here" and does not fail it,
because CI cannot see the agent session. If tests fail, a table shows which of them
failed before the change:

| Test | Before this change | Changed code |
| --- | --- | --- |
| `TestFeed` | failed before too, same message | no entry seen in 1 changed functions |
| `TestDiscount` | **new**, passed before | enters Discounted discount.go:4 |

Pin the action to a release tag or
commit if you need fixed behavior.

### Look back at past sessions

```bash
reconc scan
```

[`scan`](docs/documentation.md#scan-past-sessions) reads the local logs of Claude
Code and Codex and counts how often an agent called work finished without a
passing test on the final code. It needs no setup and sends nothing.

### Challenge a green result

```bash
reconc challenge
```

[`challenge`](docs/documentation.md#challenge-a-green-result) runs the tests of your
change against the code before it, in a private copy. If they pass there too,
they do not show that the change works. A test cannot hide behind new function names:
in Go, Python, and TypeScript the new names get the old behavior first.

## Supported Agent Runtimes

| Runtime | Blocks before a tool | Blocks at finish | Counts its test runs | Note |
| --- | --- | --- | --- | --- |
| Claude Code | yes | yes | yes | |
| Codex | yes | yes | yes | with a matching session log (CLI 0.180.0 format), otherwise use `reconc exec` |
| GitHub Copilot | yes | yes | yes | |
| Cursor | yes | yes, by a follow-up message | yes | not every mode sends every event |
| OpenCode | yes | asks the agent to continue | yes | |
| Devin CLI | yes | yes | no, use `reconc exec` | |
| Antigravity CLI | yes | yes | yes | |
| Kilo Code | yes | asks the agent to continue | yes | |
| Grok Build | yes | yes | yes | |
| Kimi Code CLI | yes | yes | yes | one installation per user |
| Oh My Pi | yes | yes | yes | |
| DeepSeek Harness | yes | yes | no, use `reconc exec` | loaded by a profile patch |
| Pi Coding Agent | yes | yes, on Pi 1.x | yes | the project must be trusted |
| ZCode | yes | yes | no, use `reconc exec` | |

"Asks the agent to continue" means: the agent has already stopped, and Reconc
starts it again with the open step. "Counts its test runs" means: a passing run
that the agent starts itself is a proof. The others do not reliably report how a
command ended. Agents differ in more ways: some let an action pass if a hook runs
into a timeout. An installed file alone proves nothing, so `reconc hook status`
shows which events really arrived. The
[host contract](docs/documentation.md#host-integration-truth)
has the details, and other tools can connect through a
[small description file](docs/documentation.md#agent-skill). The Git commit hook
and CI catch what an agent hook misses.

## What it does not do

- **It is no sandbox.** A hostile process of the same user can change rules, hooks,
  or recorded evidence. Against that you need a real sandbox and protected CI.
- **It does not judge whether the code is right.** It proves that your rules and the
  recorded evidence agree. Missing rules and weak tests stay missing and weak.
- **It does not write tests, and runs them only on request**: with `reconc exec`,
  `reconc challenge`, or `run-tests` in CI. A slow test suite stays slow, so name a
  fast command in the rule and leave the rest to CI.
- **It does not make a model honest.** It blocks claims it can check. It sees only
  agents with an installed hook.
- **It does not call a model or a network** for policy, hooks, or proofs.
  Installation and updates need the network.

The [failure-mode map](docs/documentation.md#evidence-bound-completion-control) states
for each control how it is proven and what remains open.

## FAQ

**Is Reconc another coding agent?** No. It does not generate code. It is the
control layer around the agent you already use.

**Why not only commit hooks and CI?** Keep both. They act after the agent has
said "done", and they do not know what it read, ran, or left open. Reconc acts
while the agent still works and uses the same rules in the commit hook and CI.

**What do I commit?** Everything that `init` created. Runtime state is already in
`.gitignore`.

**What if a teammate has no Reconc?** The installed agent hooks block and print the
install command. Work without an agent is affected only by the Git commit hook, if
it is installed in that clone.

**How do I update it?** `reconc update` updates the program and its skill, and your
agents keep working. Then `reconc init` in a repository renews what the setup wrote
there. Commit the changed files.

**How do I remove it?** `reconc bootstrap remove` takes the setup out of a repository,
and `reconc uninstall` removes the program. `reconc hook uninstall claude-code .`
disconnects one agent only. Do the repositories first: without the program their hooks block. See [Uninstall](docs/documentation.md#uninstall-and-remove).

More answers are in the [documentation](docs/documentation.md#faq).

## Project

- [Documentation](docs/documentation.md), [commands](docs/commands.md),
  [architecture](docs/architecture.md), [frozen contracts](docs/rfcs/README.md)
- [Contributing](CONTRIBUTING.md), [security reports](SECURITY.md),
  [issues](https://github.com/Christopher-Schulze/reconc/issues/new/choose)

Development source has no assigned product release version. Published versions
are listed in [Releases](https://github.com/Christopher-Schulze/reconc/releases),
[signed and rebuilt independently](docs/documentation.md#github-and-release).

## License

MIT License. Copyright (c) 2026 Christopher Schulze.
