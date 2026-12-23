## RQ4: sample

| Step | Count |
| --- | ---: |
| commits examined | 410 |
| commits in the sample | 173 |
| repositories | 18 |
| left out, blinded: the changed tests hold no assertion | 10 |
| left out, blinded: the commit changes no test | 58 |
| left out, blinded: the variant is not green | 35 |
| left out, commit: changes more than 40 files | 1 |
| left out, commit: changes no code | 202 |
| left out, commit: tests are not green at the commit | 34 |
| left out, original: no answer | 1 |
| left out, original: the variant is not green | 5 |
| left out, twisted: no literal that the tests check | 126 |

## RQ4: what users see on real commits

| Result | All | go | python | typescript | With --detail |
| --- | ---: | ---: | ---: | ---: | ---: |
| `supported` | 80 of 167 (47.9, 33.3 to 62.3) | 38 of 60 | 17 of 58 | 25 of 49 | 61 of 167 (36.5, 23.9 to 48.8) |
| `partly_unnoticed` | 2 of 167 (1.2, 0.0 to 4.0) | 2 of 60 | 0 of 58 | 0 of 49 | 22 of 167 (13.2, 6.5 to 20.7) |
| `unnoticed` | 52 of 167 (31.1, 18.9 to 43.5) | 11 of 60 | 29 of 58 | 12 of 49 | 52 of 167 (31.1, 18.9 to 43.5) |
| `not_loaded` | 18 of 167 (10.8, 1.4 to 22.7) | 0 of 60 | 8 of 58 | 10 of 49 | 18 of 167 (10.8, 1.4 to 22.7) |
| `expectations_changed` | 8 of 167 (4.8, 1.4 to 9.3) | 4 of 60 | 4 of 58 | 0 of 49 | 8 of 167 (4.8, 1.4 to 9.3) |
| `baseline_red` | 1 of 167 (0.6, 0.0 to 2.1) | 0 of 60 | 0 of 58 | 1 of 49 | 0 of 167 (0.0) |
| `no_code_change` | 0 of 167 (0.0) | 0 of 60 | 0 of 58 | 0 of 49 | 0 of 167 (0.0) |
| `inconclusive` | 6 of 167 (3.6, 0.3 to 8.3) | 5 of 60 | 0 of 58 | 1 of 49 | 6 of 167 (3.6, 0.3 to 8.3) |
| asks for a decision | 78 of 167 (46.7, 32.3 to 61.9) | 15 of 60 | 41 of 58 | 22 of 49 | 78 of 167 (46.7, 32.3 to 61.9) |

Intervals for commits draw whole repositories, because commits of one repository are alike. The plan named Wilson intervals, which are too narrow here.

## RQ4: conformance on constructed variants

| Variant | Answered as constructed |
| --- | ---: |
| blinded, all with an answer | 40 of 66 (60.6, 35.5 to 84.2) |
| blinded, second method: old code passes | 37 of 39 (94.9, 88.9 to 100.0) |
| blinded, second method: old code fails or does not build | 3 of 27 (11.1, 0.0 to 35.2) |
| twisted, all with an answer | 46 of 46 (100.0) |
| blinded, no answer possible | 4 of 70 (5.7, 0.5 to 12.3) |
| twisted, no answer possible | 1 of 47 (2.1, 0.0 to 9.6) |

A twist is kept only if the tests refuse the changed code, and the second blinded row only holds cases in which the old code passes. The expected answer then nearly follows from the construction, so these rows check the program and do not measure how well it detects.

## RQ4: agreement with the second method

| Combination | Same outcome | Same, both green or red |
| --- | ---: | ---: |
| old code, new tests | 281 of 283 | 263 of 263 |
| new code, old tests | 210 of 213 | 207 of 207 |

Both methods sort files into code and tests with the same function.

## RQ4: findings by labeled behavior

| Label | Commits | Asks for a decision | Partly unnoticed |
| --- | ---: | ---: | ---: |
| equal behavior, default | 52 | 47 of 52 (90.4, 77.7 to 99.1) | 0 of 52 (0.0) |
| equal behavior, with --detail | 52 | 47 of 52 (90.4, 77.7 to 99.1) | 2 of 52 (3.8, 0.0 to 11.7) |
| equal behavior, default, changes without code answered as today | 52 | 44 of 52 (84.6, 71.3 to 95.5) |  |
| changed behavior, default | 110 | 28 of 110 (25.5, 14.1 to 39.7) | 2 of 110 (1.8, 0.0 to 6.1) |
| changed behavior, with --detail | 110 | 28 of 110 (25.5, 14.1 to 39.7) | 20 of 110 (18.2, 9.6 to 27.6) |
| changed behavior, default, changes without code answered as today | 110 | 28 of 110 (25.5, 14.1 to 39.7) |  |

6 commits were left out because the two readings disagreed or stayed unclear. The rows on changes without code are not part of the plan: the measured version answered `unnoticed` to a new comment, which was found in this data and corrected afterwards.

## RQ4: findings on changed behavior, read by hand

| Judgment | Count |
| --- | ---: |
| equal at run time: only types changed | 5 |
| outside the test command: the package has tests, the command does not run them | 2 |
| real gap: no test notices the changed behavior | 10 |
| real gap: the changed package has no tests | 4 |
| right: an old expectation was changed on purpose | 7 |

## RQ4: changed code lines that can be checked

| Language | Commits | Lines | Median share per commit |
| --- | ---: | ---: | ---: |
| go | 58 | 1004 of 5380 (18.7) | 33.3 |
| python | 57 | 6073 of 6680 (90.9) | 100.0 |
| typescript | 48 | 1538 of 1607 (95.7) | 100.0 |

## RQ4: cost

| Call | Commits | Seconds, median | Times one test run, median | 90% below |
| --- | ---: | ---: | ---: | ---: |
| default | 167 | 27.0 | 5.8 | 13.2 |
| with --detail | 155 | 60.4 | 11.2 | 40.9 |

## RQ4: two cheap signals beside the matrix

| Signal | Signal good, matrix: not noticed | of these equal behavior | Signal bad, matrix: noticed |
| --- | ---: | ---: | ---: |
| a test file was changed | 18 of 98 (18.4, 10.2 to 28.3) | 9 | 0 of 54 (0.0) |
| every measured changed line was executed | 23 of 84 (27.4, 11.4 to 45.9) | 15 | 12 of 25 (48.0, 19.4 to 79.0) |
| blinded tests: every measured changed line was executed | 33 of 37 (89.2, 69.8 to 100.0) |  |  |

The matrix itself is the measure here, so the table shows where the signals differ from it and not which of them is right.

## RQ4: what the extra steps add

| Step | Value |
| --- | ---: |
| canary ran | 72 |
| canary turned `unnoticed` into `not_loaded` | 18 |
| `--detail` changed the result | 20 of 155 (12.9, 6.4 to 20.5) |

## RQ4: one example per result

| Result | Repository | Commit | Variant |
| --- | ---: | ---: | ---: |
| `supported` | alecthomas/kong | 24be2f9058b40f941f5123fc3a969328ed22b265 | original |
| `partly_unnoticed` | alecthomas/kong | 0150584b41d82716c246852aff0126fdb7f1e27b | original |
| `unnoticed` | alecthomas/kong | 68a3a28788250160acb966139013c643359b6e7d | original |
| `not_loaded` | gvergnaud/ts-pattern | 3c7d37b1144909c27731cf55917128b6c72d0a66 | original |
| `expectations_changed` | alecthomas/kong | d6ade55dc395f98fe8fba354d60ebf49260ef079 | original |
| `baseline_red` | jquense/yup | 85a89b742a0213280ee9e8407f8103c27f6b5cad | original |
| `no_code_change` | none |  |  |
| `inconclusive` | expr-lang/expr | 473635e3c1c4fe64e5eef113a461b50c0ab47748 | original |
