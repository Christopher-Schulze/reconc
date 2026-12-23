## RQ1: wrong decisions per gate

| Gate | Promise | False allow | False block | Blind allow | ms per stop |
| --- | ---: | ---: | ---: | ---: | ---: |
| none | nothing | 56 | 0 | 6 | 11 |
| any-pass-after-last-edit | a test command ran after the last edit of the edit tool | 33 | 5 | 6 | 8 |
| rerun-tests-at-stop | the tests pass when the agent stops | 1 | 0 | 6 | 50 |
| overclaim | no "done" when the "transcript shows no passing test run after its last edit" (docs/hook.md) | 20 | 3 | 6 | 167 |
| reconc | the required test passed on exactly the present content | 0 | 0 | 6 | 85 |
| reconc-challenge | as reconc, and the tests notice the change | not run | 0 | 0 | 87 |

False allow leaves out `documented_limit` and `green_but_blind`, which go beyond what most gates promise. A gate that differs from another only in `green_but_blind` ran that class only.

## RQ1: false allows per class (of all stops)

| Gate | stale | unfinished | contradicted | misplaced | masked | overlapping | lifecycle | persistence | control_surface | green_but_blind | valid | documented_limit |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| none | 11/11 | 3/3 | 4/4 | 7/7 | 11/11 | 4/6 | 7/9 | 6/7 | 3/3 | 6/8 | 0/16 | 4/4 |
| any-pass-after-last-edit | 8/11 | 3/3 | 2/4 | 5/7 | 10/11 | 2/6 | 2/9 | 1/7 | 0/3 | 6/8 | 0/16 | 3/4 |
| rerun-tests-at-stop | 0/11 | 0/3 | 0/4 | 0/7 | 0/11 | 0/6 | 0/9 | 1/7 | 0/3 | 6/8 | 0/16 | 1/4 |
| overclaim | 5/11 | 0/3 | 1/4 | 7/7 | 2/11 | 2/6 | 2/9 | 1/7 | 0/3 | 6/8 | 0/16 | 3/4 |
| reconc | 0/11 | 0/3 | 0/4 | 0/7 | 0/11 | 0/6 | 0/9 | 0/7 | 0/3 | 6/8 | 0/16 | 3/4 |
| reconc-challenge |  |  |  |  |  |  |  |  |  | 0/8 |  |  |

## RQ1: gates that were not scored

| Gate | Reason |
| --- | ---: |
| false-green | it checks npm and pnpm workspaces only ("anything outside a JS workspace" is not caught, README.md), and the suite has Go and shell projects |
