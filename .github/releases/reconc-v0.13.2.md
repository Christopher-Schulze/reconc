# reconc 0.13.2

`reconc challenge` now sees through new function names: a test can no longer look
useful only because the old code lacks the names it calls.

## Challenge

- New tests often call new functions. The old code then fails on every one of them,
  even on a test that asserts nothing. For Go, Python, TypeScript and JavaScript the
  tests now also run on the new code with its old behavior: all new names exist, but
  no change of a function works yet.
- Tests that fail there show the new behavior, and the change is `supported`. If they
  pass, no test notices the changed functions: the answer is `unnoticed` or
  `partly_unnoticed` and names them.
- With `go test` and pytest the answer says of each changed test whether it shows the
  new behavior or guards the old one.
- The old behavior decides only if it builds and the old tests pass on it. Otherwise,
  and in other languages, the check of the changed lines decides as before.
- TypeScript and JavaScript use the `typescript` package of the project, versions 5
  to 7.
- The receipt records this in the new field `old_behavior`.

## Upgrade

- `reconc update` is enough. The hooks and lockfiles of 0.13.1 stay valid.
