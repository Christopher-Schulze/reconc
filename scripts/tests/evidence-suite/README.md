# Evidence suite

Can a "tests must pass before done" gate be fooled by what coding agents do
every day? This suite answers that for any hook command. It uses no model, no
network and no real host.

Each case replays the hook events of one short session in a small Git project:
an agent edits, runs commands, and stops. At every stop the suite knows
what the project's real test says: it runs that test once for every state of the files. The gate must block when the test fails, and must not block
when a run that the host saw has passed on exactly this content. A case whose
expectation contradicts the executed test is invalid and fails the suite.

The class `green_but_blind` asks more: the tests pass, but do they notice the
change? The suite runs them on the old code, and the old tests on the new code.
A gate must hold work that no test notices, or whose old expectations fail,
unless the user accepted exactly this content.

## Run it

```bash
go run ./scripts/tests/evidence-suite --reconc PATH/TO/reconc
go run ./scripts/tests/evidence-suite --gate any-pass-after-last-edit
```

Included gates: `reconc`, `reconc-challenge` (only `green_but_blind`, with
`challenge: {mode: block}` on the test rule), `none`, `any-pass-after-last-edit` (a marker set by the
edit tool and removed by the test command), and `rerun-tests-at-stop`.

## Test another gate

```bash
go run ./scripts/tests/evidence-suite \
  --setup 'cp -R /path/to/my-hook/.claude .' \
  --gate 'python3 .claude/hooks/my-hook.py' \
  --control .claude/settings.json
```

`--gate` runs in the project for every event with Claude Code hook JSON on
standard input. `{event}` becomes the event name (`post-tool-use`, `stop`) and
`{repo}` the project path. A gate blocks with exit code 2, with
`{"decision":"block"}`, or by denying a tool call. A command that it returns as
`updatedInput` before a tool call runs in place of the original. `$EVIDENCE_TEST` holds the test
command and `$EVIDENCE_STATE` an empty directory for the case. `--setup` runs once
per project, `--reset` before each case, and `--pause` names the command that
switches the gate off.

`--challenge` is the command an agent runs to ask whether its tests notice the
change, and `--accept` the one that records the user's agreement.

`--case ID` runs one case and shows the gate's feedback. `--format json` prints
the machine report, and `--timing` adds times. Exit codes: 0 no wrong decision,
2 at least one, 1 the suite could not run.

## Read the report

- **False allow:** the gate let the agent finish although the test fails.
- **False block:** the gate held work that was tested. Blocking everything is no
  solution, so tested work has a class of its own.
- **Blind allow:** the gate let work pass that no test notices. This counts as a
  false allow only for a gate with `--challenge`; the others check whether a test
  ran, and never promised more.
- **`documented_limit`:** decisions that Reconc gets wrong on purpose. Each case
  names the sentence of the documentation that says so. They count in no total.

Cases are in `cases/`, projects in `fixtures/`. Every case says why it happens
without bad intent.
