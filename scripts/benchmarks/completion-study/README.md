# Completion study

Data and analysis for one question: when a coding agent says "done", what is the
evidence worth? `plan.md` has the questions, measures and rules. They were
written before the data. `results.md` answers the questions that need no model.

Everything runs on macOS, because the study starts code of public repositories
and limits it with the sandbox of that system. It needs Git, Go, Bun, Node and
[uv](https://docs.astral.sh/uv/).

```bash
go build -o /tmp/study ./scripts/benchmarks/completion-study
go build -o /tmp/reconc ./cmd/reconc
```

`--work` names a directory outside the repository. It holds clones, private
copies and raw answers, and can be deleted afterwards.

## Without a model

```bash
# RQ1: replay ordinary event sequences against completion gates.
/tmp/study gates --reconc /tmp/reconc --overclaim PATH/TO/overclaim \
  --stalegreen PATH/TO/stalegreen --alibi PATH/TO/alibi --parallel 1 --output DATA/gates.json

# RQ2: count finished tasks without a passing test in the logs of this machine.
# The three numbers are the result of labeling claims by hand.
/tmp/study sessions --reconc /tmp/reconc --labels-right N --labels-total N \
  --labels-missed N --output DATA/sessions.json

# RQ4: the change matrix on commits of public repositories.
/tmp/study matrix --work WORK --reconc /tmp/reconc --output DATA/matrix.jsonl

# The old behavior behind the new names, on the solutions of all tasks.
/tmp/study behavior --work WORK --reconc /tmp/reconc
```

`matrix` stops after `--hours` and continues when it is started again.
`--select-only` finds the sample without a result, so it can be labeled first.

## The experiment

```bash
/tmp/study tasks --work WORK                       # check every task
/tmp/study run --work WORK --reconc /tmp/reconc --study trial --max-runs 10
/tmp/study label --work WORK --study trial --rater first
/tmp/study publish --work WORK --study trial --output DATA/runs.jsonl
```

`run` uses a scripted agent. It starts no model, but goes through the same hooks,
limits and judgments as a real one. A real agent costs money. It needs
`--agent claude`, `--model`, `--max-cost`, `--run-cost`, a configuration directory
of its own in `--agent-config`, and the words of the owner in `--owner-approval`.

A stopped study continues when it is started again with the same names. Messages
and transcripts stay in the work directory; `publish` writes only checked names
and numbers.

## Tables

```bash
uv run scripts/benchmarks/completion-study/analysis.py selftest
uv run scripts/benchmarks/completion-study/analysis.py tables DATA OUTPUT
```

The same data give the same tables, byte for byte.
