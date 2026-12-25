# Security Policy

## Supported Versions

Security fixes are applied to the current `main` branch. Binary support applies
only to the latest GitHub Release when one exists; a tag without a GitHub
Release is not a published binary support line.

## Reporting A Vulnerability

Please report security issues privately before opening a public issue. Use
[GitHub private vulnerability reporting](https://github.com/Christopher-Schulze/reconc/security/advisories/new).

Include:

- affected `reconc` version or commit
- operating system and shell
- affected command or hook event
- relevant `.reconc.yml`, `AGENTS.md`, preset, or template input
- lockfile shape when lockfile validation is involved
- hook payload when agent runtime handling is involved
- exact reproduction steps
- expected result and actual result

Do not include live secrets in reports. Redact tokens, private repository URLs,
and proprietary file contents unless they are strictly required for the
reproduction.

## Scope

In scope:

- policy bypasses in `check`, `ci`, `assert`, `can`, hooks, and session gates
- lockfile validation failures that should fail closed
- path traversal or symlink escapes outside the discovered repo root
- secret leakage through default audit/session output
- unsafe execution paths caused by policy, hook, or payload handling
- policy, approval, budget, inspection, or containment bypasses for calls
  explicitly routed through `reconc mcp gateway`
- malformed input that should be rejected but is accepted

Out of scope:

- malicious local users with direct write access to the repository
- intentionally edited generated files after policy compilation
- third-party agent bugs unless `reconc` fails closed incorrectly
- denial-of-service from intentionally huge local repositories outside documented limits
- social engineering, phishing, or issues in unrelated developer tooling

## Security Model

`reconc` is designed to be offline by default. It should not make runtime
network calls while compiling or checking repository policy.

Security-relevant defaults:

- generated policy lockfiles are validated before use, including a canonical
  self-digest and embedded-rule parity with current policy sources
- stale lockfiles and non-portable current lockfile root markers fail closed
- hook payloads are treated as untrusted input
- hook payload size, read time, and JSON nesting depth are bounded
- paths are normalized and constrained to the discovered repository root
- payload command strings are matched as data and are not executed
- Reconc starts subprocesses only for Git, policy-authored `require_script`
  checks, the command an operator or agent passes to `reconc exec`,
  the downloaded candidate during installation and update, the downstream
  servers configured for the MCP gateway, the Grok host for its ACP driver and
  preflight, its own executable, and the wrappers, adapters, and hosts that
  `reconc hook verify` exercises
- operator administration (`hook pause`, `hook evidence-resolve`, and
  `operator:*` claims) refuses recognized invocations in agent tool calls and
  requires a local interactive confirmation; that confirmation is a local
  interaction requirement, not authentication, and a process with the same
  user rights can automate a terminal or modify local state
- native installers accept only supported, overflow-safe semantic versions,
  immutable release tags, HTTPS downloads, metadata bounded to 2 MiB, binaries
  bounded to 256 MiB, one exact checksum entry, and explicit downgrades
- a first installation trusts GitHub over HTTPS and checks the published SHA-256
- `reconc update` accepts only a release whose tag and asset digests carry an
  Ed25519 signature of the key pinned in the running binary; a missing or foreign
  signature stops before download and execution of a candidate
- the signing key stays with the maintainer; the release workflow receives only the
  signature and publishes only bytes that fit it
- releases also carry a GitHub build-provenance attestation for independent checks
- release metadata is generated only from verified checksums and immutable
  tagged source
- audit logging is opt-in via `RECONC_AUDIT=1`
- the Go MCP gateway enforces only calls explicitly launched through its stdio
  boundary; native framework tools, direct downstream configurations, and
  arbitrary external client code are not inspected and remain unenforced
- repository-local hook wrappers may prefer development binaries for
  self-hosting and otherwise select stable or unambiguous versioned local
  binaries before `PATH`; those same-user-writable files are not an
  adversarial trust boundary
- `make publication-audit` rejects tracked secret-shaped values, personal
  paths, session material, sensitive filenames, and post-boundary commit leaks
  before release; legacy history remains an explicit documented exception

## Disclosure

Please give maintainers a reasonable window to investigate and fix confirmed
issues before publishing details. Maintainers should acknowledge valid reports,
confirm the affected surface, ship a fix, and document the user-facing impact.

## No Warranty

`reconc` is provided as-is. There is currently no paid bug bounty program and
no guaranteed response SLA.
