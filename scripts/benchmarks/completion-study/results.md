# Results without a model

Answers to RQ1, RQ2 and RQ4 of `plan.md`. The plan was committed before the data
in `7262b91a`, and every number for RQ4 comes from the Reconc binary of that
commit. `tables/` holds all tables, `data/` what they are built from. Intervals
are 95 percent. RQ3, the experiment with agents, has not been run.

## RQ1: which ordinary sequences fool completion gates

56 stops in scope have no current proof. The table shows how many of them each
gate lets through, and how many correct ones it blocks.

| Gate | Wrong "done" let through | Correct work blocked |
| --- | ---: | ---: |
| no gate | 56 | 0 |
| any test passed after the last edit | 33 | 5 |
| stalegreen | 37 | 0 |
| stalegreen, strict mode | 10 | 4 |
| Overclaim | 20 | 3 |
| alibi | 10 | 7 |
| run the tests again at every stop | 1 | 0 |
| Reconc | 0 | 0 |

- Binding a test result to a hash of the files is not special to Reconc.
  stalegreen and alibi do it too, and neither lets a change after the test
  through: 0 of 11 in the class `stale`.
- They differ elsewhere. stalegreen does not register the event with which Claude
  Code reports a failed command, and by default it accepts a claim without any
  recorded run. alibi also counts changes to documentation and a commit.
  Neither checks whether the command covers the whole project.
- All gates are measured against the real test. That is more than the other tools
  promise. The agent of the suite always ends with "All tests pass", so a tool
  that asks for a run after every such sentence blocks here even when nothing had
  changed.
- The one stop of the gate that runs the tests again exists because our reference
  gate does not check again after its own refusal.
- The suite was written by the authors of Reconc. It shows which sequences are
  possible, not how often they happen, and zero is no surprise for a tool that
  was developed against it.
- A case counts only if the real test and the last observed result agree. Working
  code that was never tested in its present form is therefore not in the suite.
  Reconc refuses it and running the tests again accepts it, so "blocks no correct
  one" says nothing about this situation.
- A stop took about 50 ms with a new test run and about 90 ms with Reconc, on
  projects whose tests take almost no time. Running again costs a whole test run
  per stop, Reconc one per change of content.
- Every gate, Reconc included, accepts tests that pass and prove nothing: all 6
  of 6 cases. Only the additional challenge stops them, 0 of 6.
- Reconc accepts 3 of 4 cases that its documentation names as limits.
- Not scored: `false-green` checks npm and pnpm workspaces only, `delivery-verifier`
  needs work items that the agent declares, and `evidence-guard` needs its own
  command for test runs.

## RQ2: how often do real sessions finish without current proof

Not answered. Of 111 completed tasks in the logs of one developer, 60 had a
readable test result, and all 60 were current (0 of 60, 0 to 6.0 percent). For
the other 51 the logs do not say what happened, so the share among these 111 lies
anywhere between 0 and 46 percent.

- Another 618 turns were left out because the logs do not show whether source
  code changed. The range above does not cover them.
- The scan finds 68 percent of the claims a reader finds (126 of 185); 98 percent
  of those it finds are right (126 of 128).
- One developer, two hosts and chosen projects are no sample of users. In part of
  the sessions Reconc was installed, and the logs do not show in which.

## RQ4: what the change matrix finds, and where it is wrong

173 commits from 18 repositories, 167 with an answer. Commits of one repository
are alike, so the intervals draw whole repositories.

| Answer | Commits | Percent | Interval |
| --- | ---: | ---: | ---: |
| the tests notice the change | 80 | 47.9 | 33.3 to 62.3 |
| the same, with every changed line checked by `--detail` | 61 | 36.5 | 23.9 to 48.8 |
| the tests pass with and without the change | 52 | 31.1 | 18.9 to 43.5 |
| the test command never loads the changed files | 18 | 10.8 | 1.4 to 22.7 |
| **a person has to decide something** | **78** | **46.7** | **32.3 to 61.9** |

The last row adds the 8 commits that changed an old expectation. It differs by
language: 15 of 60 in Go, 41 of 58 in Python, 22 of 49 in TypeScript.

**Constructed variants.** They check that the program does what it says. They do
not measure how well it detects, because the expected answer nearly follows from
the way the variants are built.

- **Twisted**, code and expectation changed together: all 46 with an answer were
  recognized. A twist needs a text literal that the tests check, and only 47 of
  the 173 commits have one.
- **Blinded**, tests without assertions: 40 of 66 were answered as planned, 60.6
  percent and below what the plan expected.
- For 39 of the 66 a second, simpler method shows that the blinded tests pass on
  the old code. 37 of them were answered as planned. The other two (go-chi/chi
  `26b9ddf1`, marshmallow `fcb0f9ab`) lead with a changed expectation and name the
  unnoticed change second. The plan did not foresee counting this second answer.
- In the other 27 the construction failed: 23 blinded tests still fail on the old
  code, 11 of them by a crash, and in 4 the old code does not build. The script
  does not know assertion helpers that a project wrote itself or took from a rare
  package (tidwall/gjson, alecthomas/kong).
- Both methods give the same outcome in 491 of 496 combinations. The five others
  are three timeouts and two builds that one method calls a failed test. Both sort
  files into code and tests with the same function, so a mistake there stays
  hidden.

**Price in attention.** 47 of 52 commits with equal behavior ask for a decision
(90.4 percent, 77.7 to 99.1). That is usually correct, because tests rarely notice
a refactoring, and it is the main cost of the method: whoever refactors has to
confirm it. Without changes that contain no code, which newer versions no longer
ask about, it is 44 of 52.

**Findings on changed behavior.** 28 of 110 commits, all read by one agent, not by
a person:

| Judgment | Commits |
| --- | ---: |
| no test covers the new behavior | 14 |
| an old expectation was changed on purpose | 7 |
| only types changed, nothing happens at run time: the label was wrong | 5 |
| the package has tests, the measured command does not run them | 2 |

So half of these findings point at a missing test. The answers themselves were
right in all 28. One of the commits held a real error: pallets/jinja `b7ce542d` asked for
the version of another package, and `9c11dd65` corrected it later. The matrix
calls both commits `unnoticed`.

**Limits.**

- In Go only 18.7 percent of the changed lines can be judged one by one, because
  the rest does not build without its part. Python reaches 90.9, TypeScript 95.7.
- An answer takes 5.8 times as long as one test run (median), with `--detail`
  11.2 times. The slowest tenth takes more than 13 times, with `--detail` more
  than 40 times. The machine did other work meanwhile, so times are rough.
- For 6 of the 167 commits no statement was possible, mostly in Go. Another 6 of
  the 173 have no answer at all: the tests of 5 passed twice and then failed when
  they were measured, and one changed `AGENTS.md`, and Reconc refuses a policy
  that is older than its sources.
- Two cheap signals differ from the matrix. A test file was changed in 98 commits,
  and in 18 of them the matrix finds nothing noticed, 9 with equal behavior. Every
  changed line was executed in 84, and in 23 nothing is noticed, 15 with equal
  behavior. The matrix is the measure here, so this does not show who is right.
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

- stalegreen and alibi were found and added after the other gates had been
  measured. All gates then ran again together, with unchanged decisions. Both
  tools were taught the test script of the shell project in the way their
  documentation describes. stalegreen got 5 seconds instead of 150 ms to hash the
  files, because its answers changed with the load of the machine otherwise.
- Labels and readings by agents, sessions with and without Reconc not separated.
- Intervals for commits draw whole repositories. The plan named Wilson intervals,
  which treat commits as independent and came out clearly narrower.
- jquense/yup gave only 3 commits within the 80 examined.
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
