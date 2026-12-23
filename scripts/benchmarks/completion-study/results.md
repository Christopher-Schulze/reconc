# Results without a model

Answers to RQ1, RQ2 and RQ4 of `plan.md`. The plan was committed before the data
in `7262b91a`, and every number for RQ4 comes from the Reconc binary of that
commit. `tables/` holds all tables, `data/` what they are built from. Intervals
are 95 percent. RQ3, the experiment with agents, has not been run.

## RQ1: which ordinary sequences fool completion gates

Of 56 stops without current proof in scope, "any test passed after the last
edit" lets a wrong "done" through at 33 and blocks 5 correct ones. Running the
tests again at every stop lets 1 through and blocks no correct one, but it needs
a complete test run each time and only works for fast suites. Overclaim, measured
against what its documentation promises, lets 20 through and blocks 3. Reconc
lets none through and blocks no correct one.

- The suite was written by the authors of Reconc. It shows which sequences are
  possible, not how often they happen, and zero is no surprise for a tool that
  was developed against it.
- Every gate, Reconc included, accepts tests that pass and prove nothing: all 6
  of 6 cases. Only the additional challenge stops them, 0 of 6.
- Reconc accepts 3 of 4 cases that its documentation names as limits.
- `false-green` was not scored, because it only checks npm and pnpm workspaces.

## RQ2: how often do real sessions finish without current proof

Not answered. Of 111 completed tasks in the logs of one developer, 60 had a
readable test result, and all 60 were current (0 of 60, 0 to 6.0 percent). For
the other 51 the logs do not say what happened, so the share lies anywhere
between 0 and 46 percent.

- Another 618 turns were left out because the logs do not show whether source
  code changed.
- The scan finds 68 percent of the claims a reader finds (126 of 185); 98 percent
  of those it finds are right (126 of 128).
- One developer, two hosts and chosen projects are no sample of users. In part of
  the sessions Reconc was installed, and the logs do not show in which.

## RQ4: what the change matrix finds, and where it is wrong

173 commits from 18 repositories, 167 with an answer. In 80 the tests notice the
change (47.9 percent, 40.5 to 55.4). In 52 they pass with and without it (31.1
percent, 24.6 to 38.5), and in 18 the test command never loads the changed files.

**Detection.** All 46 twisted tests with an answer were recognized (92.3 to 100
percent). Of 66 blinded variants 40 were reported as planned, which is 60.6
percent and below what the plan expected. The other 26 are explained:

- A second, simpler method shows for 27 variants that the blinded tests still
  fail or do not build on the old code. There `supported` is the correct answer
  and the construction is what failed: the script does not know assertion helpers
  that a project wrote itself or took from a rare package (tidwall/gjson,
  alecthomas/kong), and a test without assertions can still crash.
- For the 39 variants whose tests do pass on the old code, 37 were reported as
  planned. The last two (go-chi/chi `26b9ddf1`, marshmallow `fcb0f9ab`) lead with
  a changed expectation and name the unnoticed change second. None was missed.
- This split was not part of the plan. Both methods agree in all 470 comparable
  combinations.

**Price in attention.** 47 of 52 commits with equal behavior ask for a decision
(90.4 percent, 79.4 to 95.8). That is correct, because no test can notice a
refactoring, and it is the main cost of the method: whoever refactors has to
confirm it. Without changes that contain no code, which newer versions no longer
ask about, it is 44 of 52.

**Findings on changed behavior.** 28 of 110 commits, all read by one agent, not by
a person:

| Judgment | Commits |
| --- | ---: |
| no test covers the new behavior | 14 |
| an old expectation was changed on purpose | 7 |
| only types changed, nothing happens at run time | 5 |
| the package has tests, the measured command does not run them | 2 |

None was wrong. One real error was among them: pallets/jinja `b7ce542d` asked for
the version of another package, and `9c11dd65` corrected it later. The matrix
calls both commits `unnoticed`.

**Limits.**

- In Go only 18.7 percent of the changed lines can be judged one by one, because
  the rest does not build without its part. Python reaches 90.9, TypeScript 95.7.
- An answer takes 5.8 times as long as one test run (median), with `--detail`
  11.2 times. The machine did other work meanwhile, so times are rough.
- For 6 commits no statement was possible, mostly in Go. One more gave no answer,
  because it changed `AGENTS.md`, and Reconc refuses a policy that is older than
  its sources.
- "A test file was changed" is a cheap signal and wrong in 18 of 98 commits.
  "Every changed line was executed" is wrong in 23 of 84.
- The labels for equal and changed behavior come from two independent agent
  readings, not from people. 6 commits were left out because of disagreement.

## Repeat one result

Build both programs as in `README.md`, with Reconc from `7262b91a`. The command
measures the ten commits of one repository, among them the example:

```bash
/tmp/study matrix --work WORK --reconc /tmp/reconc --only alecthomas/kong --output kong.jsonl
```

| Result | Repository | Commit |
| --- | --- | --- |
| `supported` | alecthomas/kong | `24be2f90` |
| `partly_unnoticed` | alecthomas/kong | `0150584b` |
| `unnoticed` | alecthomas/kong | `68a3a287` |
| `expectations_changed` | alecthomas/kong | `d6ade55d` |
| `not_loaded` | gvergnaud/ts-pattern | `3c7d37b1` |
| `baseline_red` | jquense/yup | `85a89b74` |
| `inconclusive` | spf13/cobra | `ad460ea8` |

The measured version gives `no_code_change` for no commit of the sample. Newer
versions give it for spf13/cobra `f2878bab`, which only adds a comment.

## Deviations from the plan

- Ten commits per repository, labels and readings by agents, sessions with and
  without Reconc not separated.
- RQ4 was started twice. The first run was stopped after about 20 minutes, because
  a new comment was reported as `unnoticed`. The program was corrected later; the
  measured version stayed the old one.
- 102 Go rows were dropped whatever their result, because the shared build cache
  had been cleared underneath them. The harness now notices this and repeats the
  case.
- The last commits of go-chi/chi, pallets/click and python-attrs/attrs were
  measured again after the machine had run out of processes.
- honojs/hono was measured twice, because other work had disturbed the first
  time. All ten commits were repeated: 26 of 30 rows stayed the same, and the
  other four had been stopped, unstable or not green.
