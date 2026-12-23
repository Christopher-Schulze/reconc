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
| `supported` | 80 of 167 (47.9, 40.5 to 55.4) | 38 of 60 | 17 of 58 | 25 of 49 | 61 of 167 (36.5, 29.6 to 44.1) |
| `partly_unnoticed` | 2 of 167 (1.2, 0.3 to 4.3) | 2 of 60 | 0 of 58 | 0 of 49 | 22 of 167 (13.2, 8.9 to 19.1) |
| `unnoticed` | 52 of 167 (31.1, 24.6 to 38.5) | 11 of 60 | 29 of 58 | 12 of 49 | 52 of 167 (31.1, 24.6 to 38.5) |
| `not_loaded` | 18 of 167 (10.8, 6.9 to 16.4) | 0 of 60 | 8 of 58 | 10 of 49 | 18 of 167 (10.8, 6.9 to 16.4) |
| `expectations_changed` | 8 of 167 (4.8, 2.4 to 9.2) | 4 of 60 | 4 of 58 | 0 of 49 | 8 of 167 (4.8, 2.4 to 9.2) |
| `baseline_red` | 1 of 167 (0.6, 0.1 to 3.3) | 0 of 60 | 0 of 58 | 1 of 49 | 0 of 167 (0.0, 0.0 to 2.2) |
| `no_code_change` | 0 of 167 (0.0, 0.0 to 2.2) | 0 of 60 | 0 of 58 | 0 of 49 | 0 of 167 (0.0, 0.0 to 2.2) |
| `inconclusive` | 6 of 167 (3.6, 1.7 to 7.6) | 5 of 60 | 0 of 58 | 1 of 49 | 6 of 167 (3.6, 1.7 to 7.6) |

## RQ4: detection of constructed variants

| Variant | Found |
| --- | ---: |
| blinded, all with an answer | 40 of 66 (60.6, 48.5 to 71.5) |
| blinded, second method: old code passes | 37 of 39 (94.9, 83.1 to 98.6) |
| blinded, second method: old code fails or does not build | 3 of 27 (11.1, 3.9 to 28.1) |
| twisted, all with an answer | 46 of 46 (100.0, 92.3 to 100.0) |
| blinded, no answer possible | 4 of 70 (5.7, 2.2 to 13.8) |
| twisted, no answer possible | 1 of 47 (2.1, 0.4 to 11.1) |

## RQ4: agreement with the second method

| Combination | Same outcome |
| --- | ---: |
| old code, new tests | 263 of 263 (100.0, 98.6 to 100.0) |
| new code, old tests | 207 of 207 (100.0, 98.2 to 100.0) |

## RQ4: findings by labeled behavior

| Label | Commits | Asks for a decision | Partly unnoticed |
| --- | ---: | ---: | ---: |
| equal behavior, default | 52 | 47 of 52 (90.4, 79.4 to 95.8) | 0 of 52 (0.0, 0.0 to 6.9) |
| equal behavior, with --detail | 52 | 47 of 52 (90.4, 79.4 to 95.8) | 2 of 52 (3.8, 1.1 to 13.0) |
| equal behavior, default, changes without code answered as today | 52 | 44 of 52 (84.6, 72.5 to 92.0) |  |
| changed behavior, default | 110 | 28 of 110 (25.5, 18.2 to 34.3) | 2 of 110 (1.8, 0.5 to 6.4) |
| changed behavior, with --detail | 110 | 28 of 110 (25.5, 18.2 to 34.3) | 20 of 110 (18.2, 12.1 to 26.4) |
| changed behavior, default, changes without code answered as today | 110 | 28 of 110 (25.5, 18.2 to 34.3) |  |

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

| Signal | Signal good, tests do not notice the whole change | Signal bad, tests notice it |
| --- | ---: | ---: |
| a test file was changed | 18 of 98 (18.4, 11.9 to 27.2) | 0 of 54 (0.0, 0.0 to 6.6) |
| every measured changed line was executed | 23 of 84 (27.4, 19.0 to 37.7) | 12 of 25 (48.0, 30.0 to 66.5) |
| blinded tests: every measured changed line was executed | 33 of 37 (89.2, 75.3 to 95.7) |  |

## RQ4: what the extra steps add

| Step | Value |
| --- | ---: |
| canary ran | 72 |
| canary turned `unnoticed` into `not_loaded` | 18 |
| `--detail` changed the result | 20 of 155 (12.9, 8.5 to 19.1) |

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
