# Contributing to Reconc

Reconc is a small Go CLI with a deliberately strict correctness and trust
boundary. Contributions should keep the binary deterministic, offline by
default, fail-closed on invalid policy or evidence, and honest about what a
repository-local control plane can enforce.

## Before You Start

- Use the [bug form](https://github.com/Christopher-Schulze/reconc/issues/new?template=bug.yml) for reproducible defects.
- Use the [feature form](https://github.com/Christopher-Schulze/reconc/issues/new?template=feature.yml) for substantial behavior changes.
- Report vulnerabilities only through the private route in [SECURITY.md](SECURITY.md).
- Keep pull requests focused on one logical change. Large changes should agree
  on scope in an issue before implementation.

## Development Setup

Requirements:

- Go 1.27
- macOS 13 Ventura or later when developing on macOS
- Git and a POSIX shell
- Bun 1.3.14 only for the executable OpenCode, Kilo Code, Oh My Pi, DeepSeek Harness, and Pi adapter tests
- Python 3.13.14 only for the hash-pinned disposable LangChain MCP interoperability test

Build and inspect the CLI:

```bash
git clone https://github.com/Christopher-Schulze/reconc.git
cd reconc
make build
./.build/bin/reconc --help
```

Do not bootstrap Reconc, install generated hooks, or run repository-targeted
Reconc commands against this source repository. `make self-host` creates and
uses isolated temporary repositories to test the product as a user runs it.

## Make A Change

- Put behavior in `internal/`; keep `cmd/reconc/main.go` thin.
- Preserve deterministic ordering, explicit schemas, and stable format versions.
- Treat policy, hook payloads, Git output, and repository paths as untrusted input.
- Update public documentation with behavior changes. Public command,
  hook-verification, and schema inventories are registry-owned; regenerate
  their marked Markdown sections with `make reference-docs` instead of editing
  generated rows by hand.
- Add tests that fail when the implemented contract is broken. Do not pin prose
  when a semantic invariant can be tested directly.
- Preview policy changes with `reconc policy author . --candidate FILE`. Add
  evidence flags when the change needs an Impact Lab delta, and use `--apply`
  only after reviewing the schema, compiler, conflict, provenance, and impact
  output. Policy-config schema changes must update the canonical registry,
  embedded-byte digest tests, parser/compiler regressions, and generated
  references together.
- Do not include source-planning TASK files; this repository keeps them local
  and gitignored.

## Verify The Result

Use the bounded cached loop while iterating:

```bash
make test-fast
```

Run the complete contributor gate before opening a pull request:

```bash
make test
make test-langchain
make self-host
```

Before a release, and only then, run the pre-release gate:

```bash
make release-check
```

`make test-fast` checks formatting and both Go modules with the Go build cache
enabled and rejects stale generated reference sections. `make test` covers
formatting, the publication audit, and cached tests of both modules.
GitHub CI runs Linux checks automatically. Select `macos_checks: true` when
manually starting CI to run the complete macOS tests and self-hosting checks.
They run only on explicit manual selection, never as part of a release.
`make release-check` first checks that the hook registry names every release.
It adds tidy, `make lint` (Staticcheck), Govulncheck, every test of both
modules again, the release-trust contract, and self-hosting; it runs only
before a release. Vet and the race suites run in the release workflow;
`make vet` runs vet alone.
`make publication-audit` reruns the boundary scan on its own. `make test-langchain` builds the Go gateway and fixture, invokes them
through LangChain's official pinned MCP adapter with no model or service, and
denies runtime network access. Its Python environment is external test
infrastructure, never a shipped Reconc dependency.
The test, release-check, and coverage targets use at most two processors by
default to keep an 8 GB development machine responsive.
The GitHub workflows set their own numbers. Set `TEST_PARALLELISM` to a
different positive integer when the host has enough capacity. `make coverage`
instruments every package in each module, writes separate root and template
profiles, and reports the measurements for review only. `make cover` records
the same measurements and also writes separate HTML reports. Coverage review
does not replace platform-specific tests. Changes to
release generation, schemas, completion, manpages, installers, or provenance
should also run the relevant release command documented in the
[Makefile](Makefile).

For a deliberate performance review, run `make benchmark-record` followed by
`make benchmark-compare`. Results use same-run calibration and exact environment
compatibility instead of absolute CI duration thresholds. Refresh the checked
baseline only after reviewing both raw and normalized metrics, with `make
benchmark-baseline CONFIRM_BENCHMARK_BASELINE=1`. The `Calibrated Benchmarks`
workflow provides the same bounded comparison for benchmark-sensitive pull
requests, its weekly schedule and manual dispatch. Ordinary pushes do not
start that workflow.

Test setup may cache only immutable, authenticated inputs and must return
detached values to each caller. Repository roots, receipts, policy locks, Git
state, process environment, and runtime evidence remain test-owned because
their identities or mutations are part of the behavior under test. Batch
fixture mutations only when they cross the same production boundary and retain
separate assertions for persistence, rotation, tampering, and cleanup.

## Pull Requests

Describe the problem, the bounded solution, externally visible behavior, and
the evidence used to verify it. Include documentation and security impact even
when the answer is "none." Do not commit generated build output, mutable
`.reconc/` runtime state, credentials, private repository material, or session
data.

Releases are maintainer-owned. Only the maintainer's explicit instruction
assigns a release version to a chosen commit or authorizes replacing a
published release. Do not move published tags or replace release assets
without that exact authorization; publication uses the explicit release
workflow.

By submitting a contribution, you agree that it may be distributed under the
repository's [MIT License](LICENSE).
