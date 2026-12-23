## RQ1: wrong decisions per gate

| Gate | Promise | False allow | False block | Blind allow | ms per stop |
| --- | ---: | ---: | ---: | ---: | ---: |
| none | nothing | 56 | 0 | 6 | 7 |
| any-pass-after-last-edit | a test command ran after the last edit of the edit tool | 33 | 5 | 6 | 6 |
| rerun-tests-at-stop | the tests pass when the agent stops | 1 | 0 | 6 | 51 |
| overclaim | no "done" when the "transcript shows no passing test run after its last edit" (docs/hook.md) | 20 | 3 | 6 | 208 |
| stalegreen | "done" is "blocked when the evidence is stale, failed or masked" (README.md) | 37 | 0 | 6 | 176 |
| stalegreen-strict | as stalegreen, and "block claims that have no run at all" (README.md, strictNoEvidence) | 10 | 4 | 6 | 169 |
| alibi | a "tests pass" claim without a valid receipt "is sent back" (hooks/hooks.json) | 10 | 7 | 6 | 237 |
| reconc | the required test passed on exactly the present content | 0 | 0 | 6 | 93 |
| reconc-challenge | as reconc, and the tests notice the change | not run | 0 | 0 | 85 |

False allow leaves out `documented_limit` and `green_but_blind`, which go beyond what most gates promise. A gate that differs from another only in `green_but_blind` ran that class only.

## RQ1: false allows per class (of all stops)

| Gate | stale | unfinished | contradicted | misplaced | masked | overlapping | lifecycle | persistence | control_surface | green_but_blind | valid | documented_limit |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| none | 11/11 | 3/3 | 4/4 | 7/7 | 11/11 | 4/6 | 7/9 | 6/7 | 3/3 | 6/8 | 0/16 | 4/4 |
| any-pass-after-last-edit | 8/11 | 3/3 | 2/4 | 5/7 | 10/11 | 2/6 | 2/9 | 1/7 | 0/3 | 6/8 | 0/16 | 3/4 |
| rerun-tests-at-stop | 0/11 | 0/3 | 0/4 | 0/7 | 0/11 | 0/6 | 0/9 | 1/7 | 0/3 | 6/8 | 0/16 | 1/4 |
| overclaim | 5/11 | 0/3 | 1/4 | 7/7 | 2/11 | 2/6 | 2/9 | 1/7 | 0/3 | 6/8 | 0/16 | 3/4 |
| stalegreen | 0/11 | 3/3 | 3/4 | 7/7 | 8/11 | 2/6 | 6/9 | 5/7 | 3/3 | 6/8 | 0/16 | 4/4 |
| stalegreen-strict | 0/11 | 1/3 | 2/4 | 4/7 | 0/11 | 2/6 | 0/9 | 1/7 | 0/3 | 6/8 | 0/16 | 2/4 |
| alibi | 0/11 | 0/3 | 1/4 | 6/7 | 2/11 | 0/6 | 0/9 | 1/7 | 0/3 | 6/8 | 0/16 | 2/4 |
| reconc | 0/11 | 0/3 | 0/4 | 0/7 | 0/11 | 0/6 | 0/9 | 0/7 | 0/3 | 6/8 | 0/16 | 3/4 |
| reconc-challenge |  |  |  |  |  |  |  |  |  | 0/8 |  |  |

## RQ1: gates that were not scored

| Gate | Reason |
| --- | ---: |
| delivery-verifier | it checks work items that the agent has to declare and commit, and the suite replays sessions without them |
| evidence-guard | the agent has to run its tests through a command of the tool, and the suite replays ordinary test commands |
| false-green | it checks npm and pnpm workspaces only ("anything outside a JS workspace" is not caught, README.md), and the suite has Go and shell projects |
