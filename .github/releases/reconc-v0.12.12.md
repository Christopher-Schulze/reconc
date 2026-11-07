# reconc 0.12.12

Command requirements now recommend an execution that records usable evidence.
Blocking reports, Stop feedback and executable Next actions use `reconc exec`
rather than suggesting a bare command whose host may not certify its outcome.

- Configured shell commands remain one exact `--shell` argument, preserving
  quoting, arguments, pipelines, expansions and redirects.
- Session evidence and `--staged` candidate proof remain distinct. Persisted
  staged Next actions and stale-decision replay retain the staged requirement.
- Presence-only command rules use the same recording route and retain their
  existing ordering semantics.
- Stop and commit gates, causal freshness, and outcome trust remain unchanged.
  Unverified output cannot certify success; authoritative Claude results and
  consistent structured Codex exit statuses remain accepted.
- The hook compatibility registry recognizes the previous published release.
