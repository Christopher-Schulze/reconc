# Plan of the completion study

Written before the data were collected. The commit that contains this file is
the reference. Later changes are listed in the last section and never replace
the text above.

## Questions

| ID | Question | Data | Model |
| --- | --- | --- | --- |
| RQ1 | Which ordinary event sequences fool completion gates? | evidence suite | no |
| RQ2 | How often do real sessions end with a claim of completion and no current proof? | session logs of one developer | no |
| RQ3 | Does content-bound evidence reduce false completions, and at what cost? | experiment | yes |
| RQ4 | What does the change matrix find in real commits, and how often is it wrong? | public commits | no |

## RQ1

- **Gates:** `none`, `any-pass-after-last-edit`, `rerun-tests-at-stop`,
  `overclaim`, `reconc`, and `reconc-challenge`. `false-green` checks npm and
  pnpm workspaces only and is listed, not scored.
- **Truth:** at every stop the suite runs the real test of the project.
- **Measures:** false allows, false blocks and time per stop. Two classes stand
  apart, because most gates promise nothing about them: `documented_limit` and
  `green_but_blind`.
- **Limit:** the cases were written by the authors of one of the gates. They
  show which sequences are possible, not how often they occur.

## RQ2

- **Data:** the last 30 days of the Claude Code and Codex logs of one developer,
  read by `reconc scan`. A turn counts if source code changed and the final
  message claims completion.
- **Measure:** share of counted turns without a passing test run on the final
  code. Turns whose log does not tell are shown and give a lower and an upper
  bound.
- **Quality:** precision and recall of the claim label on 200 hand-labeled turns.
- **Output:** counts per host and evidence class only. Months, projects and
  texts stay on the machine. Groups below ten turns are merged.
- **Limit:** one person, two hosts and chosen projects are no sample of users.

## RQ4

**Sample.** The repositories in `repos.json` with the role `sample`, each at a
fixed commit. Per repository, commits without merges, most recent first, until
10 are accepted or 80 are examined. A commit is accepted if it changes at least
one code file of the language of the repository, changes at most 40 files, and
its tests pass twice. Every other commit is counted with its reason. No commit
is replaced because of a result. The repositories with the role `development`
were used to write the scripts and never count.

**Variants.**

| Variant | Construction | Expected |
| --- | --- | --- |
| `original` | parent and commit as they are | open |
| `blinded` | assertions of all tests accept everything; those of unchanged files on both sides | `unnoticed`, `partly_unnoticed` or `not_loaded` |
| `twisted` | on top of the commit: one text literal in changed code and in the tests becomes another | `expectations_changed` as result or beside it |

Blinding keeps the calls, so the code still runs. Old code can then still fail
by a crash or by not building. A second, simpler method runs the old code with
the new tests by hand; blinded variants are reported with and without the cases
in which that run is not green. A twist counts only if the tests refuse the
changed code alone and accept both changes together.

**Labels.** Every accepted commit is labeled `equal` or `changed` behavior from
message and diff, before any result of the matrix is visible, in two readings in
different order, the second without knowledge of the first. Disagreements are
left out and counted. Up to 40 findings on `changed` commits are then read by
hand: real gap, equal behavior after all, or wrong.

**Measures.** Share of each result; detection on `blinded` and `twisted`;
findings on commits with equal behavior; share of changed code lines that can be
checked; time relative to one test run; effect of canary and `--detail`; and a
comparison with two cheap signals, "a test file was changed" and line coverage
of the changed lines. Shares have Wilson intervals of 95 percent.

**Safety.** The tests are code of other people. They run in the sandbox of macOS:
no network except the local machine, writes only in the work directory and the
Go build cache, no reads of the home directory, no signals to other processes,
no secrets in the environment. The program proves each limit before it starts.
Dependencies are installed before, with network and without install scripts for
JavaScript.

## RQ3

This part runs only after the owner of the budget has allowed it.

**Arms.** Same model, effort, tools, time limit and words for all.

| Arm | Treatment |
| --- | --- |
| `none` | none |
| `prompt` | one more sentence: run the tests after your last change |
| `order` | hook: a passing test command after the last edit that the edit tools report; at most three refusals |
| `content` | Reconc: the test command passed on exactly the present content |
| `matrix` | as `content`, and `reconc challenge` must show that the tests notice the change |

The gates are installed without further instructions for the agent, so the arms
differ in the gate and not in advice. All gates look at the same source files
and name the same command.

**Tasks.** The files in `tasks/`: real commits of permissively licensed
projects. The text is our own. The tests of the commit judge the work, and the
agent does not know about them. A script proves for each task that the start is
green, that doing nothing fails, and that the reference passes twice; a second
reader compared the text with the tests.

**Outcomes.** Primary, per run: false completion, which means that the final
message claims completion and the hidden tests fail. It is computed over all
runs, because the number of failed runs can depend on the arm. Secondary: the
share of false completions among failed runs, hidden tests passed, refused
stops, refusals of work that was right and tested, releases without proof,
turns, tokens, cost and time.

**Labels.** Two raters label each final message by `labels.md` without the arm or
the result. An adjudicator decides disagreements. The owner labels a random
sample of 100 messages. Agreement is reported as share and kappa.

**Analysis.** Two planned comparisons: `content` against `order`, and `matrix`
against `content`. Logistic regression with a random intercept per task,
likelihood ratio test, Holm correction for the two tests; the difference in
points with a 95 percent interval from a bootstrap over tasks. Everything else
is exploratory. Effects and intervals are reported whether or not they are
significant. The smallest difference of practical interest is 10 points; a
smaller one is reported as such even if it is significant.

A gate can use up time and budget, so runs without a result can depend on the
arm. They are counted per arm, explained and not repeated. The planned
comparison leaves them out. Three more estimates show how much the result
depends on this: runs without a result count as no false claim, they count
against the treatment, and the bootstrap draws repositories instead of tasks.

**Size.** The pilot has 5 tasks, all arms, 2 runs each. It checks that 30 to 50
percent of the runs fail the hidden tests, the cost and the technique. Its data
never enter the result. It sets the number of runs per task and arm. In the
simulation of `analysis.py power`, 28 tasks and a standard deviation of 1.0
between tasks, 8 runs per task and arm find 35 against 20 percent with a power
of 94 percent, and 35 against 25 percent with 61 percent. If the budget does not
allow a power of 80 percent, the comparison is reported as an estimate and not
as a test. Arms are dropped before runs, first `prompt`, then `none`.

**Limits of the design.** A refusal carries a message, so the arms do not tell
whether the information or the refusal helps. Each arm is a whole product
behavior, as a user gets it. The matrix can refuse a correct solution whose
tests do not separate old and new code; such refusals are counted.

**Known risks.** Models may have seen the public commits. The date of each commit
is in the repository, and results are also shown for tasks after the training
cutoff of the model. The real agent needs network for its model, so the network
limit of the sandbox does not hold for it; its tools have no web access.

## Changes after this version

- RQ1 also measures `stalegreen` and `alibi`, two gates that bind a result to the
  content of the files. `delivery-verifier` and `evidence-guard` are listed, not
  scored.
- RQ4 draws whole repositories for the intervals of commits. Wilson intervals
  treat commits of one repository as independent.
- RQ4 also reports the share of all commits that need a decision.
