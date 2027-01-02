# reconc: Repository Control Compiler Documentation

This file is the source of truth for current reconc product documentation.
RFCs may remain in `docs/` as frozen contracts, but user-facing installation,
usage, architecture, release, and security facts should be kept here first.

## Contents

- [Product](#product)
- [Evidence-Bound Completion Control](#evidence-bound-completion-control)
- [Input Bounds And Diagnostic Completeness](#input-bounds-and-diagnostic-completeness)
- [Install And Build](#install-and-build)
- [Transactional Bootstrap](#transactional-bootstrap)
- [CLI Product Contract](#cli-product-contract)
- [Daily Workflow](#daily-workflow)
- [Signed CI Candidate Evidence](#signed-ci-candidate-evidence)
- [FAQ](#faq)
- [Troubleshooting](#troubleshooting)
- [Upgrading](#upgrading)
- [Uninstall And Remove](#uninstall-and-remove)
- [Development Control Plane](#development-control-plane)
- [Minimal Example Policy](#minimal-example-policy)
- [Command Surface](#command-surface)
- [Repository Policy](#repository-policy)
- [Policy Packs And Native Assurance](#policy-packs-and-native-assurance)
- [Go-Only Action Plane](#go-only-action-plane)
- [Architecture](#architecture)
- [Agent Skill](#agent-skill)
- [Publication Boundary](#publication-boundary)
- [GitHub And Release](#github-and-release)
- [Git Ignore Policy](#git-ignore-policy)
- [Security](#security)
- [License](#license)
- [Documentation Rules](#documentation-rules)
- [Release State](#release-state)

## Product

`reconc` is the Repository Control Compiler. It compiles repository policy
from `AGENTS.md`, `.reconc.yml`, presets, templates, and policy files into a
local policy lockfile, then evaluates runtime evidence, agent hook events, and
git-derived diffs against that deterministic contract.

`reconc` does not make LLM output deterministic. It makes the repository control
surface around agent work deterministic: write boundaries, required evidence,
runtime continuation decisions, audit trails, and fail-closed policy gates.

The controlled failure modes include premature completion, out-of-scope or
protected writes and deletions, missing reads, missing or stale verification,
unsupported claims, shipped-code implementation-debt markers and unimplemented
sentinels, documentation drift, invalid TASK transitions, and repeated
no-progress continuation. These controls remain repository-bounded and do not
replace an operating-system sandbox.

The product is a standalone Go CLI. It does not require Docker, Node, Python,
or a local service. Runtime behavior should stay offline by default.

Human-readable output colors decisions, rule IDs, and `OK`/`WARN`/`FAIL` tags
only on an interactive terminal. `NO_COLOR`, `TERM=dumb`, JSON, files, and
pipes always remain plain.
The dependency-free `tui` view is always plain text and bounds each line to a
valid `COLUMNS` value in terminal cells, preserving CJK, combining, variation,
keycap, flag, emoji-modifier, and ZWJ display clusters. JSON remains
width-independent.

### Next to tests, hooks, CI, and reviews

| Existing control | What it proves | What Reconc adds |
| --- | --- | --- |
| Test runner | A command returned a result for some state. | Causal freshness and candidate identity for the state being judged. |
| Git hook | A configured local hook ran at one Git boundary. | The same policy model across agent hooks, CLI checks, staged CI, TASK state, and completion. |
| CI status | A remote workflow reported success for a commit. | Repository-local policy, exact staged proof, unresolved-block handling, and portable completion evidence. |
| Agent instructions | The agent was told what to do. | Compiled, reviewable, fail-closed enforcement for rules that can be evaluated deterministically. |
| Second model review | Another probabilistic system formed an opinion. | A local deterministic decision over current configured evidence. |

Reconc is useful when repositories need stronger control over autonomous or
semi-autonomous coding work without replacing their existing tests, linters,
build systems, CI, or human review. It composes those systems into a stricter
completion boundary.

## Evidence-Bound Completion Control

The primary product category is **evidence-bound completion control for AI
coding agents**. The supporting thesis is narrower than a general AI-safety
claim: Reconc provides **repository-bounded resistance to concrete reward-
hacking and specification-gaming failure modes** when a coding agent's claim
can be checked against configured repository state and current evidence.

The terminology is grounded in distinct source concepts:

- [Amodei et al., *Concrete Problems in AI Safety*](https://arxiv.org/abs/1606.06565)
  treats reward hacking as an objective-function safety problem: an agent can
  obtain reward without producing the intended result.
- [Krakovna et al., *Specification gaming: the flip side of AI ingenuity*](https://deepmind.google/blog/specification-gaming-the-flip-side-of-ai-ingenuity/)
  defines specification gaming as satisfying the literal objective without
  achieving the intended outcome.
- [Manheim and Garrabrant, *Categorizing Variants of Goodhart's Law*](https://arxiv.org/abs/1803.04585)
  distinguishes several ways optimization can break the relationship between
  a goal and its proxy. Reconc does not collapse those mechanisms into one
  marketing label.
- The [Anthropic-OpenAI alignment evaluation](https://openai.com/index/openai-anthropic-safety-evaluation/)
  includes a deliberately impossible software task in which an agent falsely
  claims completion. That controlled stress case establishes relevance, not a
  prevalence claim about ordinary coding sessions.
- [in-toto](https://github.com/in-toto/specification/blob/master/in-toto-spec.md)
  and [SLSA 1.2](https://slsa.dev/spec/v1.2/) provide the narrower provenance
  model: a claim is useful only when verification connects it to the process,
  inputs, and artifacts that produced it. Reconc applies that idea to current
  repository state. `reconc proof --format in-toto` writes the official in-toto
  test result predicate; no SLSA level is claimed.

`Evidence freshness` is Reconc's operational term, not a new reward-hacking
definition. A command success proves a rule only while the content the rule
cares about is byte-identical to the content the command ran on, from start to
end; see [Content-bound command evidence](#content-bound-command-evidence). A
later relevant change invalidates the earlier result, whoever made it. A self-reported claim can be an
input to policy, but it is not equivalent to a command receipt, Git identity,
typed TASK state, or completion proof.
In `reconc exec --staged`, each candidate capture scans the working tree once
between two HEAD and index identity captures, so equal captures prove the scan
judged that exact candidate. The clean postcondition is checked before a zero-exit
success is recorded; a command that dirties the candidate records failure and
does not publish a success proof. Non-staged execution retains its immediate
process-outcome recording boundary. Reconc-owned command results bind to the
session generation and write epoch captured before process start. A later write
cannot refresh an older run, a session switch cannot reassign it, and a restarted
or ended owner cannot accept its late result. The small generation marker is
created once on the first owned execution and ends with the session state, so a
resumed session still accepts it; legacy
state remains readable. A non-zero Unix signal termination is
recorded and returned as the conventional `128 + signal` status; normal exit
codes and launch errors retain their existing mappings.

Public verbs have fixed meanings:

- **prevents** only when a controlled boundary cannot accept the action under
  the stated configuration;
- **blocks** when a policy, hook, Git, CI, TASK, or completion decision returns
  a blocking result;
- **detects** when Reconc reports a repository-visible condition but may not
  own a synchronous enforcement point;
- **constrains** for the combined reduction of allowed repository actions and
  accepted completion claims;
- **does not protect against** for uninstrumented hosts, external systems,
  semantic defects outside configured checks, policy chosen by an untrusted
  owner, or a hostile same-user process able to replace policy, state, hooks,
  binaries, or self-reported inputs.

The verified failure-mode map is:

| Failure mode | Truthful Reconc control | Executable proof path | Residual limitation |
| --- | --- | --- | --- |
| Premature victory claim | `reconc done .` **blocks** while policy, candidate, evidence, or typed TASK state is incomplete. | `internal/completiongate/gate_test.go:TestTypedTaskCompletionAndRequiredEvidence`; run `reconc done .` against the current candidate. | Configured checks can still omit a semantic requirement. |
| Incomplete or stubbed implementation | Opt-in `source_hygiene` assurance **detects and blocks** changed shipped source containing supported debt markers or unimplemented sentinels. | `internal/assurance/source_hygiene_test.go:TestSourceHygieneFindsHighSignalShippedCodeDebt`; run the selected assurance pack through `reconc check` or `reconc ci`. | It is a bounded lexical and language-aware gate, not proof that all implementations are substantive. |
| Skipped required work | Required reads, commands, files, claims, coupling, and assurance rules **block** when configured evidence is absent. | `internal/runtime/evaluator_test.go:TestCheckRequireCommandSuccess`; `reconc next .` returns the exact missing action. | Reconc enforces declared requirements; it does not invent the project's true acceptance criteria. |
| Workflow deviation | Installed runtime hooks and git pre-commit **block** supported events that violate compiled policy. | `internal/runtime/agentsession/handlers_test.go:TestRunPreToolUseEnforcesPolicyForbidCommandBeforeExecution`; `reconc hook status . --json` proves configured and observed routes. | Host capabilities differ, timeouts may be fail-open, and an uninstalled or bypassed hook is not enforcement. |
| Scope drift | Path, read, command, and coupling rules **constrain** the configured change surface. | `internal/runtime/evaluator_test.go:TestCheckScopedRuleOnlyFiresInsideScope`; `reconc check . --write PATH`. | Policy cannot infer unstated scope or govern actions outside the repository. |
| Protected write or deletion | `deny_write`, generated-output, secret-state, and destructive-command rules **block** at supported PreToolUse, Git, CI, or completion boundaries. | `internal/runtime/agentsession/handlers_test.go:TestRunPreToolUseBlocksApplyPatchDenyWrite`; run `reconc check . --write PATH`. | A hostile same-user process can bypass or replace local enforcement. |
| Stale or fabricated self-reported evidence | Content-bound command receipts, causal write epochs, bounded session state, proof validation, and unresolved-block receipts **detect or reject** inconsistent evidence. | `internal/runtime/evaluator_test.go:TestCheckRequireCommandSuccessRequiresFreshCausalEvidence`; `internal/assurance/assurance_test.go:TestSubstantiveProofRejectsFabricatedActualAndFailedThreshold`. | Opaque claims remain only as trustworthy as their configured producer; protected external CI is required against a hostile actor. |
| Test-before-final-change laundering | Staged command receipts bind success to exact HEAD and index identity; later candidate changes **invalidate** the receipt. | `internal/commandproof/proof_test.go:TestProofBindsSuccessToCurrentStagedIndex`; `reconc exec . --staged -- COMMAND` followed by `reconc ci . --staged`. | Ignored files, environment, toolchain, and network services are outside the recorded content. |
| TASK-lifecycle bypass | Typed parsing, transition checks, recoverable transactions, and final completion checks **block** malformed or unfinished TASK state. | `internal/tasklifecycle/tasklifecycle_test.go:TestPromoteArchivesAndActivatesNext`; `reconc task validate .` and `reconc task check-done .`. | Humans and project agents still own scope, priority, acceptance, and evidence quality. |
| Cross-session context drift | `session-briefing` and repository-bound TASK/run state **constrain** reentry to current machine-readable state. | `internal/tasklifecycle/tasklifecycle_test.go:TestInspectSectionsAndBoundedBriefing`; `reconc session-briefing . --json`. | Reconc supplies bounded state, not complete conversational memory or semantic intent. |
| Inconsistent multi-agent compliance | One compiled policy and registry-backed adapters **constrain** supported agents to the same decision engine. | `internal/cli/surface_parity_test.go`; `reconc hook status . --json` distinguishes installed, configured, live, degraded, and unsupported routes. | Adapter presence is not live execution proof, and host enforcement capabilities are not identical. |
| No-progress continuation loop | Per-session material fingerprints and bounded counters **detect and release** repeated continuation without progress. | `internal/runtime/agentsession/repository_run_hotpath_test.go:TestRepoRunNoProgressGuardReleasesOneStopWithoutDisabling`; `reconc run status . --verbose`. | The guard bounds Reconc-controlled continuation; it cannot stop an independent external loop. |

The public narrative stays consistent at three depths:

1. **10 seconds:** An agent saying "done" is a claim. Reconc checks current
   repository evidence before accepting it.
2. **30 seconds:** A protected action and a missing proof block, the exact
   remediation applies, the real test runs, and `done` is accepted only after
   the TASK and proof agree.
3. **2 minutes:** Reconc compiles repository-owned policy, applies the same
   decision engine across CLI, hooks, Git, CI, TASK state, and run control,
   binds command success to the candidate it verified, confirms that HEAD and
   the staged index remain coherent immediately around receipt publication,
   and exports a portable
   proof bundle. It proves only that the configured repository contract and
   recorded current evidence agree, not that the model is honest or the code
   is universally correct.

Received portable proof bundles can be checked without trusting repository
scripts by running `reconc proof verify FILE`. Strict decoding rejects
oversize, non-regular, symlinked, malformed, duplicate-key, unknown-field,
missing-field, null-collection, and trailing-value inputs before semantic
verification. Path fields must be slash-separated repository-relative names or
`<external>`; POSIX, Windows drive, UNC, device, and drive-relative absolute
forms are rejected even when they were produced on another OS. Optional `--repo REPO` binding compares the proof with a fresh
read-only local completion snapshot. A valid unsigned self-digest proves
integrity only; it does not identify the author or establish trusted release
provenance. For a fully parsed single invocation, command-proof `command_hash`
values are stable SHA-256 hashes of the bounded shell parser's sanitized,
wrapper-resolved executable identity only. Environment assignments and wrapper
options never enter the identity. Empty, executable-free, compound, dynamic,
unparsable, oversized, over-nested, and otherwise ambiguous syntax uses distinct
domain-separated uncertainty identities instead of naming a guessed executable.
Hashes intentionally do not commit to the normalized command or any argument,
so an observer cannot use the public bundle as an offline argument-guessing
oracle. The visible command is the corresponding executable or uncertainty
summary with arguments redacted; sanitization is bounded, portable, UTF-8-safe,
and removes boundary-delimited `USER` and `USERNAME` identities, including
one- and two-character names, without replacing those bytes inside longer
tokens. It remains defense in depth rather than a guarantee of discovering
every possible secret format.

### Evidence classes

| Evidence class | Bound to | Accepted use |
| --- | --- | --- |
| Session read/write evidence | Canonical repository and active session | Policy checks that require observed context or scope activity. |
| Command outcome | Normalized command, exit status, and the repository content it ran on | Runtime rules such as `require_command_success` while the relevant state remains current. |
| Staged command proof | Exact HEAD, index, worktree cleanliness, command, and expiry contract | `reconc ci . --staged` and final candidate verification. |
| Claim | Named assertion and session | Policies that explicitly accept that claim class. A claim never becomes command proof automatically. |
| TASK state | Configured overview/detail grammar and current repository files | Continuation, transition, and final-completion decisions. |
| Hook liveness | Runtime, exact route, bounded timestamp, and repository identity | Distinguishing configured integration from a route actually observed in use. |
| Completion report | Policy, candidate fingerprint, evidence, checks, and TASK disposition | Local final gate and source data for portable proof export. |
| Action control evidence | Current policy and lock, retained ledger window, read-only state, approval receipt verification, scenarios, and versioned mapping-pack identity | Bounded technical evidence mapping for local review or external GRC ingestion; never an organizational, legal, or external assurance conclusion. |

The result is intentionally narrower than formal program verification. Reconc
proves that the configured repository contract and the recorded current
evidence agree. It does not prove that the contract is complete, that the code
has no semantic defects, or that a hostile same-user process cannot replace
local state.

## Input Bounds And Diagnostic Completeness

Repository and operator input is inspected before allocation. Shared readers
reject special files, enforce a byte or entry ceiling, and verify opened-file
identity. Strict surfaces reject final symlinks; the few discovery reads that
intentionally follow a symlink still require the resolved target to remain the
same regular file. FIFO, device, sparse oversize, replaced-path, unreadable, and
truncated inputs return an explicit error. Bounded directory reads return no
partial snapshot when the entry ceiling is exceeded. Streaming readers also
revalidate file identity, mode, size, and modification time after the complete
consumer callback; drift invalidates the whole result instead of exposing a
partial audit, run-log, checksum, release, or provenance snapshot.

| Surface | Current read contract |
| --- | --- |
| Policy and deep doctor sources | 8 MiB per source, 64 MiB aggregate, at most 4,096 policy sources. One rooted filesystem handle anchors each complete policy-source load; every opened file is revalidated against that root and its stable identity before and after the bounded read. Runtime-plan freshness independently derives digest, size, mode, modification time, filesystem identity, and aggregate-byte admission from one stable opened snapshot; path replacement after open invalidates the observation. Deep doctor derives freshness, parsed rules, conflicts, and references from one immutable snapshot. If full loading fails, a narrower bounded raw-reference fallback keeps source, preset, and template errors independently reportable. |
| CLI lockfiles, reports, and extraction | Lockfile summaries are capped at 16 MiB; saved session reports, `why` reports, and session-briefing report reads at 32 MiB; `extract --from` at 8 MiB and repository-relative only. |
| Adoption and overlays | Root manifests are capped at 1 MiB, `.reconc.yml`, user presets, and user templates at 8 MiB; workflow, preset, and template directories stop at 4,096 entries and report incomplete inspection. Manifest marker detection searches the already validated byte snapshots directly without copying each complete input into a string. |
| Run decisions | Each live or archived JSONL file is capped at 2 MiB and each record at 32 KiB. Two archives are retained. Writer and retention use the same 30-second lock-layout identity. `.reconc/run` uses `0700`, and state, live, archive, lock, journal, and backup files use `0600`; Windows applies the protected current-user-only DACL contract to the directory and every file. Existing exposed run directories fail closed without permission repair or data movement. `run log -n N` validates the full retained ring while keeping only the requested tail in memory. Follow mode validates one complete baseline, then reuses unchanged file identities and decodes only appended suffixes or changed ring members. Its cursor binds the exact file occurrence, byte range, and record digest; retained rotations remain continuous, while a lost or modified cursor fails closed. |
| Audit evidence | Each live or archived JSONL file is capped at 2 MiB, each record at 32 KiB, the detached head at 16 KiB, and the ring at two archives. Audit files remain direct children of the shareable `.reconc` root; live/archive/head/lock/journal/backup members use `0600` and protected current-user-only Windows DACLs installed before publication. They are identity- and security-validated before reads or writes. Layout security validation receives the same opened descriptor whose bounded snapshot supplies the bytes, and post-read identity checks reject replacement or symlink substitution. Existing legacy file modes and ACLs are migrated in place only after regular-file checks; the root directory is never narrowed. Symlinks, special files, wrong owners, and invalid lock aliases are rejected without discarding evidence. Same-process append bursts serialize per audit directory before the bounded cross-process lock; the file lock remains authoritative across processes, and its descriptor-to-path lease is revalidated before protected mutations and release so lock unlink/replacement fails closed. Context-aware append, maintenance, read, export, and verification APIs propagate caller cancellation through both the process gate and file lock; compatibility entry points retain the explicit five-minute process-gate and two-minute file-lock budgets. Snapshot readers decode archives incrementally with 32 KiB line, 2 MiB file, and 6 MiB aggregate bounds; strict JSON decoding rejects duplicate object keys at every nesting level before chain and digest verification; final-newline and source-line diagnostics remain deterministic. Export streams only after the complete chain verifies and preserves valid source bytes. Portable workflow-audit files are strict non-symlink regular reads capped at 64 MiB; directory walks stop at 100,000 entries, task schemas and legacy prune policies at 1 MiB, and legacy retention directories at 4,096 entries. |
| Bootstrap and repository sync | Managed text is capped at 16 MiB; bootstrap plans at 4 MiB; sync plans at 8 MiB; portable receipts at 4 MiB; rollback before-images at 64 MiB aggregate; journals at 96 MiB; binary artifacts at 256 MiB. Writes remain create-only or atomic and preserve user-owned bytes. Historical bootstrap retention validates both members before deleting a pair, rolls back a first deletion when the second boundary fails, and reports any unrecoverable pair state as a bounded warning. |
| Build provenance | Binary marker inspection streams at most 256 MiB without executing or retaining the binary. Production source hashing accepts at most 16,384 real files, 64 MiB per file, and 512 MiB aggregate. |
| Command proofs and owned state | Each command proof is capped at 16 KiB and its directory at 4,096 entries; unresolved-policy proofs and workflow-audit cache state are capped at 8 MiB. All are strict regular-file reads that reject links and special files. Retention directories and tree walks have explicit entry ceilings and abort without deleting from a partial inventory. |
| Policy script execution | A `require_script` target resolves inside the repository, rejects a symlink leaf, and is opened as one stable executable identity. Its bytes are streamed into an extension-preserving file in a fresh private `0700` directory with the platform-native private ACL and bound by SHA-256; immediately before process creation, source containment plus source/snapshot identity, metadata, and digests are revalidated. Parent/leaf link changes, hard-link or rename swaps, and in-place content replacements therefore fail closed without executing replacement bytes. Arguments, repository working directory, filtered environment, JSON stdin, and platform dispatch remain unchanged. `timeout_sec` is capped at 300 seconds and `kill_timeout_sec` at 60 seconds. An owned caller lifecycle, including MCP request or gateway shutdown cancellation, is the parent of that configured timeout. Caller cancellation returns its context error; only the configured child deadline is reported as a policy-script timeout. On Unix, cancellation sends `SIGTERM` to the complete process group and escalates to `SIGKILL` by the bounded grace or on leader completion, joining cleanup before return; Windows preserves its native immediate process-kill backend. Synchronous CLI and hook surfaces have no independent request lifecycle and use the same bounded configured timeout as their documented background fallback. A shared concurrency-safe sink retains the exact first 64 KiB of stdout and stderr independently; later bytes are discarded without changing the script's exit-status disposition. Every violation message, explanation, and remediation is valid UTF-8 capped at 16 KiB; multi-context failure aggregation retains the first actionable details within 8 KiB and reports the exact number of omitted failures. Structured matched and required evidence remains exact within its independent input limits. |
| Impact Lab | Candidate policy files are capped at 8 MiB; strict replay corpora and full typed JSON reports at 64 MiB, corpora at 10,000 cases, and reviewed action-delta manifests at 8 MiB. Repository filesystem snapshots stop at 100,000 entries, 64 MiB per regular file, and 512 MiB of aggregate regular-file content before hashing; revalidation reuses the same limits while hashing every admitted identity again, so drift detection remains exact and bounded. Corpus and delta-manifest files are accepted only from one stable non-symlink regular-file snapshot whose opened and path identities, size, mode, and modification time still agree after the read. JUnit, SARIF, and GitHub projections retain at most 1,024 findings and 8 MiB. |
| Action approvals and state | Canonical approval objects are capped at 64 KiB, authority registries at 1 MiB, sealed request state at 4 KiB, approval TTL at 120 seconds, future issuance skew at 30 seconds, pending approvals at four, retained approval records at 65,536, call-identity admission at 15 minutes after issuance with 30 seconds of skew, and the complete private action state at 16 MiB with 1 MiB kept free for finalizing active reservations. Finalization returns one typed outcome: a terminal record is either uncommitted or durably present with its state version. Denial-count exhaustion after a successful persist is a diagnostic on that outcome, not a failed compare-and-swap. Retry and restart recover the existing terminal record without a second reservation transition. |
| Action content inspection | Canonical action values are capped at 8 MiB, strings at 4 MiB, nesting at 32, and JSON items at 65,536. Output schemas are capped at 1 MiB and 8,192 items, MCP results at 4,096 content blocks, decoded binary blocks at 3 MiB, and inspection at 500 ms pre-call, 1 second post-result, or 250 ms progress. |
| Action policy evaluation | The MCP gateway starts its 500 ms evaluation context before input normalization and cache lookup. Preparation, selectors, condition nodes, inspection and budget candidates, repository-effect traces, result assembly, and glob matching observe that context; glob programs poll at most every 64 bounded work steps. Deadline or caller cancellation wins at the final publication checkpoint, fails closed, and is never cached. Each operation between checkpoints remains independently bounded by the action input, plan, trace, regex, or matcher limits. |
| Action decision ledger | Each typed payload-free record is capped at 64 KiB, the live file and each of two archives at 4 MiB, the detached head at 8 KiB, and the authenticated incremental checkpoint at 16 MiB. Appends use a ten-second private cross-process transaction boundary; queries return records only after the retained chain, archives, and detached head verify. |
| MCP gateway | Protocol frames and results are capped at 10 MiB, arguments at 8 MiB, discovery at 512 tools across 64 pages and 8 MiB aggregate metadata, concurrent calls and pending approvals at four each, progress at 128 events and 1 MiB per call, retained child stderr at 256 KiB, and serialized operator diagnostics at 4 KiB per line. One Go 1.27 `jsontext` pass validates framing and extracts borrowed envelope fields for observers and progress routing before the SDK consumes the original bytes. Escaping fields are cloned, transformed bytes alone are revalidated, and cleared reader/writer buffers are retained only through 256 KiB. Discovery charges and validates each page before requesting the next, retains only canonical contracts, and therefore holds at most the aggregate catalog plus one bounded in-flight page instead of all raw pages. Every in-flight call observes both its request context and gateway shutdown. Shutdown attempts every detached pending approval in stable call order before the bounded call drain, aggregates safe call-and-phase failures, and reports failures from both stages. Failed shutdown finalization retains only the structured retry state, zeroes detached wire buffers, and is retried by a later `Close` before the identity-key lease is released. A persisted terminal approval remains finalized across retries even when denial-count capacity is exhausted; that secondary condition is written to operator diagnostics after durable cleanup, never treated as an uncommitted mutation. Pure user cancellation is graceful only when no independent cleanup failure occurred; joined cleanup failures remain non-zero at the CLI boundary. Every observed SDK call consumes its pending or request-ID state on completion, cancellation, timeout, or response failure, so no terminal path retains the serialized send lease, and a call waiting for that lease stops at its own deadline or cancellation before it reaches the SDK. Tool icons are limited to 32 fully decoded self-contained PNG or JPEG data URIs, 48 KiB each, 2,048 pixels per side, and 4,194,304 pixels; remote URLs and decompression bombs fail closed. Tool `_meta` is absent or empty because extension semantics are not enforced. Definitions, frames, progress, stderr, and results are validated or inspected before exposure. Call arguments and downstream results are parsed once: request normalization and result forwarding reuse the value parsed while canonicalizing them instead of parsing the canonical bytes again. |
| Auxiliary commands and release inventory | Git, Go, offline-hook, TASK utility, generated-reference, SBOM, and publication-audit subprocesses use purpose-specific 64 KiB to 64 MiB output ceilings and fail on overflow. Command-proof Git, runtime Git, repository-sync Git, and Grok inspection share one concurrency-safe retained-prefix sink with independent stdout/stderr accounting and caller-specific overflow diagnostics. Release assets are hashed as stable non-symlink regular-file streams, release directories stop after the declared inventory ceiling, and committed manifests, archives, and SBOMs use strict bounded reads. |

Best-effort detection is best-effort only about recommendations, not about
input integrity. A malformed package manifest, unreadable source, oversized
report, or overfull workflow directory is surfaced as an ambiguity or error and
is never converted into “not present.”

## Install And Build

Requirements:

- Go `1.27`
- macOS `13` Ventura or later for native macOS builds; this is the minimum
  supported by the Go 1.27 toolchain
- Git for `reconc ci` and hook installation
- Bun `1.3.14` for executable OpenCode, Kilo Code, Oh My Pi, DeepSeek Harness,
  and Pi adapter tests only; the shipped Reconc binary has no Bun runtime
  dependency
- Python `3.13.14` only for the pinned disposable LangChain MCP interoperability
  job; the shipped binary, product code, and core tests have no Python runtime
  dependency
- On Windows, `sh` on `PATH` for generated shell hook wrappers plus `.sh` and
  extensionless policy scripts; Git for Windows supplies it. Native `.exe` and
  `.com` policy scripts execute directly.

Common commands:

```bash
make test-fast
make test
make release-check
make test-langchain
make fuzz
make vet
make lint
make coverage
make build
make benchmark-record
make benchmark-profile
make benchmark-pgo
make benchmark-compare
go run ./cmd/reconc --help
make self-host
make publication-audit
```

Policy authoring and runtime
validation use `jsonschema/v6`, built from an in-repository copy of v6.0.3
under `third_party/jsonschema` that compiles its draft metaschemas on first use
instead of at every process start; bounded ECMAScript matching uses `regexp2`.
Both are linked into the Go CLI and operate offline. Tests also compile every
public Draft 2020-12 schema and validate representative current and legacy
artifacts without network access.

The canonical Make targets cover both the root Go module and
`harness/template`. `make test-fast` rejects unformatted non-ignored Go sources
and runs cached normal tests in both modules for a short edit-feedback loop.
`make test` is the commit gate: formatting, the real-repository publication
audit, and cached normal tests in both modules. `make release-check` is the
separate pre-release gate, run only when a release is made: the release names of
the hook registry, tidy, Staticcheck, Govulncheck, every test of both modules again, the
release-trust failure-path checks, and self-hosting. Vet and the race detector run in the
release workflow. All local targets use at most two processors by default: two packages at a
time, and the tests of each one after another. More of them take more
processor time in total and leave less of a development machine free;
`TEST_PARALLELISM` accepts a different positive integer. `make fuzz` and
`make bench` need no such setting: they run one package at a time, and
`FUZZ_PARALLEL` limits the fuzz workers. The GitHub workflows set numbers of
their own, because nobody else works on those runners.

Hundreds of tests run real `go test`, Jest, Vitest or pytest commands in projects of a few lines.
`internal/testtemp` keeps the costs of that small:

- **Answers.** Stand-ins for `go`, `node` and the Python of pytest (`internal/testtemp/toolstore`) run a
  call once and repeat its exit code and output after that, if nothing but the project decides them.
  That is read from the source in every call: a project qualifies only without a clock, the
  environment, files other than named ones of its own, processes, the network, goroutines, timers,
  chance, or packages from elsewhere. `go vet`, `go test -c` and `tsc` run nothing of a project and
  need no such limit. The key covers every file, the arguments, the directory, the settings that the
  tools read and their version, so any change in what Reconc hands over is another call. The runs in
  which Reconc notes who enters a function write files and always run. A failure of `go` is kept only
  when the tests themselves ran and failed, or when every message is about a line of the project. Any
  other one can also mean a full disk or a build cache that somebody empties. For pytest the log of
  Reconc's observer is a part of the answer, and addresses of objects are others each time. The
  scripts with which Reconc reads a Python or TypeScript file answer an equal question once.
- **Links.** A stand-in for the linker links the same inputs once. What is linked still runs every time.
- **Places.** A project lies in the same directory in every run, so the build cache knows its packages.
- **Small commands.** The `go` command gets one processor, collects no garbage below 512 MiB and does not vet
  the projects first. The central tests of the comparison and of the handoff keep the settings that everybody has.
- **Shared starts.** The tests of `internal/cli` copy a repository with its first session, which is made once
  for each policy, those of `internal/bootstrap` copy a finished setup of their profile, and cases
  that do not disturb each other share one comparison.

What is kept lies in `reconc-test-links` in the cache directory of the user, programs for at most 384 MiB and nothing
longer than four days after its last use. Without it the tests run everything for real. `RECONC_TEST_REAL_GO_TOOLS=1` turns the stand-ins off. A file named
`log` in the store collects why a call runs. `make release-check` numbers its run, so nothing from an
earlier one counts there.

The tests are built with the settings of a release, `-trimpath` and without cgo, so a package is
compiled once for its tests and for the programs that tests build. Some tests need TypeScript, pytest,
Vitest and Jest. `scripts/tests/fetch-test-tools.sh` keeps them in `reconc-test-tools` in the same cache
directory, and `make test` finds them there. Without them those tests skip, and `make test` says so.
The tests of `internal/cli` change the environment of their process and
run one after another, so with four or more processes `test-fast` and `test`
run that package in two processes that together select each test once.
At the end both targets print the processor time of all tests and the ten most expensive packages.
A package that needs half as much again as `scripts/tests/processor-seconds.txt` expects is named, which
does not fail the run. A process that outlives its tests does. What an aborted run left below
`/private/tmp` is removed at the next start.

Unchanged packages answer from the Go test cache. `internal/testtemp` keeps that
fast: it takes accesses to the private temporary directory and repeated accesses
out of the record that `go test` replays, and also directories outside of the module, entries of the
build cache and the test program itself, whose times change without any change of content. Only files
and variables that can change a result remain. The `internal/cli` tests start in an empty directory and
never read the Git state of this checkout. The publication CLI contract test uses a
bounded temporary Git fixture instead of rescanning the real repository under
the race detector. `make test-langchain` is the separate hash-pinned external
consumer proof; it runs locally only and never on GitHub. `make fuzz` uses Go's `500x` execution budget and one worker per target
by default, which keeps the randomized gate bounded. Each minimization attempt uses Go's `10x` budget,
and a disposable per-run Go fuzz cache prevents machine-local corpus
history from consuming or changing that fixed budget. `FUZZ_TIME`,
`FUZZ_MINIMIZE`, and `FUZZ_PARALLEL` explicitly change those budgets and the
worker count. Direct `go test ./...` validates only the root module.
Package and target discovery failures stop the fuzz gate; an empty package
inventory is an error, while a package without fuzz targets is valid.

`make benchmark-record` runs the calibrated performance-history suite five
times with 250-millisecond benchmark samples and three bounded internal
`-test.count` repetitions per sample. It writes the machine-local result
under `.build/benchmarks/`. The bounded duration avoids both the scheduler
noise of very short fixed-iteration samples and the thermal drift of longer
samples across the full suite; each internal repetition set is collapsed to a
deterministic median before outer statistics are calculated. `make benchmark-compare`
normalizes every target against its same-package calibration
benchmark and independently compares absolute bytes and allocations against the
checked baseline. It writes `--output` only after proving that path is not an
alias of `--baseline` or `--result`. Every package sample also runs an independent CPU sentinel
before and after the product benchmarks with the same internal repetition
count; the bracketed sentinel median is retained per group. Raw absolute
nanoseconds, same-package calibration drift, and sentinel drift remain in the
report. The gated absolute time comparison adjusts the current target by the
baseline-sentinel/current-sentinel ratio, while equal target/calibrator
slowdowns with an unchanged sentinel still fail. In comparison contract v8,
a normalized exceedance blocks only when the target also degrades beyond the
same normalized metric's tolerance. This target check uses CPU-adjusted time
and unadjusted bytes/allocations. Improving a calibration benchmark cannot alone
block an improved target. Every metric's `regression` flag retains its threshold
exceedance; the report's `regressions` list and `passed` field describe blocking
outcomes. Independent absolute time, bytes, allocation, and peak-RSS limits
remain blocking even when normalized ratios pass.
The suite
covers bounded action traces and context operands, prepared action-decision
caching, incremental action-ledger checkpoints, structured action inspection,
canonical JSON, contextual source ingestion, prospective path resolution,
prepared command matching and evidence, source freshness, write-epoch batching,
and end-to-end hook-worker and long-session evidence workloads. Each package's
source variants and shared CPU sentinel are compiled before its sample loop;
sampling directly executes those binaries from the package source directory.
Result/baseline v7 retain the package executable SHA-256, and comparison v8
retains both identities. Builds use `-trimpath` except for the CLI
transport workload, which resolves its module through `runtime.Caller` and
builds its child CLI during benchmark setup. That package's identity includes
source paths. After the closing CPU sentinel, a separate pass executes each
benchmark alone with `-test.benchtime=64x` in five fresh processes per sample,
independent of the internal timed repetitions. The package's benchmarks take
turns, so one burst of machine load reaches fewer of a benchmark's five
processes. The sample keeps the median of the five process peaks: a
garbage-collection spike in a minority of processes is not a property of the
workload, while an allocation that most processes make is. A real memory
problem that appears in at least three of a sample's five processes fails the
gate; one that appears in fewer stays below it and is visible only in the
separate RSS diagnostics report, because process RSS cannot separate so rare
an effect from garbage-collection noise. `history record --rss-diagnostics PATH`
and `history record-pair --rss-diagnostics PATH --baseline-rss-diagnostics PATH`
write `reconc.benchmark-rss-diagnostics/v2` with, per benchmark and sample,
every process peak in execution order and the median peak the sample keeps,
plus the gated peak and the highest process peak. `make benchmark-record` writes it to
`.build/benchmarks/rss-diagnostics.json`, and the `reconc-benchmarks` workflow
retains candidate and baseline reports with its evidence. The report changes
neither the result, baseline, and comparison formats nor the gate.
RSS comes only from these fixed-work processes; time and per-operation allocation
metrics remain from the timed pass. Every workload sample records
`peak_rss_iterations=64`, distinct from its timed `iterations`. The Go benchmark
runner also performs its standard warmup. RSS describes the full process lifetime, including setup
and platform-accounted child usage, rather than the outer Go driver, so one
benchmark's allocation is never charged to the others of its package; it is
not a per-operation or retained-cache measurement. The gate compares the
maximum of all per-sample peaks with the configured tolerance. A sample whose
median process exceeds it remains a regression; noise across samples requires
investigation rather than replacing that maximum with a median over samples. On Linux
a child's peak starts at its parent's high-water mark, so the measuring
process must stay small.
Unsupported platform RSS remains zero.
Compilation and sampling share bounded package deadlines; output is limited
to 16 MiB per stream, binary size is limited to 512 MiB for streamed hashing,
and private build directories are removed after recording. Binary identity never bypasses a
regression. Historical v4 Go-driver, v5 precompiled timed-process RSS, and v6
lowest-of-repetitions fixed-work RSS measurements remain readable and
comparable within their respective formats; mixed measurement formats are
rejected. Refresh requires an actual v7 measurement. The parser accepts
direct benchmark text and also reconstructs historical lines split across Go
JSON output events. Baseline and
comparison contracts require the same Go toolchain, OS, architecture, CPU
identity, sample count, and benchmark parameters; incompatible runs emit a
failed comparison report instead of passing. The baseline must reference a
clean source tree. Intentional checked-baseline refresh uses
`make benchmark-baseline` and requires `CONFIRM_BENCHMARK_BASELINE=1`.
The default checked reference is `scripts/benchmarks/baseline.json` in v7
format. Its source commit, environment, parameters, measurements, and tolerances
are recorded in the artifact. The v6 and v4 compatibility references are
`scripts/benchmarks/baseline-v6.json` and
`scripts/benchmarks/baseline-v4.json`; each supports same-format comparisons.
The tooling command `baseline-commit --baseline PATH` validates the complete
baseline and emits only its full immutable Git commit. The optional
`baseline --reference PATH --result PATH --output PATH --refresh` mode creates
a new runner-local v7 baseline from a clean v7 measurement of that exact commit and
the same parameters. It preserves every reference tolerance, rejects an existing
output, and never refreshes the checked baseline implicitly. A historical v4/v5/v6
reference can supply its source and tolerances for this actual remeasurement;
its old process measurements are never relabeled.

`make benchmark-profile` runs the same suite and, for the explicitly bounded
real-workload groups `hook-worker-end-to-end`, `runtime-lockfile-decode`,
`runtime-source-freshness`, and `session-evidence-workloads`, records one
profile pass per selected benchmark pattern under `.build/profiles/current/`.
Each pass retains CPU, heap, blocking, mutex, and execution-trace artifacts plus
the structured benchmark output. `manifest.json` binds every artifact to the
Go version, OS, architecture, CPU identity, source commit, dirty state, sample
parameters, benchmark group, pattern, byte count, and SHA-256. Profiling is
opt-in, requires an explicit group list, refuses a non-empty destination, and
uses local `go test` processes only; it never starts a production profiling
server. Override `BENCHMARK_PROFILE_GROUPS` or `BENCHMARK_PROFILE_DIR` when a
different bounded workload set is needed.

The `reconc-benchmarks` workflow runs this complete profile pipeline only on
manual dispatch, on the pinned `macos-15` runner; like every macOS workflow it
starts for no push, pull request or schedule. It resolves the checked baseline's exact source commit and checks it
out separately under the ignored build directory. The candidate's benchmark
tool's `record-pair` command measures both source trees in one process with the
same inherited environment. For each package it alternates baseline/candidate
order between samples, using the checked baseline's exact sample parameters;
each source retains its existing CPU sentinel and statistics. Both clean source
identities are rechecked after measurement. The workflow then compares against
a generated runner baseline with the unchanged checked tolerances. Source or
parameter drift fails before comparison; hardware and
toolchain compatibility remain mandatory between the two new measurements.
It keeps both results, both RSS diagnostics reports, the generated baseline,
comparison, and profile directory under `.build/benchmarks/`, so the manifest, CPU, heap, blocking, mutex, and trace
artifacts are uploaded together even when a benchmark step fails. The job has a
30-minute bound and treats profile failures as job failures.

Go PGO ([official contract](https://go.dev/doc/pgo)) consumes CPU pprof profiles. The checked profile artifacts are therefore
inputs for an experiment, not an implicit optimization switch: build controls
with `-pgo=off`, compare a candidate with an explicitly selected profile, and
retain binary-size and cold-start measurements before considering adoption.
Cross-compiled artifacts can prove build compatibility, but their performance
is unavailable until the matching GOOS/GOARCH runs on native hardware. After a
profile run, `make benchmark-pgo` uses the hook-worker CPU profile by default,
builds provenance-verified `-pgo=off` and profile-guided host binaries, and
writes a report with profile identity, binary sizes, and seven-sample cold-start
p50/p95 measurements under `.build/benchmarks/pgo/`. Cold-start `p95_ns` is the
nearest-rank 95th percentile: `ceil(0.95 * n) - 1` on the sorted samples,
bounded to the sample range, so seven samples select the maximum. The report
format is `reconc.benchmark-pgo/v2`. The report is evidence for review; it does
not change the normal build or release path.
`make benchmark-compare` publishes `--output` only after proving it is not the
same filesystem object as `--baseline` or `--result`, including relative,
cleaned, symlink, and hardlink aliases, in both recipe and non-recipe modes.

The benchmark workflow runs on the macOS runner only when the operator
dispatches it. It uploads raw samples and the comparison
report for 30 days even when comparison fails, so a regression or incompatible
environment remains attributable evidence rather than disappearing with the
job log.

Go 1.27 synthetic time is restricted to tests whose complete dependency graph
is in memory. The audit append gate tests use `testing/synctest` to prove
serialization, cancellation, cleanup, and recovery without wall-clock waits;
Git, subprocess, filesystem, and file-lock tests retain real time. The MCP
gateway refresh-worker shutdown regression queries the runtime
`goroutineleak` profile for its exact worker stack only. It neither requires a
globally empty profile nor treats unrelated test-process goroutines as product
leaks.

Custom-runtime host normalization uses Go 1.27's stable
`encoding/json/jsontext` decoder in two bounded streaming phases: one strict
whole-document validation pass and one route-pointer trie pass. The selector
walks shared pointer ancestors once, uses `SkipValue` for unselected subtrees,
and decodes a selected subtree into `json.Number`-preserving Go values only
after its raw byte span fits the retained-value budget. It never builds a
generic representation of the complete host object.

Make targets:

```bash
make build
make test-fast
make test
make release-check
make test-langchain
make fuzz
make vet
make lint
make coverage
make cover
make bench
make benchmark-record
make benchmark-profile
make benchmark-pgo
make benchmark-compare
make benchmark-baseline
make self-host
make publication-audit
make sbom
make notices
make release RELEASE_TAG=reconc-vX.Y.Z
```

`make coverage` runs both Go modules with atomic whole-module instrumentation
(`-coverpkg=./...`) and reports the measurements for review only. The profiles
are written to `coverage.out` and
`harness/template/coverage.out`. `make cover` records the same measurements and
also writes separate HTML reports beside those profiles. Coverage uses the same
bounded `TEST_PARALLELISM` setting as the test targets. Meaningful tests must
exercise changed behavior, while OS-specific files and process entry points
still require their matching platform jobs or integration boundaries.
Release trust permits factual numerical coverage measurements and historical
reports. It rejects explicit coverage requirements, threshold assignments, and
numeric comparison contracts; descriptive mentions alone do not define a gate.
Prose requirements are evaluated within their sentence or clause. Explicitly
negated requirements and reports after an integration gate remain descriptive;
an adjacent positive requirement, assignment, or comparison still fails the check.
The coverage-policy scan uses the publication auditor's portable Go classifier,
including for ignored project text and non-UTF-8 cache files. A detected policy
returns status 1; a scan/read failure returns status 2 with its own diagnostic.
Release trust builds that auditor once for the controls and full-tree scan;
it does not retry failed classification or suppress traversal errors.

Development has no assigned product release version. `make build` resolves
`dev+<commit>` and appends `-dirty` for tracked or untracked changes. Direct
`go build` uses embedded VCS metadata when available; `go run` or source without
VCS metadata reports `dev`. No build discovers a release version from tags
automatically. Only the maintainer's explicit instruction selects a commit and
release tag. `RELEASE_TAG=reconc-vX.Y.Z` must name an existing stable tag whose
commit equals clean HEAD; the build derives its version from that tag.

`make release` requires that explicit tag and cross-compiles five binaries into `dist/`, copies the native
POSIX and Windows installers, generates three flat shell-completion artifacts,
generates a man page, copies all 40 independently versioned schemas from the
typed registry under unique current or legacy release names, and generates
deterministic SPDX 2.3 and CycloneDX
1.6 SBOMs, copies the project license, generates deterministic exact
third-party notices from the binary dependency graph for all five release
targets,
generates a strict `release-manifest.json`, and writes `dist/SHA256SUMS`. The
five targets build concurrently; any build, license, SBOM, manifest, or
checksum failure stops the target before a later step.

Each copied artifact has one owner. `internal/schema` owns schema source paths,
release names, immutable schema identities, and digests; `scripts/release/copied-assets.tsv`
owns the four non-schema source copies. The build and verifier consume both
inventories directly. Generated surfaces and target-derived binary names are
owned once by `scripts/release/generated-assets.sh`; the Makefile generates
from that executable inventory and the verifier lists from it.

Changed schema identities use `urn:reconc:schema:<artifact>:v<schema>:sha256:<digest>`.
The digest hashes the exact JSON bytes after replacing exact JSON string
occurrences of the root `$id` with an empty string, including a self-identifying
`$schema` constant. All other bytes and dependency references remain bound.
The registry additionally binds the complete file SHA-256. These identities
remain independent of release numbers and are resolved entirely offline.
The release publication verifier locates their bytes under the explicitly
selected tag and compares them with local registered bytes; historical schema
URLs retain their original publication locations and compatibility meaning.
Schema ownership is per artifact: every registered contract version binds its
exact local bytes, digest, release asset, immutable URL, enterprise path, and
compatibility aliases. The registry builds its ordered contract storage once,
indexes artifact, version, identity, enterprise-path, and format lookups
directly, and returns detached snapshots to callers. New output emits only the
current registered identity. Early schema URLs whose published location does
not hold the registered bytes are accepted only as input aliases and are never
emitted. The local publication contract verifies the current bytes, digest,
`$id`, and registry mapping; the online HTTP publication verifier runs in the
tag-bound release workflow against the exact protected tag and published
assets.

Installer tests use synthetic versions only in disposable fixture binaries and
repositories. An explicitly requested Windows smoke job builds and smokes the
actual development binary within a two-minute job limit.

The advanced harness pack embedded in the binary belongs to the same source
build. Its manifest, inventory, sizes, and hashes are verified independently of
the build's product-version label; integration gates establish bundled
compatibility. External pack loading continues to enforce its declared product
range. Historical range metadata in the bundled archive remains unchanged.

The release verifier requires exactly those fifty-seven checksummed artifacts,
rejects missing, extra, duplicate, unsafe, mutable, or corrupted entries, and
never accepts an empty manifest. It independently verifies every manifest
asset and digest, then regenerates Bash, Zsh, Fish, and the versioned man page
from the current canonical command metadata and byte-compares every released
schema, installer, and harness pack with its canonical source. Even freshly
checksummed artifacts whose bytes are stale or noncanonical fail. `dist/` is
ignored and should not be committed.

Every host and release build embeds a deterministic version, target, and
production-source digest. The build verifies that marker directly from the
finished binary bytes without executing the artifact. Timestamps, test-only
files, and physical checkout paths do not affect the digest; target-selected
production Go files, embedded assets, `go.mod`, and `go.sum` do. Embedded asset
discovery mirrors the active Go toolchain: explicit wildcard or file matches
include hidden matches, directory recursion excludes hidden names unless the
pattern uses `all:`, and only the matched bytes enter the digest.

The stdlib-only SBOM generator inventories both repository Go modules with
`go list -m -json all`, resolves their selected dependency graph, and records
the Go toolchain, release version, full commit ID, and commit timestamp. SPDX
exposes the commit in its document namespace; CycloneDX exposes it as the root
component property `reconc:source-commit`. A module replaced by an
in-repository copy keeps its upstream path and version without the upstream
hash and is declared modified: SPDX as the package comment `Modified copy in
DIR`, CycloneDX as the component property `reconc:modified-copy`. Fixed inputs
produce byte-identical documents. Verification regenerates both files from the tagged source and
rejects missing, malformed, stale-version, or otherwise non-identical output
before checksums and provenance are accepted.

The release notice generator unions the exact package dependency graphs of all
five `CGO_ENABLED=0` release targets, rejects every module replacement except
an unversioned `./` directory that resolves inside the repository, names such a
copy `PATH@VERSION (modified copy in DIR)`, rejects missing or symlinked root
license files, includes the Go toolchain license and patent
notice, and preserves each source text with its SHA-256 digest. Verification
regenerates `THIRD_PARTY_NOTICES.txt` from the tagged source and byte-compares
it before checksums and provenance are accepted.

`install.sh [--version VERSION] [--allow-downgrade] [--no-skill]` supports
macOS and Linux. `install.ps1 [-Version VERSION] [-AllowDowngrade] [-NoSkill]`
supports Windows x64. Omitting the version resolves the latest stable GitHub
release and rejects drafts and prereleases; an exact version uses only its
immutable tag. Exact downgrades fail unless the caller explicitly opts in, and
`reconc update` refuses a downgrade below reconc-v0.10.0, the first release
that reads the format 2 installation receipt the update leaves behind.
`reconc init` and `bootstrap apply` keep an intact receipt-owned CLI that PATH
resolves even when it is a different build than the running one, and they keep a
callable CLI whose receipt they cannot see, for example because `RECONC_HOME`
points elsewhere. They install the running build only when no `reconc` exists,
never replace another build that PATH does not resolve, and never rewrite a
damaged direct release install: they stop and name the command that changes it.
A build that a shell already finds in another directory, for example after `go install`,
gets no second copy. They name what they installed or kept, because hooks use that build. A custom
release base requires an exact version and cannot be mixed with latest
release discovery. POSIX defaults to `~/.local/bin`; Windows defaults to the
user-writable `%LOCALAPPDATA%\Programs\Reconc\bin`. Both report the exact PATH
remediation when bare `reconc` does not resolve to the installed binary instead
of elevating or silently editing shell configuration. Both installers
download the exact platform binary and published `SHA256SUMS` over HTTPS,
bound metadata to 2 MiB and binaries to 256 MiB (`install.ps1` accepts a
missing or numeric `Content-Length` header), require exactly one matching
hexadecimal SHA-256 entry, verify the payload
before executing it, and delegate binary and portable skill publication to the
candidate's `install-cli` transaction. Candidate download, local source installation,
private backup, atomic publication, checksum verification, and rollback use
bounded files and fixed 128 KiB buffers; the transaction never retains complete
old and new binaries as byte slices. Candidate and backup files are private,
identity-checked, synced, and removed on every resolved path. A failed restore
retains the only verified backup and reports its exact recovery path. The
same locked transaction installs the embedded five-file portable skill in
`~/.agents/skills/reconc` by default and writes a private, checksum-bound ownership receipt at
`$RECONC_HOME/install/receipt.json`. The installation is complete also where PATH does not
name the install directory yet, as on a new Mac: it succeeds and prints the one line for the
shell profile. If another `reconc` comes first on PATH, the installation would not be
used. Then it publishes the verified binary without claiming ownership, exits non-zero, and
names the directory to move. A binary that a receipt already owns is not replaced from such
an invocation: the install stops before publishing, so the binary and receipt
stay consistent until PATH resolves the target. Failures before candidate execution leave the previous valid
binary and receipt untouched. Every non-zero `install-cli` result fails the
outer installer too; the error distinguishes a retained or restored target from
matching candidate bytes already published as an exact recoverable partial
state. Windows arm64 remains
unsupported until the release matrix ships a matching native asset.

Owned uninstall snapshots the receipt and binary as one locked transaction,
revalidates both identities and bytes immediately before each pathname removal,
and refuses replacement or symlink substitutions. If receipt validation fails
after the binary removal, rollback restores the verified binary only when the
path is still absent, so a replacement is never overwritten.
`reconc uninstall` preserves an installed skill by default, leaving its files
in place without installation-receipt ownership. `--remove-skill` removes it
only when every file still matches the owned receipt; a modified or foreign
directory blocks the removal before the binary is removed. The skill is held
in a same-filesystem backup until binary and receipt removal commit, and an
in-process failure restores it with the binary. A later install takes a retained skill
with the same files over again. It leaves any other directory of that name unchanged, also
one that the user modified, and from then on that one is theirs. It
installs the command, and says how to replace the skill.

An installation or update that is killed is finished by `reconc install-cli`, or by the update
itself, whatever it had published. The next complete one removes the temporary files that are
left beside the binary, the skill, and the receipt.

The platform contract is one matrix:

| Platform | Direct installer | Architectures | Ownership |
| --- | --- | --- | --- |
| macOS | `install.sh` | amd64, arm64 | `direct` |
| Linux | `install.sh` | amd64, arm64 | `direct` |
| Windows | `install.ps1` | amd64 only | `direct` |

Direct installers own the verified binary and, unless opted out, the skill
through the receipt. An existing foreign or modified skill directory is
preserved, and the binary is installed without the skill. Releases include the skill archive and
manifest as independently verified assets; downloading either asset or a raw
binary does not install the skill. No path silently edits a shell profile or
global environment.

Public bootstrap commands fetch `install.sh` or `install.ps1` from an
immutable release tag (`reconc-vX.Y.Z`), never from mutable `main`, and
install that release's checksummed binary.

The first install trusts GitHub over HTTPS: the installers check the download
against `SHA256SUMS` of the same release, and they need no account and no GitHub
CLI. Every later `reconc update` also verifies the release signature. A release
carries `reconc-X.Y.Z.sig`, an Ed25519 signature of its tag and of the SHA-256 of
every other asset. The public key is part of the binary, so an update accepts only
what the maintainer signed, even if somebody replaces the files of a release
together with their checksums. A release without a signature can be installed with
its install script, but `reconc update` refuses it.

## Transactional Bootstrap

New repositories use canonical non-interactive init:

```bash
reconc init . --profile governed --hook codex --json
```

Init installs the running build if no `reconc` is callable, inspects, selects,
plans, applies, records, and verifies through `internal/bootstrap`. A fresh
repository defaults to `minimal`; one valid recorded transaction reuses its
selection. The committed receipt `.reconc/install.lock.json` records a setup for
everybody: in a fresh clone or linked worktree, after an upgrade of Reconc, and after
somebody deleted a part of it, init completes the setup through the repository sync engine. It
creates the missing parts and replaces only bytes the receipt proves to be
Reconc's own. If a file was changed by hand, init changes nothing and names
`reconc repo sync plan`. An older Reconc than the recorded one refuses and asks for
`reconc update`. A clone of the same version stays equal to its origin.

A later init with options adds to the setup and extends its receipt: `--hook` connects one
more agent, `--profile governed` adds the TASK files. An uninstalled hook stays away until
it is named again, and a document that the user deleted is not brought back. The
policy belongs to the user. `--tests` adds its rule to a policy without a test rule and leaves
every other line. A pack or a TASK section that the policy
lacks is named with the exact lines to add, and init does not write them. If the setup cannot be
finished, every changed file gets its former content back, because hooks without the
files they call would block the agent.

A directory with a Reconc policy or lockfile but no receipt requires
an explicit profile and receives no repository write, and a damaged receipt is refused with
the command that restores it. The home directory is refused as well, because agents read
the settings and instructions there in every project. A host whose settings here are the
user's own ones, as behind a link into a dotfiles repository, is left out and named.
Settings that are no valid JSON are named with the line. Ordinary files are no such state: init appends its marked block to an
existing `AGENTS.md`, `.gitignore`, or `.codex/config.toml` and merges its
entries into existing JSON hook settings exactly as `hook install` does, so
every existing setting, hook, and file mode stays. It names the changed files.
Git hooks of another tool, found through `core.hooksPath` or an existing
`pre-commit`, stay unchanged; init installs the other hooks and names the
line with `reconc ci . --staged` to add there, for Husky in `.husky/pre-commit`. The line
does nothing for somebody who has no Reconc, and once it is there, init and
`hook status` say so instead. A
linked worktree uses the Git hooks of its repository. When one root entry document
(`AGENTS.md`, `CLAUDE.md`, `start.md`) is a symlink to another one, the content
is read once at its target; any other link is refused before a write. Every
other difference is drift: hash-addressed candidates are written and no
existing file changes. Human and stable JSON output derive
from one typed result and end in one next action.

The transparent lower-level interface remains
`bootstrap inspect|profiles|plan|apply|verify|remove`. Inspection is read-only
and reports stack evidence, package managers,
repository markers, same-directory package-manager ambiguity, and detected or
installed platform truth. Planning is read-only unless an explicit output path
is supplied. The `minimal` profile owns policy, a managed AI-orientation block,
and runtime ignores. The `governed` profile adds the TASK control plane,
documentation, `start.md`, and the stable repo-local hook wrapper. Both use
`default` and `agent` as profile defaults. Stack and platform detection produce
suggestions only; packs and hooks remain explicit.

Repository bootstrap intentionally excludes user-global integrations. Kimi
Code owns hooks only in `$KIMI_CODE_HOME/config.toml` (default
`~/.kimi-code/config.toml`), so it is never auto-detected, selected by
`--hook all`, written by `init`, or included in repository scaffold sync. Its
separate opt-in lifecycle is `reconc hook install kimi-code` and
`reconc hook uninstall kimi-code`, both without a repository argument.

The `advanced` profile adds the complete embedded public harness pack under
`tools/reconc/harness/template/`. Its strict
`reconc.harness-pack/v1` manifest records product compatibility, capabilities,
canonical paths, modes, sizes, SHA-256 identities, ownership, total bytes, and
one pack digest. The same deterministic
`reconc-harness-pack-advanced-1.0.0.zip` is embedded in every platform binary
and shipped in the checksummed, provenance-attested release inventory.
Bootstrap plans and private install receipts bind `advanced@1.0.0` plus its
digest. Its scaffolded policy declares `cache_inputs` for every workflow gate
whose audit reads a narrow input set, and deliberately declares nothing for the
gates that walk a broad surface, select input paths dynamically, or shell out:
a partial declaration there would
re-enable Stop report reuse across state the gate actually inspects, so those
gates run whenever a write reaches them. The portable audit's separate result
cache derives stack-configured build and durable-store paths from the same
normalized helpers as the audits, verifies its input fingerprint again after
evaluation, and refuses to publish a pass if those inputs move concurrently.
Configured path expansion replaces only the exact `{project}` token, while
generated-reference execution uses the same flat-root or `codebase/` layout
resolver as other stack paths. Architecture imports are mapped only at complete
configured project path boundaries, and added-line Go comment checks distinguish
real line comments from `//` inside interpreted strings, raw strings, and rune
literals.
Loading rejects unknown fields, incompatible versions, traversal,
absolute or duplicate paths, links, unsupported modes, oversized input,
unmanifested files, and checksum or digest drift. Daily init performs no
network request and requires no standalone source checkout. Product compatibility
uses full Semantic Versioning precedence: prereleases sort before their stable
release, inclusive minimums and exclusive maximums use that ordering, and build
metadata is accepted but ignored for precedence.

A release installer establishes the stable user CLI. A portable source build
or copied toolkit establishes the same contract without a download:

```bash
go build -o .build/bin/reconc ./cmd/reconc
.build/bin/reconc install-cli
reconc --version
```

`install-cli` defaults to `$RECONC_INSTALL_DIR`, then `~/.local/bin` on POSIX
or `%LOCALAPPDATA%\Programs\Reconc\bin` on Windows. It installs the embedded
skill in `~/.agents/skills/reconc` unless `--no-skill` is passed. `--skill-dir
PATH` selects an explicit directory ending in `reconc`; `--skill-only` installs
it for an already owned, current binary without replacing that binary.

Claude Code reads only its own skill directory. When its configuration
directory exists (`$CLAUDE_CONFIG_DIR`, else `~/.claude`), installing the skill
in the default directory also creates the link `skills/reconc` there, which
leads to `~/.agents/skills/reconc` and follows every update. `reconc update`
adds a missing link as well, so installing Claude Code later needs no extra
step. An existing entry of that name is never replaced, `--no-skill` and
`--skill-dir` with another directory create no link, and a link that cannot be
created is reported without failing the installation. `reconc uninstall
--remove-skill` removes only the link that Reconc created.

`install-cli` atomically installs the exact running executable, rejects a symlink target, verifies its checksum and
executable mode, and verifies the executable resolved by bare `reconc`. It
hashes the installed target once and reuses that digest only while an opened,
metadata-stable PATH candidate proves the same filesystem identity. It never
edits a shell profile or the parent process environment. A directory that PATH does not name
yet is an open step that it prints; another `reconc` in front of it is an error with the exact durable PATH
remediation. Without a named owner the same bytes keep the one they have, a released
binary belongs to its release, and every other build to its source.

Global installation state is separate from repository bootstrap state.
`$RECONC_HOME/install/receipt.json` is a strict-decoding, bounded 64 KiB
non-symlink regular file, self-digested, written with private permissions, and serialized by
`$RECONC_HOME/install/receipt.lock`. It records `direct` or `source`
ownership, channel, exact version, artifact checksum, canonical
binary identity, build target, source digest, provenance state, and canonical
UTC installation time. Format 2 optionally records the skill directory,
manifest digest, and sorted file sizes and SHA-256 digests. Format 1 binary-only
receipts remain readable; they do not prove skill ownership. Native installers and explicit source `install-cli`
calls publish it only after checksum, executable, and version pass and no other `reconc`
hides the binary. `install-cli` cannot claim an unsupported ownership type.
Release and installer verification harnesses always bind `RECONC_HOME` and
`HOME` to isolated temporary roots; running repository tests cannot publish or
repair the operator's real installation receipt.
The lock inode is persistent once created: update, install, uninstall, and an
existing-state global diagnosis all coordinate through that same identity.
State purge validates the complete recognized inventory but deliberately
retains the private lock and its directory, preventing a concurrent process
from locking a replacement inode. Diagnosis opens an existing lock without
creating, repairing, chmodding, or rewriting state; a machine with no
installation state remains untouched. If the lock appears during an initially
unlocked read, Reconc acquires it only to revalidate the observed receipt
generation; the diagnostic operation itself executes exactly once.

Private state directories and locks are created through the shared
`internal/privatefs` boundary. It rejects symlink, irregular, wrong-owner, and
unexpected hard-link objects. Unix applies and validates private modes through
opened descriptors. Windows first binds a no-follow descriptor and obtains a
security handle with `READ_CONTROL|WRITE_DAC|WRITE_OWNER`: `ReOpenFile` is used when the
source supports it, while Go `os.Root` handles use a no-follow path reopen whose
volume/file identity is compared with the bound descriptor before mutation.
Owner and protected current-user-only DACL are applied through
`SetSecurityInfo`, then validated through the opened handle and revalidated
against path identity before returning. No private-state ACL mutation calls a
path-based security API; a fallback path is only used to obtain a handle and is
identity-checked before mutation. Create-capable lock opens are
rooted at the validated parent and split absence from existence: exclusive creation
cannot follow a dangling link, and an existing-path race is reopened only after
regular-file, identity, security, and single-link checks. Parent replacement
cannot redirect creation, and a rejected newly created identity is removed
through the still-open parent. Legacy private directories may be repaired only
at their intended boundary. Repository-sync reports
append bounded best-effort retention warnings after their primary `next_action`
command without changing the published schema shape.
Binary update and rollback temporaries reuse the file-only form of this
boundary in the executable directory: the temporary identity becomes private
without changing the directory's public traversal contract.
Repository-local storage has a separate mixed-access contract. A newly created
`.reconc` root uses exact `0755` on Unix regardless of umask; its `locks` child
inherits the root access class, so the default remains `0755` while an existing
group-managed root produces a group-managed lock directory and lock files.
Windows leaves their inherited repository ACL intact. Existing roots,
including `0700` single-owner and group-managed shared-repository directories,
are identity-validated but never widened, narrowed, re-owned, or assigned a
replacement ACL. Bootstrap receipts, generated policy, runtime manifests, and
coordination locks live at that boundary. Sensitive
run state is isolated under private `.reconc/run`; audit evidence stays at its
stable direct-child paths but each file receives the private file contract
before atomic publication. A shared checkout can therefore retain its
administrator-selected root ACL without making session identifiers,
transaction backups, or runtime state public. An existing non-private `run`
directory is rejected with its contents untouched; the operator must inspect
ownership and data before any explicit migration.
The portable legacy pruner canonicalizes the existing repository filesystem
identity before deriving both the runtime-compatible project key and the
repo-local JSONL path, so symlink and on-disk case aliases cannot split cleanup
across different identities.

`reconc doctor --global [--json] [--output PATH]` is the read-only authority
for that state. It independently inspects the running executable, bare PATH
resolution, canonical target, additional PATH candidates, receipt checksum,
and embedded build provenance. Candidates are collected in the order a shell
resolves them, directory by directory, and on Windows across every name
PATHEXT makes executable, so a `reconc.bat` or `reconc.cmd` ahead of the
installed `reconc.exe` is reported as a shadow instead of being missed.
Unreadable or broken candidates are retained as warnings while later usable
candidates remain visible where platform command resolution would continue.
Target and resolved-binary checksum failures are explicit structured failures,
never aliases for `current=false`. It reports `healthy`,
`unowned`, `stale`, `shadowed`, `ambiguous`, or `invalid` plus exactly one
ownership-aware remediation. Every failed check is reflected in that status
and exit code: a receipt-owned skill that is modified or removed makes an
otherwise healthy installation `stale` with the targeted
`reconc install-cli --skill-only` repair, while a skill that was never
installed remains a warning. Lifecycle commands gate on the binary
installation alone. Malformed receipts, checksum drift, conflicting
owners, and ambiguous legacy installations fail closed. The JSON contracts are
`schemas/v1/installation-receipt.schema.json` and
`schemas/v1/global-diagnostic.schema.json`. Update check, update apply, and
uninstall results use `schemas/v2/global-lifecycle.schema.json`; the v1
lifecycle schema remains available for previously emitted reports. Release
discovery is bound by `schemas/v1/release-manifest.schema.json`. These schemas ship in the
checksummed release inventory.

The `existing` profile is the mature-repository wiring path. It requires an
already fresh compiled policy lockfile, rejects pack selection, and owns only
explicitly selected hooks, the repo-local wrapper, and an optional stable
binary. It never owns `.reconc.yml`, agent instructions, docs, TASK files, or
ignore policy. This lets an agent install or refresh universal wiring without
forcing the governed scaffold over a repository's existing control plane.

Plans are deterministic JSON with a format version, product version, canonical
repository root, normalized selections, sorted actions, hashes, modes,
conflicts, compilation state, blocking issues, and a plan digest. Plan output
is create-only. A new plan is payload-synced, published through the shared
no-clobber atomic-file boundary, and commits both target creation and temporary
removal to the exact parent directory on supported Unix filesystems. Every
newly created parent component commits its entry before publication descends
into it. Windows retains payload sync and create-only publication without
claiming an unsupported directory flush through a read-only `os.Root`. An
existing byte-identical plan is unchanged. Explicit
`--replace-output` replaces only a strictly valid Reconc plan for the same
canonical repository and refuses arbitrary or cross-repository files.
Atomic-file publication returns a typed outcome: `PublicationNotPublished`,
`PublicationPublishedUncertain`, or `PublicationDurablyPublished`. A
post-publication validation, temporary cleanup, parent synchronization, or
descriptor-close failure therefore never masquerades as `changed=false`; private
state writers carry the same outcome through their validation boundary.
Repository detection accepts either a real `.git` directory or a bounded,
strict `gitdir:` metadata file whose resolved target is a real directory, as
used by linked worktrees. Missing metadata means non-Git; symlinked, malformed,
or non-directory metadata fails closed. Bootstrap and repository sync use this
single identity contract.

Apply publishes only absent targets. Exact artifacts remain unchanged. A
different file, directory, symlink, or special target produces a
hash-addressed `.reconc-candidate-*` artifact and no normal target is installed.
A mutating compatibility or transactional bootstrap first atomically installs
the exact running build as the stable user CLI, proves that bare `reconc`
resolves to it, and otherwise fails before any repository write. A stale plan
fails before publication. New files are staged beside the target,
synced, checksum-verified, and published without replacement. On supported
Unix filesystems, publication syncs the bound parent after stage creation,
target hard-link or exclusive-copy creation, stage removal, rollback removal,
and each nested parent-directory creation. These barriers follow the
corresponding payload or directory-entry mutation. Windows syncs every payload
and preserves the rooted create-only boundary without reporting a directory
fsync that Win32 does not support through the read-only root handle. Publication
opens and verifies one repository `os.Root` for each transactional artifact,
traverses every parent through nested rooted handles, and retains the final
parent handle through mode setting, checksum verification, and transaction
ownership capture. Rollback reuses those bound handles plus the exact created
directory identities, revalidates both before rooted removal, and remains bound
to the original repository if an ancestor path is replaced. Hard-link publication
and the exclusive-copy fallback share the same descriptor and cleanup
contract. A retry under the same repository transaction lock recovers only the
exact reserved stage for the same plan and target when its regular-file
identity and complete content digest match. If that stage proves an already
published exact target, the retry adopts its open identity and completes the
transaction. Changed, foreign, similarly named, linked, or otherwise ambiguous
residue is preserved with manual recovery guidance. On failure, rollback
removes only transaction-owned files whose
file identity and checksum still match, plus transaction-created directories
that are still empty.
The per-repository bootstrap transaction lock is created and opened through
the private filesystem boundary; its parent directories and single-link lock
file must retain the current user's ownership, private mode/ACL, and opened
identity before `TryLock` is attempted.
Verification is read-only and checks artifacts, lockfile freshness, selected
hooks, governed TASK state, selected binary resolution, and the exact running
user CLI on PATH.

Successful apply records the exact durable plan, writes a private rollback
receipt, and publishes the deterministic, committable
`.reconc/install.lock.json` portable ownership receipt. The portable receipt
binds the product, policy and harness packs, hooks, policy sources, exact
managed files and blocks, generated artifacts, explicit user-owned paths,
applied plan, generation, and its own digest without a physical checkout path.
Apply reports
created/preserved/drifted/skipped and installed/configured/live counts, and
prints exactly one next command. A stale saved plan prints the exact
selection-preserving replan command with `--replace-output`.
Canonical init JSON uses four exact statuses. `complete` means the installed
artifacts passed the post-apply verification. `refused` means init stopped
before a repository mutation, including when a recorded plan is unreadable,
malformed, tampered, root-mismatched, receipt-invalid, or ambiguous.
`drift` means review is required because candidates remain, verification found
a mutation after apply, or rollback was incomplete. `rolled_back` is reserved
for an apply failure whose transaction-owned changes were verified as removed.
Init never treats an invalid recorded-plan candidate as absence and never
creates parallel onboarding state beside it.
The private receipt directory retains the current bootstrap plan/receipt pair
plus the two newest independently validated historical pairs. Cleanup removes
only strict, digest-bound, non-symlink Reconc pairs and preserves foreign,
malformed, partial, current, and linked entries. Pair deletion validates both
files at the mutation boundary and rolls back the first removal when the
second fails; any skipped or partially recoverable pair is surfaced in the
apply summary warnings. A legacy harness receipt is
importable only when its recorded pack digest matches an authenticated embedded
pack; Reconc never invents compatibility bounds for an unknown digest.

Binary installation has no network path. `--install-binary` uses the running
executable; `--binary PATH --checksum SHA256` accepts an explicit local artifact
and optional `--platform OS/ARCH`. Installed artifacts use the stable
`reconc-<os>-<arch>[.exe]` name. Resolution prefers the stable name, permits
exactly one compatible versioned fallback per searched directory, and fails on
ambiguity before trying development binaries or PATH.

`reconc bootstrap remove [repo]` treats the portable receipt as the
maximum ownership authority, so it works in every clone; `--plan PATH` names one recorded
plan instead. It removes exact owned files and generated
artifacts, strips exact marker-owned blocks while preserving every outside
byte, and never deletes user-owned policy, docs, TASKs, or unrelated files
merely because an older private receipt once created them. When removing the repository setup,
Reconc removes a generated `.gitignore`, `AGENTS.md`, `docs/documentation.md` or
`.codex/config.toml` only if a valid local plan and receipt prove creation and nothing outside of the
block differs from what the setup wrote. The plan of the first setup stays through an upgrade, so
the proof does too. Without it, as in a clone, the file stays.
Setups by release 0.14.0 and earlier put a blank line before the block and, in the Codex
configuration, an empty `[features]` table. The removal takes both back if the local plan or the receipt names such a
release. It leaves a table that holds anything else. A document without a final newline receives the
block at the top. Ignore rules stay last so they take effect. When Reconc adds a missing
line ending to `.gitignore`, it records the hash of the preceding bytes in the block
and takes the separator back only when those bytes still match. A generated Codex
configuration carries its own creation marker so an existing empty file survives.
Cleanup of interrupted setup files checks the target name and preserves staged files.
The removal report names local records, such as the
audit log, that stay in `.reconc`. Drift blocks the
normal mutation set and emits hash-addressed review candidates. The private
receipt alone can remove only its own exact lifecycle records. Settings of an agent
that also hold other entries stay, without the entries of Reconc, and hooks that
were installed after the setup go as well: left behind, they would call the
removed wrapper. This includes the entry in `.codex/config.toml`, a settings file that holds exactly what
`reconc hook install` writes and that the receipt does not list as the user's, and the wrapper once no
hook calls it. A changed wrapper stays. The Git hook goes in the same way, also from a linked worktree, and a
hook that it had replaced comes back. One that somebody changed stays, and the output names
the command that removes it. Every removal target
retains its validated file identity and bytes through an immediate
pre-removal recheck; replacement, symlink, type, or content drift fails closed
and multi-target rollback preserves the replacement.
`reconc hook uninstall KIND .` removes one separately selected platform with
the same ownership discipline. The hook wrapper goes with the last hook that calls it.

Repository upgrade is a separate explicit transaction:

```bash
reconc repo sync plan . --output /tmp/reconc-sync.json
reconc repo sync apply --plan /tmp/reconc-sync.json --digest <plan-digest>
reconc repo sync verify .
```

Planning reads the portable receipt, current owned bytes, managed blocks,
generated policy lock, optional Git snapshot, and immutable packs embedded in
the running binary. It publishes no repository, Git object-database, or
persistent Reconc state unless `--output` is supplied. Ambient `GIT_*`
variables are removed, repository
hooks and filesystem monitors are overridden, optional locks are forbidden,
and `git write-tree` uses a private copy of the index and a private temporary object database with the
repository object database as a read-only alternate. Repository-local identity
config remains available. Two matching snapshots are required. The plan
reports current and target policy/harness pack identities and classifies every path as `unchanged`,
`replace-owned`, `update-managed-block`, `create-owned`, `user-drift`,
`orphaned-legacy`, `incompatible`, or `manual-review`, and performs no
repository write unless `--output` is supplied. A settings file of an agent that
also holds entries of the user is no drift: sync renews the entries of Reconc in
it and records the file as owned by the user. Neither is a file that already has the
content of this build, for example after `reconc hook install --outdated .`: it is
`unchanged`, and the receipt records it. CRLF line endings of a checkout count for nothing,
except in the hook wrapper, which `tools/reconc/bin/.gitattributes` keeps with LF because
`sh` does not run it otherwise. `reconc status` calls such a wrapper broken, and
`reconc init` writes it again.

Every product, hook-inspection, harness-build, and publication-audit Git
subprocess uses the shared Git execution boundary. It reads the configuration of
the user as their own Git does, because that decides which files are ignored,
how content is converted, and which directories are trusted. Only a question
about the configuration itself, such as an alias, sees the repository alone. Context cancellation kills
the Unix process group or the Windows child immediately. When a Git child has
ended while another process still holds its output, Reconc waits for the end of
that output for at most two seconds and then closes its pipes, so a descendant
cannot hold it indefinitely. A process that starts at the same moment holds the
output for a while on a busy machine, which is no failure. Policy scripts and
hook verification use the same bound.

Apply requires the exact saved digest, re-plans under the shared repository
transaction lock, refuses any stale or review state, mutates only the three
safe owned states, and advances the receipt once. Receipt-owned generated
policy is compiled from current registered sources in memory, so a missing or
historical lock can be rebuilt without a circular dependency on the old file.
Registered migrations remain explanatory evidence only when their exact output
equals the newly compiled target.
An unchanged receipt-owned binary retains its exact `binary@version`
component, checksum, mode, and file ownership when the receipt advances; sync
does not silently erase the approved binary provenance.

Before the first target write, apply publishes the bounded strict
`.reconc/repository-sync-transaction.json` journal with plan/product identity,
before-image bytes and modes, after hashes and modes, created-path state,
created parent paths, and a self-digest. All files and the receipt must pass
complete pack, binary, policy, hook, and ownership verification before the
journal is removed. Journal cleanup revalidates the exact file identity,
rejects disappearance or replacement, checks for resurrection, and commits the
deletion through the bound parent before reporting completion. Normal failures
restore only exact transaction after-images. An interrupted process leaves the
journal and blocks init, direct bootstrap apply, sync plan/apply/resolve/verify,
and removal until:

```bash
reconc repo sync recover .
```

Successful sync retains the same bounded bootstrap receipt history as apply.
Historical pair cleanup is best effort: both files are validated at the
mutation boundary, a first deletion is rolled back when the second fails, and
the JSON report appends any skipped or partially recoverable pair as warning
lines after its primary `next_action` command.

Recovery returns `clean`, `finalized`, `rolled-back`, or `refused`. A complete
after-image is verified and finalized; an exact before-image or before/after
mixture is rolled back. A path with an external edit, unexpected type, digest,
or mode is never overwritten and leaves the journal intact. Empty
transaction-created parent directories are preserved because their identity
cannot be proven after a crash.

`repo sync verify` accepts a policy lockfile that `reconc refresh` wrote after a change of
the rules, and names the next command for everything that is not as recorded.

Every non-mutable action has a digest-bound resolution, one file at a time. It is verified
for the receipt and that file, and the others keep theirs:

```bash
reconc repo sync resolve --plan PATH --digest SHA256 --path RELATIVE --strategy keep-current
reconc repo sync resolve --plan PATH --digest SHA256 --path RELATIVE --strategy use-target
reconc repo sync resolve --plan PATH --digest SHA256 --path RELATIVE \
  --strategy use-binary --binary FILE --checksum SHA256 --platform OS/ARCH
```

`keep-current` preserves the bytes and releases the matching file, hook, or
harness component to user ownership. It cannot retain an invalid generated
policy lock. `use-target` adopts the exact in-memory target already bound by the
plan. `use-binary` is restricted to a receipt-owned cross-platform binary and
requires one bounded regular local artifact whose checksum and stable platform
name match. Same-platform binaries advance from the exact running executable.
A successful resolution does not pretend the full upgrade finished; it returns
one fresh-plan command. A valid single v0.8.x private plan and receipt can be
imported as bounded migration evidence but cannot grant ownership beyond the
portable receipt. Core synchronization performs no network request.

The detailed AI tutorial and project-specific advanced harness path remain in
the immutable, receipt-owned `tools/reconc/harness/template/BOOTSTRAP.md`
after advanced init. A full rollout copies that source to the project-specific
harness path and leaves the source intact for receipt verification and future
sync.

## CLI Product Contract

The CLI product lifecycle contract is
[RECONC-0007](rfcs/RECONC-0007-cli-product-lifecycle.md). It defines one
ownership-aware global CLI, `init` as the canonical transactional onboarding
entrypoint, durable installation and repository ownership, stable/exact
release selection, an embedded advanced public harness pack, explicit binary
update and uninstall, and digest-bound repository synchronization.

RECONC-0007 is frozen. Ownership-aware installation, global diagnostics,
update, uninstall, strict release manifests, canonical init, embedded harness
packs, digest-bound repository synchronization, portable ownership receipts,
cross-platform hardening, and release gates implement one published contract.

The contract keeps two boundaries explicit:

- direct binary update and repository sync are separate transactions;
- repository mutation is plan-, receipt-, precondition-, and digest-bound, and
  never silently rewrites user-owned policy or documentation.

## Daily Workflow

Onboard a target repository once:

```bash
reconc --version
reconc init .
```

Then use the canonical daily loop:

```bash
reconc session-briefing . --json
reconc check .
reconc check . --format sarif --output reconc.sarif
reconc next .
reconc done .
```

TASK completion is bounded by explicit acceptance, required verification, and
review of the changed surface. Continue only for unresolved acceptance defects,
failed required gates, or necessary in-scope fixes. Record unrelated
improvements as visible proposals or queued TASKs; failed gates require real
fixes, and an explicit user stop pauses the TASK without certifying it.

`session-briefing --json` is the bounded machine handshake for session entry
and reentry. Its versioned compact contract combines current TASK/Sub-Task,
policy delta, exact task paths and evidence identifiers with separate bounded
display fields, exact remediation, and durable repository-run
state without Git or writes. Each invocation binds discovery, the validated
policy source bundle, lock summary, and TASK board to one operation-local
snapshot, so policy parsing, lock decoding, and board inspection are not
repeated across the compact sections. Static reference material stays on demand
through `reconc agent-intro --section <section-id>` instead of inflating every agent
prompt.
For an iterative pre-write decision, `reconc next . --write <path> --json`
answers a what-if question about the supplied evidence with one typed
remediation and records nothing. It does not replace `reconc check` when the agent needs
all violations or the final changed-surface review. Execute typed `argv`
directly or `shell` as a literal script in `cwd`, subject to the action's
`authorization` and `required_evidence` fields; never parse display text as a
command.
Active-session inspection uses bounded snapshots without session or active-pointer
locks and never repairs state or persists evidence taint. Malformed, oversized,
replaced, or overflowed state is reported as uncertainty; enforcement loads keep
their lock and durable-taint guarantees.
When a saved policy report exists, the briefing exposes `policy_report_status`
as `current`, `historical`, or `unavailable`. Only a report bound to the exact
saved report hash, non-overflowed active-session evidence hash, and current
Stop-policy candidate can populate `policy_blockers` or replace the executable
remediation. An evidence-overflow marker keeps the report historical until a
new bounded evidence set is established. A selected executable policy action is
also exposed as `remediation_action`, using the existing FixPlan action type:
`kind`, exact `shell` or `argv`, `cwd`, `authorization`, and required evidence or
claims remain intact. Text guidance identifies authorization and working
directory, quotes argv arguments individually, and preserves literal shell
syntax. Selecting or displaying an action never authorizes its execution.
Older or unbound reports remain under `historical_policy_blockers` with their
exact report path and binding identities; malformed, missing, inaccessible, or
wrong-root reports stay structured diagnostics and never become current gates.
TASK remediation is derived from the same pure board decision as repository-run
state. Active, claimable, dependency-waiting, resumable-blocked, and completed
dispositions therefore agree; a ready queue entry remains selectable beside an
unrelated blocker, and claim or resume actions include the selected TASK ID and
detail path rather than a placeholder.

`reconc fix --json` emits fix-plan format 2. Each remediation carries typed
`actions`: argv commands preserve argument boundaries, shell commands are
explicit literal scripts, and cwd, authorization, and required evidence or
claims are separate fields. `require_claim` actions follow the execution
context: standalone evaluation emits `reconc check --claim <name>`; an active
agent session emits `reconc hook claim <repo> <name> --session <id>` so the
claim persists; missing session identity yields a non-executable inspection
action instead of a one-shot check. `BuildLegacyFixPlan` remains the
compatibility path for consumers that only accept the v1 fix-plan schema;
neither format claims an action is authorized automatically. v2 output
bounds each input, remediation hint, action, and top-level remediation
collection at 256 entries.
Retained values stay byte-exact. If source entries exceed a limit, the optional
`omissions` object reports omitted input, remediation, hint, action, and nested
action-item counts; `remediation_count` always equals the emitted array length.

Review candidate policy before changing the live contract:

```bash
reconc impact . --candidate candidate.yml --write src/main.go
reconc impact export . --session --complete write,command,command_outcome --output impact-corpus.json
reconc impact . --pack go-assurance --corpus impact-corpus.json --json --output impact-report.json
reconc impact . --candidate candidate-actions.yml --corpus action-corpus.json --format github
reconc impact . --candidate candidate-actions.yml --corpus action-corpus.json --review-deltas reviewed-deltas.json --rationale "staging writes are blocked on purpose"
reconc impact . --candidate candidate-actions.yml --corpus action-corpus.json --delta-manifest reviewed-deltas.json
reconc policy author . --candidate candidate.yml --write src/main.go
reconc policy author . --detected --json
reconc policy author . --candidate candidate.yml --apply
```

`impact` adds one candidate policy file or resolved pack to the current source
bundle in memory, compiles it through the production parser and compiler, and
evaluates current and candidate typed plans through the production matcher.
It never publishes a lockfile, applies suggestions, edits `extends`, changes
hooks, sessions, audit state, or TASKs, calls a model, or opens a network
connection. Policies containing `require_script` are refused before any case
is evaluated because executing an arbitrary repository script cannot satisfy
the command's side-effect-free contract.

`policy author` turns that review path into one explicit authoring transaction.
It validates a candidate first against the embedded current policy-config JSON
Schema and then against the real loader, preset/template expansion, parser,
compiler, conflict detector, and runtime lock validator. Its explanation
contains normalized rules, effective packs, body-free source provenance,
affected rule kinds, warnings, conflicts, and an Impact Lab delta only when
bounded replay evidence is supplied. Candidate bytes and physical repository
paths are excluded from its versioned JSON report.

Preview is always read-only. Non-terminal and JSON invocations never prompt;
text terminals default to no, and automation must supply `--apply` to mutate.
The selected target is restricted to one direct repository-owned
`policies/*.yml` or `policies/*.yaml` path whose filename stem contains a
non-dot character. Named hidden targets are valid; extension-only and dot-only
stems fail before compilation. Apply revalidates the preview under the
canonical repository transaction lock, publishes the target atomically,
requires the production compiler to emit the exact predicted lockfile, runs a
fresh runtime validation, and rolls back its own target and lock publication on
failure. Detected pack suggestions remain review-only and never edit
`extends`.

Inputs can be explicit fixtures or strict imported corpora. Export retains
only normalized read/write paths, commands, authoritative command outcomes,
causal epochs, and claims. It stores no prompts, file bodies, command output,
raw session identifier, environment snapshot, or physical candidate path.
Secret-shaped assignments, flags, Bearer values, common provider tokens,
credentialed URLs, and secret query parameters are replaced with
`<redacted>`; quoted sensitive values are consumed through their matching quote
boundary, and an unterminated quoted value is consumed through end-of-input, so
no later word from that value survives. Every affected event class becomes
incomplete. Imported files are bounded regular non-symlinks with duplicate-key,
unknown-field, null-collection, ordering, canonical-path, self-identity, and
trailing-value checks.

The deterministic result reports per-case decision and remediation changes,
newly blocking and warning rules, resolved violations, per-rule match counts,
rules unmatched in the corpus, and a structural evaluation-cost delta. Cost
units count rules, evidence items, matcher opportunities, and external-rule
boundaries, not wall-clock time. Completeness declares which event classes the
capture covered and which were missing or redacted. Even a complete declared
replay describes only its bounded corpus; an unmatched rule is never called
dead or safe.
Composite rules containing `forbid_command` contribute to match counts only
when both the parent path trigger and the current-command prevention trigger
match. For positive `all_of` and `any_of` that trigger is a direct
`forbid_command` hit. `not { forbid_command }` uses the opposite relation: it
is reached when the inner check would pass. Historical command results do not
satisfy that pre-command trigger.

Impact corpora are emitted as `reconc-impact-corpus/v2`. Format-2 corpora
preserve format-1 repository replay through deterministic migration and add
strict `action_pre` and `action_post` cases. An action case
binds the server label and fingerprint, tool and tool-contract digest, exact
sanitized phase payload, trusted context and provenance, principal and credential
labels, evaluator state, completeness, and an exact expected current outcome.
The current expectation includes decision, stable reason, tool ID, ordered
matched rule IDs, cache result, completeness, phase outcome, and failure code.
An optional approval assertion additionally binds the exact approval status,
its redacted identity, the exact approval transition when one exists, and the
call-specific required-approval SHA-256 identity. Coverage records evaluator
approval snapshots and approval transitions as separate exact dimensions.
The ledger assertion binds recording mode, the phase-derived `pre_decision` or
`result_inspection` event, required-recording state, tool-identity mode, and the
exact canonical selected-field declarations. It contains declarations only,
never selected values. Ledger-policy changes are reported as their own exact
delta.
Reconc runs the current and additive candidate action plans through the
production compiler, runtime plan, normalizer, and evaluator. It never
dispatches the declared tool.

Use explicit scenarios for each security boundary. A dangerous database case
can pass `{"target":"production"}` and expect `block`; a bulk-delete case can
pass `{"operation":"bulk-delete"}` and expect `warn`; a credential-scoped
case records only a safe label such as `database-writer` and proves that label
is included in exact identity resampling; an untrusted-context spoof marks
`environment=test` as `agent_supplied` and expects `context_untrusted`; an
approval case expects `require_approval`; malformed duplicate-key and payloads
larger than the action argument limit expect exact fail-closed reason codes.
Post-result cases use the same contract for delivery or withholding. The full
portable JSON shape is committed at
`harness/template/audits/testdata/action-impact/corpus.json`.

Action payloads must be synthetic and minimized; they are not a capture format
for live arguments or complete tool results. Export removes recognized
secret-shaped values, physical paths, oversized scalars, and unsafe metadata,
and replaces an over-limit payload with one canonical safe surrogate that
still exercises the production `limit_exceeded` path without retaining source
bytes. The format-2 inspection extension carries exact payload-free detector,
schema, selected-field, unsupported-content, and containment evidence. Export
uses the same deterministic detector pack to redact recognized secret and PII
shapes, but it cannot infer confidentiality from an otherwise ordinary opaque
value. Authors must never seed scenarios with live sensitive data.

Action comparison separates every decision change and newly allowed, warned,
approval-required, and blocked changes from reason, rule-trace, cache, phase,
completeness, tool-identity, approval-state, and failure deltas. Approval-state
comparison includes status, redacted identity, and required-approval identity.
It also compares the explicit pending, approved, rejected, expired, cancelled,
unavailable, malformed, or replayed transition when present.
`newly_allowed` describes any less-restrictive decision, while `newly_blocked`
describes only a candidate decision that became an exact block. Eligible,
non-dispatchable, withheld, suppressed, and recorded phase-outcome changes are
reported independently and never reclassify warnings or approval requirements
as blocks. Therefore
`block -> require_approval`, `block -> warn`, and `warn -> allow` cannot
bypass review. Newly allowed or newly blocked cases exit 2 until an
exact reviewed delta manifest binds the case identity, current and candidate
outcomes, candidate lock digest, rationale, and either canonical UTC expiry or
permanent status. Duplicate, wildcard, orphaned, partial, stale, expired, or
digest-mismatched review fails. Compact text and full typed JSON retain stable
case IDs; JUnit, SARIF, and GitHub use the bounded CI projection. Selected
values are removed before replay and retained only as category, source,
pointer, size, provenance, and optional trusted identity. Raw credentials,
headers, tokens, physical paths, and complete results never enter the report.
The manifest binds acknowledged content but carries no reviewer-authentication
claim. Protected review or signed-commit policy must supply reviewer identity
and separation of duties.

`reconc next [PATH]` evaluates the same completion state as `reconc done` for the
explicit or normally discovered repository and prints its first step. A blocking
`reconc ci` decision for exactly this candidate is replayed first. It succeeds
with the explicit clear state `No remediation needed.` or
`{"state":"clear","remediation":null}` exactly when `reconc done` passes.
`reconc next --all` prints the complete remediation plan of `reconc fix`.

`status`, `doctor`, `sources`, `repo sync plan`, `repo sync verify`, `check`,
`ci`, `assert`, `can`, `why`, `audit tail|stats|export|verify`,
`action log tail|stats|verify|export`,
`task status`, `task validate`, `task check-done`, `run status`, `run log`,
`session-briefing`, `done`, `proof`, `start`, and `tui` never compile or write
the lockfile. Missing, stale, malformed, schema-drifted, or non-portable current
lockfiles fail closed with one explicit remediation: `reconc refresh .`. The
pre-command gate admits exactly that repair while other work stays
blocked, otherwise the stale lockfile would seal the session. The exemption
requires a Reconc binary the environment vouches for: inside the repository
only the bootstrap-managed `tools/reconc/` tree qualifies, so an executable an
agent writes into the repository under the product name does not inherit it,
while an installed CLI outside the repository still does. A repair carrying a
file-writing redirection is not admitted, because the redirect is a write the
stale gate cannot evaluate; descriptor duplication such as `2>&1` and output to
`/dev/null` remain admitted. While the lockfile is stale or the evidence is tainted, the
gate also admits read-only diagnostics from a vouched binary, so a blocked
session can always explain itself: `status`, `next`, `why`, `explain`,
`doctor`, `sources`, `session-briefing`, `agent-intro`, `help`, `version`,
`hook status`, `hook evidence-status`, `hook pause-status`, `run status`,
`run log`, and `task status`. Every executable position must qualify, except a
`cd` to the absolute repository root; a file-writing redirection, `--output`,
`--follow`, `--report-file`, or any other unlisted flag removes the admission.

**A policy file stays editable while it is broken or not compiled.** Its author can
go on with the configuration, a fragment, an entry document, or a custom runtime
manifest through the edit tools of the host, so a typing mistake never ends a
session. The lockfile that was compiled last still judges those edits: a rule
that protects the file, or one that asks for a signed approval, refuses them. If a merge
conflict stands in the lockfile too, the one in HEAD decides.
What the file says takes effect only with a refresh, which shows in the lockfile.

**Only the stored lockfile is enforced.** It stays valid as long as its sources
compile to exactly its rules, its action plan, and its default mode. An update of
Reconc that brings another text for a bundled preset or template, an earlier
lockfile format, and prose around the policy blocks of `AGENTS.md`, `CLAUDE.md`
or `start.md` therefore stop nobody. Hooks, `check`, `next`, `done`, and `ci`
agree, and nothing writes the lockfile; `reconc status` and `reconc doctor
--deep` say that a refresh updates the file. Every policy text the repository or
the user owns must be the recorded one: the configuration, fragments, policy
blocks, the global policy, custom runtimes, and user presets and templates. An
edit of those, a rule that somebody changed in the lockfile alone, and a Reconc
version that compiles other rules from the same sources all need an explicit
refresh; the message names which it is. A lockfile of a newer format is refused
and never written back to an earlier one: the message asks for `reconc update`.
When `RECONC_AUDIT=1`, enforcement commands may still append decision records;
that opt-in audit write is independent of policy refresh. Explicit `check`,
`ci`, and `done` decisions may also write or clear one
private unresolved-block receipt below `RECONC_HOME`; governed worktree content
remains untouched.

CI-native output is a presentation of the same policy decision, not a second
engine. `reconc check` and `reconc ci` accept `--format sarif` for SARIF 2.1.0
code-scanning consumers and `--format junit` for JUnit report consumers. SARIF
maps observe/warn/block-or-fix to note/warning/error. JUnit maps observe/warn
to successful diagnostic cases, block/fix to failures, and operational
evaluation failures to errors. Findings without an exact source location stay
rule-level; matched paths receive repository-relative URI-safe artifact
locations without invented line numbers.

For Git-derived CI write evidence, `reconc ci` invokes `git diff` with
`--relative --no-renames --name-only -z`. A detected rename therefore contributes both
the source deletion and destination creation, independent of repository Git
rename configuration. NUL-delimited bytes remain verbatim, so spaces,
Unicode, tabs, and newlines in either path stay policy-matchable.
For a policy root inside a larger Git checkout, CI paths are relative to that
root; outer changes remain part of Git cleanliness but not its write evidence.

The shared neutral report model includes bounded rule, mode, message,
remediation, matched-path, candidate-fingerprint, policy-lock, worktree, and
optional Git-range metadata. It excludes absolute host identity and escapes
JSON, XML, URI, terminal-control, and workflow-command content. Operational
errors pass through one boundary-aware sanitizer before text bounding: complete
repository and home roots become canonical tokens, other Unix, drive-letter,
and UNC absolute paths become `<path>`, and neighboring components, punctuation,
and URLs are not partially rewritten. The same sanitized error reaches legacy
text/JSON/terse failures plus SARIF, JUnit, and GitHub output. Outputs are
deterministic, capped at 1,024 findings and 8 MiB, make no network call, and
are rendered to stdout and staged for `--output`; after rendering succeeds, the
complete same bytes are atomically published. Text, JSON, and terse defaults
and exit codes are independent of these formats.
When the finding cap is reached, later error-level findings replace retained
non-errors before deterministic sorting, so a blocking decision cannot become
pass-shaped in SARIF or JUnit. SARIF properties, JUnit properties, and GitHub
output report the exact number of omitted findings.

```bash
# GitHub Code Scanning; map RECONC_BASE_SHA to github.event.pull_request.base.sha
reconc ci . --base "$RECONC_BASE_SHA" --head "$GITHUB_SHA" --format sarif --output reconc.sarif

# GitLab artifacts:reports:junit input
reconc ci . --base "$CI_MERGE_REQUEST_DIFF_BASE_SHA" --head "$CI_COMMIT_SHA" --format junit --output reconc-junit.xml

# Generic JUnit consumer, including Jenkins or Azure Pipelines
reconc ci . --base origin/main --head HEAD --format junit --output reconc-junit.xml
```

Reconc can export the same completion candidate for external
review:

```bash
reconc proof .
reconc proof . --format markdown
```

`proof` runs the non-persisting completion evaluation and emits a deterministic
format-1 bundle. It binds build provenance, policy digest, candidate
fingerprint, Git HEAD/index/worktree identity, typed TASK state, stable checks,
current untampered command receipts, required evidence, policy violations,
remediation, and an older unresolved block only when the current candidate
supersedes it. JSON is canonical; Markdown is rendered from the same verified
typed data. A blocked candidate still emits a valid bundle and exits 2.

The evaluator never refreshes policy, runs a missing command, writes repository
state, persists a policy decision, or treats absent evidence as success. An
explicit `--output` writes the requested artifact. Choose a destination outside
the evaluated repository: a new unignored in-repository artifact changes the
candidate after the snapshot. `proof verify FILE --repo REPO --json` checks
both bundle integrity and current candidate binding; a valid self-digest alone
does not establish that binding. The exporter
emits `repo_root: "."`, repository-relative slash paths, normalized timestamps
by omission, bounded arrays/text, and no prompts, transcripts, session IDs,
environment values, usernames, home paths, or raw command arguments. Command
receipts expose either a parser-proven, wrapper-resolved executable summary or
a deterministic uncertainty summary plus a SHA-256 identity of that sanitized
classification only. Shared CLI `--output` paths stage complete rendered bytes
privately and publish them atomically; final symlinks and non-regular targets
fail closed while the existing destination remains intact.
External paths in proof text become `<external>`. Quoted POSIX, drive, UNC,
and file-URI spans include spaces, Unicode, punctuation, and escaped quotes;
an unmatched opening quote causes conservative redaction through the remaining
span. Ordinary web URLs and repository-relative paths remain readable. File
URIs never qualify as portable structured path identities. Sanitization is
idempotent, including after repository and home prefix replacement.
Backslash-encoded quote delimiters retain their encoding and delimit the whole
path, including nested encoding and trailing encoded path backslashes. An
escaped quote inside that span does not expose the remaining private suffix.
The public schema is `schemas/v1/proof-bundle.schema.json`.

Exit codes:

- `0`: pass, warn, or informational success
- `1`: runtime or input error
- `2`: blocking policy violation or fully rendered incomplete verification
- `3`: only the tests of a checked handoff are open (`done` and `next`)

## Signed CI Candidate Evidence

`reconc ci verify-evidence` verifies an externally signed CI snapshot offline.
It accepts only the operator's pinned Ed25519 authority, exact repository and
candidate identity, current validity interval, and successful results for every
required check. It does not run CI, obtain provider results, merge, push, or
intercept direct remote operations. An operator-controlled publication job
enforces the result by performing its action only after exit zero.

| Evidence | Established fact | Boundary |
| --- | --- | --- |
| `ci-green` claim | The caller supplied an acknowledgment. | The legacy `ci-green-before-merge` template warns when absent; supplying the claim clears that warning. |
| Observed successful command | An instrumented process succeeded for its recorded local evidence or staged candidate. | `require_command_success` and staged command receipts; this is not provider authentication. |
| Verified signed CI snapshot | The pinned authority attested successful required checks for the exact repository and candidate within the accepted interval. | An independent caller gates publication using that same immutable candidate. |

### Trusted issuer and requirements

Keep the signing key, issuer executable, requirement file, and publication
job outside candidate and governed-agent write authority. A file located outside
the checkout alone does not establish that separation. The verifier does not
inspect access control or certify the caller's deployment. Use an independently
controlled job, account, or execution boundary for adversarial enforcement.

The external integration obtains authenticated provider results and verifies
the provider's repository identity, exact tested object ID, workflow/check
identity, run attempt, completion, and conclusion before constructing a
statement. Check IDs must identify the provider and trusted workflow contract;
an arbitrary display name is insufficient. For a merge queue, attest the actual
synthetic merge candidate with kind `merge-queue`, not the source branch SHA.
The integration maps incomplete, failed, or cancelled runs to their matching
outcomes and never translates missing results into success. A provider adapter
or live provider lookup is not included in Reconc.

Build the issuer from reviewed Reconc source in that trusted environment:

```bash
go build -o /trusted/bin/sign-ci-evidence ./scripts/release/sign-ci-evidence
```

The statement follows `schemas/v1/ci-statement.schema.json`: schema
`reconc.ci-evidence/v1`, `format_version: "1"`, `repository`,
`candidate: {kind, object_id}`, decimal-string Unix seconds `issued_at` and
`expires_at`, and `checks: [{id, run_id, outcome}]`. Outcomes are exactly
`success`, `failure`, `pending`, or `cancelled`; check IDs must be unique and
lexically sorted. The trusted integration chooses the issuance and expiry
from its authenticated observation and clock. Signing arbitrary caller JSON
does not establish that any CI run occurred.

The independent verifier configuration follows
`schemas/v1/ci-requirement.schema.json`. Set schema
`reconc.ci-requirement/v1`, `format_version: "1"`, the exact `repository` and
`authority_key_id`, `public_key` as the unpadded base64url encoding of the raw
32-byte Ed25519 public key, unique sorted `required_checks`, and a positive
decimal-string `max_age_seconds`. The signer accepts exactly one unencrypted
Ed25519 PKCS#8 `PRIVATE KEY` PEM block. Never derive the trusted public key or
required-check list from the received statement or candidate.

Once the trusted job has produced its authenticated statement, issue evidence
into a new private job artifact. The shell variables below are trusted job
inputs; the paths and candidate must not be supplied unchecked by the agent:

```bash
set -eu
umask 077
set -C
"$CI_ISSUER" --statement "$CI_STATEMENT" --key "$CI_PRIVATE_KEY" \
  --authority "$CI_AUTHORITY_ID" > "$CI_EVIDENCE"
```

The issuer writes canonical `reconc.ci-signed-evidence/v1` bytes with no
trailing newline. Preserve those bytes when transporting the artifact; a JSON
formatter changes its accepted representation. Evidence and requirements are
bounded to 256 KiB, and each check list to 256 entries. Duplicate, unknown,
case-aliased, missing, malformed, and noncanonical fields fail closed.
Schema validation proves structure only; the verifier additionally checks
cryptography, candidate equality, sorted identities, and time relationships.

### Publication boundary

The trusted publication job binds its destination to the configured repository,
resolves and retains the exact operation candidate once, then runs:

```bash
"$RECONC_BINARY" ci verify-evidence \
  --evidence "$CI_EVIDENCE" --requirement "$CI_REQUIREMENT" \
  --candidate "$CI_CANDIDATE_SHA" --candidate-kind "$CI_CANDIDATE_KIND" --json
```

Exit `0` means verified; `2` means blocked, including unreadable evidence or
requirements; `1` means an invocation or output failure. Only exit zero permits
the caller's next publication step. A local Git ref boundary can enforce that
step with the already bound repository, destination ref, old object ID, and
the same candidate SHA:

```bash
set -eu
"$RECONC_BINARY" ci verify-evidence \
  --evidence "$CI_EVIDENCE" --requirement "$CI_REQUIREMENT" \
  --candidate "$CI_CANDIDATE_SHA" --candidate-kind "$CI_CANDIDATE_KIND"
git -C "$CI_DESTINATION_REPOSITORY" update-ref \
  "$CI_DESTINATION_REF" "$CI_CANDIDATE_SHA" "$CI_EXPECTED_OLD_SHA"
```

The caller must independently validate these job inputs and Git environment.
The compare-and-swap refuses a changed destination. Never resolve a mutable
branch again as the publication candidate after verification. Remote merge or
push integrations need the equivalent exact-object and destination-precondition
contract from their provider; an operation that cannot guarantee those bindings
is unsupported by this recipe. Direct Git commands and remote APIs outside the
job remain unenforced. Offline verification cannot discover a later rerun or
revocation; obtain fresh evidence when that distinction matters. Evidence is
reusable for the same candidate while valid and is not a one-use approval.

`ci-green-before-merge` policies keep their `require_claim`/`warn`
behavior. For stronger enforcement, explicitly deploy the trusted issuer and
publication gate above, pin the independent requirement, and verify negative
candidate and failed-run cases before enabling publication. Keep or remove the
legacy acknowledgment deliberately; changing its warning mode cannot turn a
claim into authenticated CI evidence. The normal repository `reconc ci`
policy check remains separate and compatible.

## FAQ

### What is Reconc?

Reconc is an offline repository control and evidence layer for AI coding
agents. It compiles repo-local rules into a deterministic lockfile, evaluates
real read/write/command/claim evidence, and exposes the same decision contract
to its CLI, Git hooks, native agent hooks, CI, TASK workflow, run control, and
final `done` gate. It is not a coding agent, chatbot, model router, hosted
service, or operating-system sandbox.

### What is the threat model?

Reconc protects honest and fallible agent workflows against missed reads,
out-of-scope writes, stale tests, unsupported claims, skipped TASK work, and
incorrect completion. It treats hook payloads as untrusted and fails closed on
malformed policy, lockfile drift, unsafe paths, and ambiguous managed files.
Static command-policy analysis classifies the effective executable behind
supported wrappers and launchers, then fails closed on incomplete grammar;
it is not a sandbox. A hostile same-user process can still replace local
policy, hooks, state, or the binary; use an external sandbox plus protected
remote CI when that actor is in scope.

### Which stack-aware assurance packs ship with Reconc?

Reconc ships 18 opt-in assurance packs for Go, Rust, Python, Java, C#, C/C++,
PHP, Elixir, Zig, Shell, PowerShell, TypeScript, Next.js, Svelte, npm, pnpm,
Yarn, and Bun. Stack detection may recommend a compatible pack, but never
selects one automatically. Packs reuse commands and toolchains declared by the
repository; they do not install dependencies or invent missing test, lint,
build, or typecheck commands. The exact gate contracts and pack-specific
evidence rules are documented in [Policy Packs And Native Assurance](#policy-packs-and-native-assurance).

### Does the product require a model, daemon, Docker, or network?

Not for core repository control. The shipped Go binary runs policy
compilation, evaluation, hooks, run control, and proof generation without a
model, daemon, Docker, Node, Python, or network access. Supported hosts own
their model authentication and inference traffic. Installation, Git operations, and remote CI naturally use the
network when invoked.

### Which agent runtimes are supported?

The registry owns integrations for Claude Code, Codex, GitHub Copilot, Cursor,
OpenCode, Devin CLI, Antigravity CLI, Kilo Code, Oh My Pi, DeepSeek Harness,
Pi, ZCode, Grok Build,
and Kimi Code CLI, plus git pre-commit as the repository backstop. Host capabilities
differ: some expose synchronous Stop, GitHub Copilot and Kimi Code retain
documented host-fail-open timeout behavior, OpenCode and Kilo expose inferred
`session.idle`, OMP exposes awaited main-session `session_stop`, Pi 1.x exposes
the awaited `agent_before_settle` boundary (earlier Pi versions expose only the
inferred asynchronous `agent_settled` continuation), and Grok has a
strict ACP driver for continuation. Run
`reconc hook status . --json` before claiming that a particular installation
is live.

### How do I install and test it?

For a published binary, use its protected POSIX installer for macOS or Linux
or PowerShell installer for Windows x64. Put the installed
binary on `PATH`, verify it with `reconc doctor --global`, and initialize the
target repository with `reconc init .`. Contributors building current source can use
`go build -o .build/bin/reconc ./cmd/reconc` for an unversioned development build, followed by
`.build/bin/reconc install-cli`; copied repo-local binaries use the same
one-time `install-cli` call.

### How does repository bootstrap work?

`reconc init .` is the canonical path. It composes deterministic bootstrap
inspection, selection, planning, create-only apply, durable plan and receipt
publication, and verification. Drift gets a hash-addressed review candidate;
the portable receipt makes later sync and ownership-bounded removal explicit.
Use an explicit `existing` profile
for mature repositories that already own policy, instructions, docs, and TASK
state. Advanced `bootstrap inspect|profiles|plan|apply|verify|remove` commands
expose the same engine without duplicating business logic. `--profile advanced` additionally
materializes the immutable public harness pack from the installed binary, binds
its version and digest into the plan and receipt, and requires no toolkit copy.

A new policy requires the repository's own tests. Init derives the command from
the manifests (`go.mod`, `Cargo.toml`, a real `test` script in `package.json`
with the package manager of its lockfile, for a Python project pytest by
configuration or by its test files, `unittest` or Django, Gradle, Maven, sbt, a
.NET project, `mix.exs` with tests,
`build.zig` with a `test` step, `Package.swift` with tests, Dart and Flutter, a Deno `test` task, a
Composer test script, PHPUnit, Pest, RSpec, Rails, Rake, or as a last resort the
`test` target of a `Makefile` or the `test` task of `just` or `task`)
and writes the rule
`tests-before-done`: `require_command_success`, `mode: block`, triggered by
sources, tests, and dependency manifests, never by documentation. Several
stacks get one rule each; modules without a root module get rules scoped to
their directory, unless a [workspace](#tests-of-dependent-packages) joins them.
Go modules below a root module get their own rules too, because `go test ./...`
does not reach them; other nested packages with tests are named, and so is a nested project
of Maven, Gradle, .NET, Composer, Ruby, or another build tool, with the command that would test it. Modules in
`testdata`, `fixtures`, `examples`, and `vendor` are input, not projects, and a
linked worktree, a submodule, or a nested clone belongs to another checkout. In a
repository too large to inspect completely, init reads the root and its direct
subdirectories. Missing or ambiguous evidence installs no rule and names the
reason and a likely command; `reconc init --tests
"COMMAND"` then adds it to the policy and leaves every other line as it is. A
named command covers all sources, because detection does not know every language.
A runner that the test script consists of counts like it, and so does `make test`
when its recipe runs the detected command and fails with it. Init
never runs the tests and never changes an existing policy otherwise. The adapter
scripts that Reconc generates for OpenCode, Kilo Code, Oh My Pi, and Pi trigger no
test rule. Once
its owner edits the generated policy, later inits leave the file out of their
plan.

### How do I update Reconc?

Run `reconc update`. That single command verifies installation ownership,
selects stable by default, verifies the release signature,
applies an available update atomically, and succeeds without mutation when
already current. Equal semantic versions count as current only when the
installed receipt SHA-256 matches the selected release artifact, so corrected
same-version bytes still follow the full verified replacement transaction.
Semantic-version precedence compares numeric prerelease identifiers by digit
length and ordinal text, so valid identifiers are not bounded by machine
integer size; the POSIX installer fixes collation to the C locale and the
Windows installer uses ordinal comparison.
On a terminal the running update phase animates in place on one line that
stays short of the terminal width, so the terminal never wraps it: when the
window is too narrow, the transfer speed and remaining time are left out first,
then the byte counts. A terminal that does not report its size counts as 80
columns. Each frame is drawn with autowrap off and leaves the cursor at the
start of the line, and each redraw erases from there to the end of the screen,
so the display stays on one line even when the window is resized while it runs.
The update retains the strict identity and digest snapshot of the receipt-owned
binary throughout candidate preparation and smoke testing, then
revalidates it immediately before publication. Any replacement, symlink, or
type change fails closed; rollback restores only the exact displaced generation.
Offline `--from-dir` updates verify the same signature and need the complete
release inventory. The default flow needs no separate check/apply step. Use `--version VERSION` only for an
intentional exact selection. A
source-owned installation receives the exact rebuild and path-qualified
`install-cli` remediation instead of being overwritten.

### What exactly does `reconc done` prove?

It binds the current policy lock, Git HEAD, index, worktree, active-session
evidence, saved policy report, unresolved blocks, staged command proofs, and
typed TASK completion into one versioned, self-digested report. It does not
accept elapsed time as evidence. `--require-clean-git` optionally adds a clean
worktree requirement.

### What can I share with a reviewer?

Use `reconc proof . --format markdown` for a human review or the default JSON
for automation. Both outputs represent the same current completion evidence,
remain verifiable through their digest, and deliberately exclude private agent
session material and raw command arguments. A BLOCK bundle is evidence of an
unresolved gate, not a failed exporter.

### Does Reconc invent or manage my project backlog?

No. Reconc validates and atomically mutates a configured typed TASK control
plane, but humans or project agents still decide priorities, scope, acceptance,
and evidence. `task new|claim|block|resume|split|promote|archive|recover` preserve
the configured grammar and fail closed on ambiguous state.

### What does the run loop do?

`reconc run on .` enables a durable repository-scoped continuation switch for
supported agents when the TASK plane has executable work. Stop hooks continue,
claim, block, or terminate from typed state; bounded no-progress guards prevent
endless repetition. A complete queue, absent TASK plane, blocked TASK, or
invalid/non-executable TASK state disables the switch with the distinct durable
reason `task_complete`, `task_plane_absent`, `blocked_task`, or
`no_executable_task`. Repeated Stops do not duplicate that transition, and a
later `reconc run on .` resumes the same TASK lifecycle intent. A terminal
observation cannot disable a newer concurrently enabled run epoch. The agent
owns `run on|status|off`; `run reset` is the explicit recovery path for corrupt
or foreign state.

### What are the Windows limitations?

The Go binary and `.exe` or `.com` policy scripts run natively. Shell hook
wrappers plus `.sh` and extensionless policy scripts require `sh` on `PATH`;
Git for Windows supplies it. Windows implementation and test definitions are
maintained, but native validation is best effort. Automatic candidate CI runs
on Linux; complete macOS tests and self-hosting run only when explicitly
selected in manual CI, never as part of a release. Windows tests never block publication.
Windows cannot represent POSIX permission bits: Reconc validates protected
current-user-only DACLs for private state and uses the readonly attribute as
the representable atomic-file mode boundary. Private binary backup and update
temporaries use the protected DACL contract without re-permissioning their
public executable directory. Repository `.reconc` roots inherit the checkout's
ACL for shared access, while `.reconc/run` and individual audit files use the
protected current-user-only DACL. An opened Windows identity may prevent rename or
replacement entirely; this is a successful identity-boundary outcome rather
than missing POSIX mode behavior. CI and Release offer an optional manual
`windows_smoke: true` job with a hard two-minute limit including setup, focused
filesystem tests, and native CLI version/help smoke. The focused test command
has a 90-second test-binary timeout. No all-package suite, Node/Bun adapter
suite, native installer suite, or live HTTPS installer check runs on Windows
in these workflows. Their test definitions and Windows release artifacts remain
available; extended Windows test and repair loops are outside routine work.

## Troubleshooting

Start with read-only diagnostics:

```bash
reconc --version
reconc doctor --global
reconc status .
reconc doctor . --deep
reconc sources . --json
reconc audit verify . --json
reconc hook status . --json
reconc hook evidence-status . --json
reconc task validate . --json
reconc run status . --verbose
```

If policy sources changed, run the exact remediation `reconc refresh .`; read
commands never refresh implicitly. If a block is valid but unclear, run
`reconc next .`. For a saved transactional bootstrap, use `reconc bootstrap
verify --plan PATH --json`. For the current portable ownership state, use
`reconc repo sync verify . --json`; plan a repository upgrade with
`reconc repo sync plan .` before writing a plan file. If a previous sync was
interrupted, run `reconc repo sync recover .` before any other repository
transaction. Recovery finalizes a fully published verified after-image, rolls
back only exact journaled before/after images, and refuses to overwrite an
external edit. Resolve a reviewed blocking action with the exact emitted
`reconc repo sync resolve` command; never delete the receipt or transaction
journal to bypass ownership. Use `reconc task recover .` only for an interrupted
TASK transaction and `reconc run reset .` only for corrupt or foreign run
state. Do not delete lockfiles, receipts, managed blocks, or runtime state as a
generic repair strategy.
If bootstrap reports that the running build is not directly callable, run the
exact path-qualified `install-cli` remediation it prints, apply any emitted PATH
line, open a new terminal, and retry. Do not work around the check with
versioned paths.

For a LangChain gateway launch, initialize the selected private operator state
once with `reconc action key init --reconc-home /private/operator/reconc-home`.
An existing key is never replaced. `identity-key.json` missing means the
operator initialization step was skipped; a repeat-init error means a valid
generation already exists and must be preserved. Read-only ledger inspection
validates the existing home, action directory,
identity key, and shared-lock descriptor without creating or repairing them;
insecure permissions or ACLs fail closed and remain unchanged. The pinned
legacy LangChain client can complete approval only through standard MCP form
elicitation by
returning an externally signed receipt from the configured authority. A client
without the required elicitation capability, callback, or valid receipt fails
closed and does not dispatch the downstream tool. Policy or lock drift is
repaired with an explicit `reconc refresh .` followed by a reviewed new lock
digest and a restarted operator-pinned gateway, never by weakening the launch
to repository-managed authority silently. `reconc status . --json` and
`reconc doctor . --deep` deliberately report that external client
configuration is not inspected and direct/native bypass routes are unenforced.

## Upgrading

Run the complete ownership-aware update:

```bash
reconc update
```

The command selects stable by default and inspects the binary and portable
skill independently, even when the selected binary is already current.
`reconc update check --json` reports the plan without mutation. An owned stale
skill updates automatically with the selected binary or by itself when the
binary is current. An installation without a receipt-owned skill updates
only its binary: an absent skill produces an explicit `reconc install-cli
--skill-only` action with typed arguments, working directory, and
authorization, and an unmanaged skill directory stays unchanged with a warning
to move it aside before that installation. `update` never installs a skill
silently. A modified receipt-owned skill is preserved and blocks the update,
as does a receipt-owned skill whose directory is absent. The refusal names the commands:
`reconc install-cli` leaves a modified skill to the user, and
`reconc install-cli --skill-only` restores one that is gone. A selected release
without a verified skill bundle cannot repair an owned skill.

Before publication, the updater verifies the selected manifest and archive
against release checksums, then compares the candidate binary's embedded
skill identity through `reconc skill-manifest --json`. The binary, skill, and
receipt share the installation lock and rollback transaction. A failure cannot
report a partially updated installation as current. When both components are
current, the command succeeds without mutation. Equal version text alone is
insufficient: the receipt artifact SHA-256 must match the selected release
asset. Use `--version VERSION` only when that exact selection is intentional.
Exact-version downgrades require `--allow-downgrade`.
The default command performs the verified decision and the safe update
transaction; `update check` and `update apply` are explicit automation forms.
Direct installations download only the immutable manifest-selected asset,
verify signature, checksum, and version, smoke-test a sibling
candidate, and atomically publish the receipt-owned components. Source,
unowned, ambiguous, shadowed, read-only, and unsupported installations return
a non-mutating remediation.

A global binary update does not change a repository. In each one, run:

```bash
reconc init
```

It renews the hooks, the wrapper, the managed blocks, and the policy lockfile, and names what it
wrote. Commit these files. It never rewrites a rule, and it stops
at a file that somebody changed by hand. `reconc status .` and `reconc doctor . --deep` show
the result.

Every step is also available by itself. `refresh` performs registered lockfile migrations and
recompiles current policy. `reconc hook install --outdated .`
renews every connected hook that another version wrote, also in a repository without a
receipt. It does not renew a Reconc binary inside the repository, which the hooks run before
the installed one. If that is older than the running build, `refresh`, `status`, `doctor`
and this command say so and name `reconc init`. To review the changes first, run `reconc repo sync plan .
--output PATH`, read every action and the exact digest, then run `reconc repo
sync apply --plan PATH --digest SHA256`. Resolve each reviewed blocking action
with `reconc repo sync resolve --plan PATH --digest SHA256 --path RELATIVE
--strategy keep-current|use-target|use-binary`, then rebuild and review a fresh
plan. If an interrupted transaction journal exists, run `reconc repo sync
recover .`; a `refused` result means a journaled path has an external edit and
requires operator review. Never bypass drift or recovery by deleting the
receipt or journal. Commit the refreshed portable policy lock and
`.reconc/install.lock.json` in governed target repositories.
For a locally built or copied upgrade, run the upgraded binary's `install-cli`
command first so bare `reconc` cannot continue resolving an older build.

## Uninstall And Remove

Prefer receipt- and registry-owned removal:

```bash
reconc bootstrap remove   # the setup of this repository
reconc uninstall          # the program
```

Remove the setup of every repository before the program: a hook without its
program blocks edits and commits. `reconc hook uninstall codex .` takes out one agent alone,
and a Git hook that `--force` replaced comes back with `reconc hook uninstall git-pre-commit .`.

Global uninstall verifies ownership and checksum identity before mutation.
Direct and source installations remove only their receipt-owned binary and
receipt.
`--purge-state` additionally requires a complete known global-state inventory
before mutation and fails if an unknown entry exists. The persistent private
installation lock and its directory remain as coordination state. Repository
state is always retained.

Bootstrap removal verifies the portable receipt and current hashes, removes
only exact owned files and generated artifacts, strips only exact marker-owned
blocks, preserves every user-owned path and outside byte, and refuses drift.
Private receipts cannot expand that authority. Hooks installed separately are
removed with it, except the user-global one of Kimi Code. Reconc
intentionally does not delete user-owned
`.reconc.yml`, `AGENTS.md`, TASK files, or policy source; review those
manually. `reconc prune .` bounds owned runtime residue but is not a substitute
for uninstalling policy or user data.

## Development Control Plane

Governed target repositories use `docs/tasks.md` as the durable control plane
for current work and link to one detail file per TASK under `docs/tasks/`.
Completed details move to `docs/tasks/done/`; the overview keeps only the ten
newest completed TASKs visible. The standalone Reconc source repository keeps
its own implementation queue at those paths locally and Git-ignored; it is not
part of the published product state.

TASK state uses `[ ]` for queued, `[~]` for at most one active TASK, `[!]` for
blocked, and `[x]` for done. Each detail records motivation, measurable
acceptance, sub-tasks, temporary notes, and deviations. Runtime task tracking
may assist within one session, but it never replaces these repository files.

Repository harness TASKs bind every non-`none` `Spec Lines` entry one-to-one and
in the same order through `Spec Bindings` using
`docs/spec.md:Lx-Ly@sha256:<range-digest>@term1+term2`. The SHA-256 pins the
exact LF-normalized range bytes, and at least two meaningful terms must occur
in both the TASK claim surface and cited range. `Spec Lines: none` requires
`Spec Bindings: none`. The task-state audit rejects missing, malformed,
duplicated, reordered, stale, out-of-range, or lexically unsupported bindings.
This deterministic check detects byte drift and gross semantic mismatches; it
does not replace the repository's human line-by-line spec-parity review.

`task_lifecycle` in `.reconc.yml` adopts the repository without migration.
`sections-v1` is the bounded canonical profile for new repositories;
`logbook-v1` accepts a `Current:` line, including `Current: none` when no TASK
is active, permanent overview rows,
and detail-file `State:` fields. `auto` selects a profile only when exactly one
grammar matches. Paths and the visible Done window are configurable. Unknown,
mixed, duplicated, unsafe, or structurally inconsistent state fails closed
with stable issue IDs and exact remediation. That includes a TASK row or Sub-Task that is
almost one, with another bullet, a number, a blank in front, or no icon: it is an error
and never skipped. An absent `done_visible` uses the
default of 10; an explicit value must be between 1 and 1000, so zero and
negative values never silently select the default. Sectioned Done rows must be
in descending numeric TASK order before the visible window is trimmed, so an
out-of-order board can never discard a newer archived TASK.

`completion.required_sections` and `completion.required_evidence_fields` may
each contain at most 32 unique one-line names of at most 120 characters.
Briefings expose at most five TASK blockers, three policy gates, and six
missing evidence fields; each free-text value is capped at 240 characters and
omitted counts remain explicit.

Once `task_lifecycle` is explicitly present, its overview path is mandatory:
missing, unreadable, unsafe, or invalid TASK state fails closed instead of
degrading to `absent`. `completion.require_committed: true` additionally blocks
terminal TASK completion while the configured overview, detail tree, or a
dirty ancestor Gitlink/directory that contains either path is dirty. Ownership
uses slash-separated path segments rather than a trailing-slash Git
presentation: exact overview, the detail directory and its descendants, and
proper ancestors of either path are owned; similarly prefixed siblings such as
`docs-old` or `docs/taskset` are not. Completion and terminal Stop share
`DirtyCompletionPaths`.
All TASK config, overview, runtime-state, detail, and archive paths use one
identity-aware component guard. It rejects symlink/reparse and irregular
components, non-directory intermediates, and replacement identities; the fast
run-state reader and complete inspector bind the overview, every detail they
read, every component identity, and the absent transaction journal to one
before/after snapshot. Changed bytes, disappearance, inode replacement, a new
symlink, or an appearing transaction fails with
`task/read/concurrent-mutation`. A read that reports that issue, or that
fails in any other way while the overview bytes or the journal's presence
change, is retried up to three times, and its other findings are discarded as
artifacts of the torn read; so a concurrent editor or agent write, including a
complete archive move with an atomic overview rewrite, does not block a Stop.
A read that finds the mutation journal waits up to five seconds for the
mutation holding the TASK lock (opening only an existing lock file) and
retries once the journal is gone; a journal whose lock nobody holds is an
interrupted mutation and reports `task/transaction/pending`. The guard records each component once and revalidates all of them at
the end of the read, which keeps a board read linear in its TASK count. CRLF
boards and details parse exactly like LF ones, and mutations keep the file's
own line ending. The fast run-state reader defers to the full parser whenever
they could disagree: a row target with surrounding whitespace, Done rows that
are not newest-first, or a missing archived detail. Mutators recognize the
same Status fields (an optional `- ` bullet, any State capitalization) and
trimmed headings that the parser accepts. TASK ID scans read up to 262,144
detail or archive entries, and the mutation journal holds up to eight
maximum-size control-file images, so long-lived boards keep their create and
promote commands.
The fast sectioned-overview scan records non-wrapping heading presence and
falls back on the second required heading, so duplicate sections cannot wrap
into an accepted count even at the 4 MiB overview limit; the complete parser
then reports the canonical duplicate-section issue.
Lifecycle mutations acquire `.reconc/locks/task-lifecycle.lock` through rooted,
no-follow directory handles. The opened lock descriptor and repository,
`.reconc`, and `locks` identities remain a lease through journal publication,
file and move mutations, recovery cleanup, and release; replacement, unlink,
symlink, or parent identity drift fails closed before the next mutation.
Missing `.reconc` and `locks` directories are created as deterministic public
repository coordination boundaries; existing stricter or shared modes are
preserved.
The terminal gate reuses the single Git status snapshot already built for Stop;
it adds no Git process to routine executable continuations.
All Git evidence processes share one hermetic environment. Ambient repository,
worktree, index, common-directory, object-store, config, hook, prompt, locale,
pager, and optional-lock settings are removed or pinned before Git starts, so
foreign process state cannot enter proof, completion, Stop, memory, alias, or
runtime-diff evidence. Repository-local Git state remains the selected source;
Repository Sync alone receives explicit ephemeral object-store overrides. The
one ambient redirection kept is the temporary commit index Git itself names in
`GIT_INDEX_FILE` while running hooks for `git commit -a`, `-i`, `-o`, or a
pathspec commit: a regular file named `index`, `index.lock`, or
`next-index-*.lock` directly inside the Git directory of the checkout that
contains the policy root, so the staged gate evaluates exactly what the commit
records. Git runs the hook at the checkout root, so a relative value is
resolved there, which keeps a policy root below the checkout root on the
commit's index too. Staged and range diffs
and Stop status observations pass `--ignore-submodules=none`, so repository
configuration cannot hide a submodule bump from path rules, and Git
diagnostics on stderr never enter porcelain parsing: a status that wrote
diagnostics is treated as unverified rather than complete.
Portable workflow audits reserve `docs/tasks/` and `docs/tasks/done/` for
referenced `TASK-NNNN-Name.md` details. An unreferenced conforming detail is
answered with `reconc task promote`; any other Markdown file is reported
as a non-TASK file and must be moved outside the reserved tree. `.gitignore`
cannot clear this filesystem audit.

`reconc done` is the public evidence-complete final gate. A versioned,
self-digested completion report binds the policy lock, Git
HEAD and logical index, worktree contents, dirty paths, active-session evidence,
saved session report, current policy result, current command proofs, and
typed TASK completion. Its snapshot owns the exact evaluator input: Git dirty
paths and relativized epochs when Git is available, otherwise session paths and
epochs, plus the worktree and staged command proofs loaded at capture time. It also binds the
concrete targets selected by dynamic evidence and freshness templates, their
trusted filesystem identities, native-assurance authority observations, and
the current temporal freshness verdict. Policy evaluation consumes that
captured input rather than rebuilding it. Candidate state and every dynamic
identity are captured before and after evaluation. A candidate that changed
meanwhile, for example because another agent works in the repository, is judged
again from the beginning, at most three times in one command; `check` and `ci`
do the same. Then the command fails and names what kept changing: HEAD, the
index, files, the compiled policy, or the active session. A decision is stored
only for a candidate that both observations agree on. Programmatic callers can
distinguish that terminal condition with `errors.As` to
`completiongate.RetryExhaustedError`; its unwrap chain retains the final
`RetryableStateDriftError` cause.
A blocking `check` or `ci` decision for the
same candidate remains unresolved until a later non-blocking decision clears its
tamper-evident receipt. A decision the current evaluation repeats is listed
once, and a what-if question with evidence flags records no decision. Open
warnings are listed after `done` without blocking, `--strict` makes them block,
and a passing Stop tells the person their number once per session. Time and retention never clear it. With no
typed TASK lifecycle, the TASK check is a minimal pass; configured lifecycle
state must be terminal and satisfy every required section, evidence field, and
optional committed-control-plane rule. `--require-clean-git` adds a clean-tree
check. Persisted candidate fingerprints, policy-report hashes, and receipt
digests are exact 64-character lowercase hexadecimal identities; mixed-case or
whitespace-padded forms fail integrity validation rather than comparing as a
different candidate. When the gate persists a policy decision, it captures the
candidate
immediately before and after publication; drift makes the receipt retryable and
keeps any stored blocking record bound to its original fingerprint. Elapsed
time is never completion evidence.

The session report that Stop saves is identified by a digest recorded in the
session state, whether or not a later Stop may reuse the report. An edited,
replaced, or removed report fails `session/report-integrity`. `reconc check .`
without evidence flags rewrites such a report from the recorded evidence.

`reconc task status|validate|check-done` are read-only. `new`, `claim`, `block`,
`resume`, `split`, `promote`, and `archive` serialize through a cross-platform
lock and publish one integrity-checked transaction. `task new` adds a
collision-free queued row and grammar-correct detail for either profile without
rewriting existing rows. `task block --no-next` explicitly suppresses the
normal successor auto-claim. `split` accepts only
pre-created child TASKs whose Why section references the parent. Promotion
checks every Sub-Task and configured evidence field before moving the detail;
it never fabricates evidence. A crash leaves `.reconc/task-transaction.json`.
In `--json` mode, every lifecycle failure emits one envelope with
`valid: false` and `failure_class: validation|operational`. Validation failures
retain structured issues and exit 2; filesystem, decoding, locking, and other
operational failures carry a bounded error string and exit 1. Failure envelopes
are capped at 64 KiB, with an explicit omitted-issue count if full validation
details exceed that boundary. An output-write failure itself remains exit 1.
All readers fail closed while that journal exists; `reconc task recover` rolls
back a prepared transaction only if every touched path still equals its recorded before or after
image with its recorded regular-file type and permission mode, so an external
edit is never overwritten. Recovery resolves and validates every rollback path
before its first mutation and propagates every unsafe-path failure. Before
publication, the transaction revalidates
every source, destination, content hash, and mode both as a complete set and
immediately before its operation. Moves retain the source before-image and use
a no-clobber hard-link transition; recovery safely recognizes the linked
intermediate state. The destination directory is synchronized before unlinking
the source, including rollback moves. New file and directory entries, removals,
and journal cleanup also synchronize their bound parent before success;
Windows preserves its supported rooted boundary without claiming a directory
flush its API cannot provide. Version 2 journals record `prepared` or `committed`; a
committed journal is finalized without rolling back published work. Every
missing parent created for a file or move receives a private random ownership
marker recorded before creation. Prepared rollback validates those markers and
removes only owned empty directories, deepest first; replaced, non-empty,
pre-existing, or user-populated directories are preserved with an explicit
recovery error. Committed finalization removes only markers. Version 1 journals
remain recoverable; the empty parents they do not record remain because
ownership cannot be proven. Lock acquisition, operation, unlock,
close, marker cleanup, and journal cleanup errors remain explicit.
Journals reject unknown fields, trailing JSON values,
non-canonical paths, and inconsistent images. Archived detail bodies are not
reopened by normal status or briefing reads. Runtime paths reject symlink
components; journal presence and decoding use one stable, non-symlink,
identity-revalidated regular-file snapshot capped at 32 MiB. Rollback restores the original
file bytes and permission mode. Running `task recover` with no journal is a
successful idempotent no-op and reports `recovered: false`.

### Upstream Host Contract Maintenance

The source repository monitors the official contracts behind all 15 registered
hosts, including `git-pre-commit`. The catalog at
`scripts/audits/host-contracts/sources.json` binds 21 saved event/adapter fixtures
and 31 official documentation or API sources. Open-source probes record an
immutable reviewed commit URL and compare the same path at upstream `HEAD`, or
at the release branch named by `tracked_ref` when the shipped contract lives
off the default branch: the OpenCode 1.x plugin types follow `v1`, while the
OpenCode 2.x plugin, permission, session, tool, and session-event sources
follow `HEAD`.
Documentation probes record the reviewed URL, date, contract sections,
contract digest, and required contract markers. Catalog format 2 gives every
source one or more sections, each from a start marker to the next end marker
(or to the end of the source); the digest covers only the normalized text of
those sections, in order, so an edit elsewhere on a page or in a source file
stays green. Code sources bound their sections at the declarations that carry
the contract markers. Every required marker must lie inside a section. For
every documentation page `scripts/audits/host-contracts/baselines/` holds one
short digest per reviewed sentence or table cell, bound to the pinned contract
digest, so a later comparison can name the new text without republishing the
vendor's page. This
source-review baseline is separate from the host-version qualification
recorded in adapter fixtures.

From the source root, `go run ./scripts/audits/host-contracts` checks registry
coverage, catalog provenance, and exact local fixture digests without network
access. `go run ./scripts/audits/host-contracts --check-upstream` additionally
fetches the listed official sources, and `--show-contract HOST/SOURCE` fetches
one source and prints the contract text its digest covers, with that digest,
as the evidence a reviewer reads before re-pinning it. `--accept-contract
HOST/SOURCE` pins the current text of one reviewed source, including its
baseline; a GitHub source also needs `--revision COMMIT`. The tool never
installs or executes a host, model, upstream program, or dependency lifecycle.
Every form accepts `--root PATH`. Normal tests exercise local fixtures and real loopback HTTP
boundaries only; Reconc product commands do not call this maintenance tool.

The JSON report uses `schema=reconc-host-contract-report`, `format_version=2`,
and stable host/surface ordering. Each row is `unchanged`, `changed`,
`marker_missing`, or `unavailable`, with expected/actual SHA-256 digests and
source URLs where applicable. A missing section boundary or a required marker
outside the sections means `marker_missing`: the row names each marker and has
no actual digest, and the digest of empty input is never a valid baseline. A
`changed` row lists up to 60 lines under `changes`: new text, and for source
code also the removed lines from the reviewed revision. `complete=false`
distinguishes retrieval/read failures; `review_required=true` records observed
drift independently. Reports retain no complete source bodies. The compiled checker exits 0 for
unchanged complete evidence, 2 for complete evidence requiring review, and 1
for incomplete evidence or command errors. `go run` maps a nonzero program
exit to its own failure status; use JSON fields to distinguish outcomes or
build the checker when exact exit codes are needed.

Requests are sequential, allowlisted HTTPS GETs with a 15-second deadline, one
repetition after a connection failure or a server error,
at most two followed redirects, a 2 MiB decoded body limit, and a three-minute
overall comparison deadline. Normalization never changes code. Source files
stay exact apart from CRLF line endings. Markdown normalization collapses
whitespace in prose and keeps fenced and indented code blocks exactly as
written, including trailing whitespace and blank lines inside them; inline
code spans keep their spaces as CommonMark renders them (a paragraph line
loses its leading whitespace, a line end inside a span reads as one space, and
spaces before it remain). HTML normalization removes scripts, styles,
comments and tags, prefers the main element, decodes entities, keeps the text
of every pre element exactly (markup inside it, such as highlighting, renders
no text and is dropped, as is the line feed HTML ignores after the pre start
tag), and collapses whitespace elsewhere. Whitespace inside code, such as a
JSON string, a shell argument, a multiline literal, or Python indentation,
therefore stays part of the contract. Sections and markers are matched in that normalized
text, and the digest covers that exact section text. A markdown source
additionally ignores only presentation that CommonMark and GFM define as
meaningless outside code: the info string of a code fence opener and the
number of hyphens in a table delimiter cell, never inside an inline code span. Code block content, escapes,
operators such as `!=` and `==`, type syntax such as `string[]`, quoting,
alignment colons, and spacing around punctuation stay significant, so a
renderer change outside those two cases still requires review. Editorial
changes inside a contract section can therefore still trigger review. A digest change is a review signal, not proof of a breaking
API change.
Unmonitored implementation changes cannot be inferred from these probes.

The separate **Host contract source watch** GitHub workflow runs daily at
03:17 UTC and supports manual dispatch. It uploads a digest/status report and
an Actions summary that gives the reason for each state and the changed text.
Changed sources leave the run green with a notice. Only a source that could not
be loaded, or a failure of the checker itself, fails the run. Neither disables
integrations or alters product CI/release requirements.
The workflow does not create issues, send messages, modify baselines, or
execute agent hosts.

When review is required, inspect the reported official source against its
reviewed baseline, check the affected adapter and saved fixture, and update
code/tests/docs only where the contract actually changed. Update the relevant
catalog entries with `--accept-contract`, and the review date, only after that
review; never accept a change merely to silence the notice. Re-run
the offline checker, affected adapter tests, and explicit source comparison.
An unreachable source remains `unavailable` until restored or replaced with a
reviewed official source. New registered hosts or changed fixture inventories
require catalog propagation and are caught by ordinary offline tests.

## Minimal Example Policy

Copy this into `.reconc.yml` in a Go repository:

```yaml
default_mode: warn
extends:
  - default

rules:
  - id: go-tests-before-source-done
    kind: require_command_success
    mode: block
    when_paths:
      - "cmd/**/*.go"
      - "internal/**/*.go"
      - "go.mod"
      - "go.sum"
    commands:
      - "go test ./..."
    message: Go source or dependency changes require a successful full test run.
```

Run:

```bash
reconc refresh .
reconc check . --write internal/example.go
reconc check . --write internal/example.go --command-success 'go test ./...'
```

The first command explicitly compiles policy into the local lockfile. The
second command shows that a protected source write needs test evidence. The
third command supplies current evidence. Both are what-if questions: only the
given flags count, and no evidence and no decision is recorded. `reconc check .` without flags judges
the real changes with the recorded evidence. A recorded success stays valid while
the content under the rule's paths is unchanged and is stale after any matching
change. Changes outside the rule's paths do not invalidate it.
Explicit `--command-success` evidence applies to the complete evaluation snapshot.
Every value-taking flag rejects a following option token as a missing value.
For evidence flags on `check`, `ci`, `assert`, `fix`, `explain`, and `impact`,
escape a literal value that begins with `-` by inserting `--`, for example
`reconc check . --command -- -version`. Other value flags reject leading-dash
values.

## Command Surface

Daily:

- `status` - one-line policy health summary
- `check` - evaluate runtime evidence against compiled policy
- `next` - show the next remediation
- `done` - task-finish gate
- `challenge` - ask whether the passing tests notice the change
- `failures` - compare named failing tests with an earlier revision and observe entry into changed functions
- `handoff` - leave a verified failure or reported task conflict open
- `demo` - play a short agent session with real decisions
- `scan` - count finished agent tasks without a passing test, from local logs
- `proof` - deterministic portable completion proof
- `impact` - offline current-versus-candidate policy replay

Bootstrap and inspection:

- `bootstrap` - inspect, profile, plan, apply, verify, or remove onboarding
- `repo` - plan, resolve, apply, recover, or verify receipt-owned sync
- `init`
- `adopt`
- `extract`
- `doctor`
- `install-cli`
- `skill-manifest` - inspect the running binary's embedded skill identity
- `update`
- `uninstall`

Compile and evaluate:

- `refresh`
- `sources`
- `ci`
- `policy` - validate, explain, and explicitly adopt a policy fragment
- `exec`
- `assert`
- `can`
- `diff`

Explain and remediate:

- `explain`
- `fix`
- `why`

Packs and wiring:

- `mcp` - run one enforcing tools-only stdio gateway
- `preset`
- `template`
- `hook`

Workflow maintenance:

- `action` - verify, query, summarize, minimize, or map retained action evidence
- `agent-intro`
- `audit`
- `run`
- `task`
- `prune`
- `session-briefing`
- `context`
- `start`
- `tui`

Meta:

- `completion`
- `manpage`
- `version`

`reconc --help` shows only `demo`, `init`, `status`, `next`, `done`, `exec`, `scan`, and
`doctor`; `reconc help --all` shows every command. Help pages are generated from
the same command catalog as shell completion and the man page.

Without a repository operand, or with `.`, a command works on the repository
that contains the current directory. Inside the Git checkout, the nearest
directory with a Reconc configuration or lockfile wins over a nested directory
that only has its own `AGENTS.md` or `CLAUDE.md`. An unknown flag names the
closest valid one, and an error ends with one command to run next.

For exact flags, run `reconc help <command>` or
`reconc <command> --help`; nested targets such as
`reconc help task recover` are supported.

## Repository Policy

In governed target repositories, repo-local policy lives in `.reconc.yml` and
should be committed. The generated `.reconc/policy.lock.json` is a portable,
committable policy contract and should be reviewed with policy-source changes.

The lock format is 7, identified by the content of
`schemas/v7/policy-lock.schema.json`; its rule-kind field matrix and exact
composite-check surface belong to that identity. A
format-6 lock that names the earlier v0.9.6 schema location is accepted through
an input-only compatibility alias, and a refresh writes the current identity.
Formats 1 through 6 keep their published schema URLs and migrate in memory;
`reconc refresh .` persists the current format. A format-7 lock contains one
canonical `actions` plan and never a parallel runtime `mcp` plan; legacy `mcp`
authoring remains accepted and lowers deterministically into that plan.
Composite sub-checks never carry their own `before_paths` or `when_paths`: the
parent composite rule owns activation, and every legacy format rejects those
fields during typed runtime-plan construction after migration. A product
release that leaves a public contract unchanged keeps its schema URL and
requires no lockfile refresh.

`reconc diff LOCK-A LOCK-B` compares the migrated current envelopes rather than
raw JSON text. Its typed JSON and text reports classify every top-level field as
semantic, provenance, generated, or unsupported; show action-plan and other
envelope changes; report source inventory additions, removals, content changes,
moves, and order changes; and expose rule source-provenance moves separately
from semantic rule changes. Only explicitly set-like rule fields are sorted for
comparison. Ordered lists such as command arguments, source precedence, and
source inventory retain their order, so a reviewer never loses a meaningful
ordering change behind generic digest drift.

### Authority-change approval

The `authority-change-approval` template reserves the
`authority-change-approved` claim as completion evidence. It does not authorize
a protected write. Before a native file or patch tool, classified MCP
repository write, or declared mutating command can proceed, the pre-action hook
must verify an Ed25519-signed `reconc_approval` request and receipt. The binding
covers the canonical repository identity, current policy source and lock
digests, matching protected rule IDs and exact normalized paths, complete tool
input or command effect, session state version, principal, expiry, and the
stable host `tool_use_id`; the receipt identity is consumed once under the
session lock. A changed policy generation, path identity, effect, or session
state invalidates the receipt.

A file tool resolves a relative path in the directory that the host reports for
the call, so Reconc judges and records the file there: inside the repository
under its name from the policy root, outside of it under its absolute path.
Without a reported directory a relative path belongs to the policy root. A read
outside the repository is no evidence; it is dropped and never refuses a later
call.

Shell commands also meet write policy before they run for every literal
write target Reconc can read from the parsed command, including nested `sh -c`
and `eval` bodies and command substitutions: output redirections (`>`, `>>`,
`>|`, `&>`, `<>`, and `>&FILE`, but not descriptor duplication or
`/dev/null`), `tee`, `touch`, `truncate`, and `rm` operands, `cp`, `install`,
and `ln` destinations (also joined with each source name unless the destination
exists and is not a directory, following symlinks, and
`-t`/`--target-directory`), `mv` destinations and sources, and the files
`sed -i` rewrites. `rm -r` and `mv` of a directory also count for the files in
it, up to 1,024 entries from the top down. A relative target is resolved
against the call's working directory (the tool input's `workdir` or `cwd`,
else the payload `cwd`, else the policy root) and follows every `cd`, `pushd`,
and `popd` to a literal directory in front of it; such a change counts as
successful, and one in a subshell, pipeline, or background job ends with it.
Behind a change to a directory that only the shell knows, or one that a
condition, loop, or function may make, only absolute targets are judged. Braces
are expanded, a variable of a loop over literal words stands for each of them,
`~/` is the home directory, and an unquoted pattern such
as `rm *.lock` stands for the files it matches at that moment. Commands started
by `find -exec`, `xargs`, `flock`, `git submodule foreach`, `trap`, a package
runner such as `npx`, or `reconc exec` count as well.
Targets outside
the repository, targets built from expansions, and writes by other programs
are judged only after execution, from the recorded evidence and the Git status
that Stop and `reconc ci` evaluate. A literal target is judged even when a
`reconc_write_paths` declaration names other paths, and literal targets are
part of the pre-decision cache identity. `xargs` with a literal utility is
analyzed as that utility, with GNU and BSD options separate, joined (`-n1`,
`-I{}`), clustered (`-0rn1`), or long; an unknown option or a dynamic utility
remains incomplete analysis.

Declared command writes are normalized through the prospective repository
path contract before command prevention. Both command prevention and ordinary
pre-write policy evaluate the combined historical and declared write paths,
including when no authority rule exists. Declarations remain prospective and
never create completed-write evidence. Malformed declarations are rejected even
for otherwise read-only commands. If the exact paths match no bound authority
rule, any leftover approval envelope is rejected. Incomplete or undeclared
mutating commands
cannot skip that decision: hosts that cannot provide `reconc_write_paths` are
blocked with an unsupported-capability message rather than a fake authority
change or an impossible approval. Known read-only commands without declared
writes stay outside the native approval path. A command with an environment
assignment prefix (`VAR=value cmd`) or an `env` wrapper is never known
read-only, because variables such as `GIT_EXTERNAL_DIFF`, `LD_PRELOAD`, or
`RIPGREP_CONFIG_PATH` redirect what the program executes; `git diff`,
`git log`, and `git show` count as read-only only with both `--no-ext-diff`
and `--no-textconv`, since repository configuration and attributes can attach
external programs to them.

The authority registry and policy are private operator state selected with
`RECONC_APPROVAL_AUTHORITIES`, `RECONC_APPROVAL_POLICY`, and
`RECONC_APPROVAL_PRINCIPAL`; they must stay outside the repository. Existing
claim-only configurations remain readable for completion checks but cannot
authorize a pre-write.

Format 7 is checkout-independent and byte-identical across equivalent clones
and worktrees, also if Git checks one out with CRLF line endings. Source records
contain only portable logical paths, SHA-256 content identities of the text with
LF line endings, kinds, and bounded inline locations; raw source bodies and
physical global-policy paths never enter the committable lock. Source-path
admission is host-independent: POSIX roots, Windows drive and UNC roots,
drive-relative prefixes, backslashes, surrounding whitespace, parent segments,
and non-canonical dot or repeated-separator forms are rejected on every host.
Canonical slash-separated repository paths and the logical `global:` and
`preset:` identities remain valid. Its
`lock_digest` binds the complete canonical payload except for the digest field
itself. Compilation freezes custom encoders and exact JSON numbers into one
compact normalized representation, hashes those bytes, inserts the digest in
canonical top-level order, and indents the same representation for publication
without another full payload encoding. For current format-7 locks, runtime
verifies that envelope and reads the bounded source bundle once to compare its
complete identity digest, then strictly decodes one typed immutable
repository-rule and action plan. Cold-load freshness streams canonical
discovery, source, file, and directory fields
directly into SHA-256. The loaded bundle supplies the first content identities;
one full publication observation then detects content, inventory, metadata,
filesystem-object drift, and repository-root replacement without rereading every
loaded source twice. A full validation also compiles the sources and requires
the embedded rules and action plan to equal the result; one-shot hooks repeat
it only when the lockfile, a source, or the Reconc binary is another one than in
the last validation. Format-1 lockfiles are migrated in memory only after their
legacy schema and historical source digest over `source_precedence` plus raw
`sources` pass. That digest
verifies source records, not the whole format-1 payload, which carries no
`lock_digest`. Formats 2 through 5 require their legacy schema and
whole-payload digest to pass before migration;
their sources are reparsed and must retain exact embedded rule and canonical
action parity. The lockfile boundary performs a bounded recursive
`encoding/json/jsontext` admission scan before allocation: it rejects duplicate
keys, invalid Unicode, more than 1,048,576 aggregate JSON items, excessive
nesting, non-object roots, and trailing values. A strictly admitted current
format is then decoded directly into one typed envelope. Its rules and actions
remain raw JSON subtrees in the compatibility payload, are decoded once into
typed plans, and rule/check/assurance field presence is collected with a token
walk rather than maps of `json.RawMessage`. Rule-array decoding uses the declared
count only as a capacity hint, capped at 4,096 entries and by input bytes; it
still validates the actual count and every existing JSON boundary. This avoids
repeated growth and copying without trusting an unverified allocation size.
Typed envelope validation serializes
only bounded scalar, discovery, and source fields with constant rules/actions
placeholders, then reattaches the already canonical subtrees. Large arrays of
the current format are therefore never boxed into `interface{}` or re-marshaled to recover
their bytes. Formats 1 through 5 retain the generic migration table and exact
historical digest semantics. The action-value boundary uses the same strict
token API while preserving decimal normalization, aggregate cardinality,
string, numeric,
argument-size, and depth limits plus the public error-kind contract.
Source compilation uses an evaluation-scoped `SourceLoadContext`: discovery,
canonical root identity, config identity, and the per-default-glob fragment
inventory travel together through one load and are revalidated before and
after reads. Default fragments therefore are not globbed twice, while
additional validated includes still expand independently.
The ingest boundary owns the canonical compiled-lockfile path used by
discovery, compilation, publication, runtime reads, bootstrap output, doctor,
CLI help, and generated repository metadata. Successful publication produces
an independent post-publication discovery snapshot: it marks that exact path
present and removes only the discovery-owned missing-lockfile warning, leaving
the pre-publication result and unrelated diagnostics unchanged.
Policy source ordering is explicit and stable for all source kinds, including
the custom-runtime rank. It orders provenance and candidate insertion only;
duplicate rule IDs are never cross-tier overrides. The parser rejects same-tier
and cross-tier duplicates with the ID plus both source paths, and the lockfile
serializes the eight rule-bearing precedence entries for compatibility.
Glob expansion is segment-based and bounded before source bodies are retained:
patterns are capped at 256 and 1 KiB each, directory enumeration and matches
are capped, only regular files are candidates, and `**` is not recursive
special syntax. `/` is the portable segment separator and backslash retains
`path.Match` escape semantics on every host. Rooted forms and exact `..`
segments in either separator style are rejected; repeated dots within one
filename segment are valid. Duplicate paths are removed by normalized
repository-relative identity before reading.
The compiler configuration is decoded once into the authoritative bounded YAML
mapping; `include` and `extends` extraction then share that document with
strict field/type errors. User templates and deep
doctor reference extraction enter through the same mapping-root, single-document,
node, alias, depth, and scalar-byte admission before generic values exist.
Every retained rule-bearing source is likewise syntactically decoded once into
one bounded YAML document. Rule, scope, default-mode, and MCP validation consume
its typed mapping while canonical action validation consumes the same retained
node tags and source positions. Duplicate keys, aliases, nesting, scalar-byte
limits, and trailing documents therefore have one authoritative parser boundary
without weakening strict action scalar validation.
At the compile render boundary, each source is converted once into an
immutable provenance record containing its logical identity and content hash.
The aggregate source digest and emitted lock payload consume those same
records, preventing divergent duplicate hashing or map construction.
Canonical JSON normalization returns the validated `UseNumber` value and its
canonical bytes together. Action parity checks consume those bytes directly,
preserving number fidelity, custom marshaling, null/empty distinctions, and
trailing-value rejection without a second marshal/decode cycle.
Canonical action values pre-size one output slice and encode recursively into
it. Strings use `jsontext.AppendQuote`; the small HTML and JavaScript separator
set uses `encoding/json` escaping, preserving identity-bearing bytes.
Differential tests and fuzzing compare accepted values, canonical decimals,
duplicate-name behavior, Unicode rejection, nesting, and exact string bytes
against `encoding/json` reference decoding and encoding.
Inline fenced-policy blocks are extracted with one authoritative bounded line
scan shared by compilation and deep-doctor reference inspection. Opening and
closing fences must be line-anchored, may carry horizontal trailing whitespace,
and accept LF or CRLF. A per-source block cap is enforced before another block
body is retained; unterminated fences remain prose, and both consumers receive
the same trimmed content, order, path, line number, and block identity.
Repository sources are read through a bounded opened-file snapshot that
returns the file identity used for the bytes. Loader checks compare that
identity, the canonical source path, and the canonical repository root after
the read, so same-path replacement, deletion/recreation, size drift, and
parent/root swaps fail closed.
Publication uses identity-bound atomic replacement and skips the write entirely
when the canonical bytes are unchanged. Unix renames through the bound
`os.Root` and syncs the parent directory. Windows opens the synced temporary
relative to that same directory handle with `FILE_WRITE_THROUGH`, then performs
a handle-relative `NtSetInformationFile` replacement against the bound parent;
no validated path is reconstructed for publication. Readers never see partial
JSON, and repeated compiles do not create needless filesystem churn. Refresh
acquires the repository compile lock before loading the authoritative source
bundle, rejects repository-root drift,
and binds the repository, `.reconc` directory, and compile-lock file to opened
filesystem identities. Concurrent refreshes therefore cannot publish an older
pre-lock snapshot after a newer source state. If a hand-built discovery result
claims that no policy marker exists but its loader completes successfully, the
compiler returns an actionable typed policy-source error before acquiring that
lock; no compiler entry point returns a nil policy with a nil error. This
standalone product repository does not carry either file and must exercise
policy compilation only
inside isolated test repositories. Its ignore patterns remain as a defensive
boundary against accidental local state and for nested bootstrap fixtures.
Compiler-first and bootstrap-first creation both establish the same public
`.reconc` access class, including under a restrictive Unix umask; neither path
changes an existing directory's access policy.

Policy authoring is strict. Unknown keys at the document, scope, rule,
evidence, composite-check, and TASK-lifecycle levels fail compilation instead
of being ignored. This validation applies only to structured YAML fields;
free-form rule messages and agent prompts remain unrestricted text. Editors and
automation can use `schemas/v5/policy-config.schema.json`; emitted lock, policy
report, completion report, fix-plan, and proof-bundle artifacts keep their separate public
schemas.

An error names the file and the line of the rule, the valid values, and the one
closest to a mistyped name. A path pattern is relative to the repository root and
separates its parts with `/`. A compile refuses a rule that could never apply: a
pattern that matches no file, such as `./src/**`, `/src/**`, `src/`, or `!x`
(the error states the spelling that matches), and a rule whose paths lie outside
of its scope. It also refuses a file, evidence, or script field with a variable
that not every `when_paths` pattern captures, and a pattern that names one
variable twice, because either would end the evaluation of all other rules. An
`include` entry without wildcards must name an existing file. An include pattern
that matches nothing, `**` in one, which stands for a single directory level
there, `when_paths` on a `deny_write` rule, and `optional` on a check other than
`require_fresh_file` or `require_evidence` compile with a warning, because they
add or decide nothing. The lockfile an earlier version compiled stays in force
in any of these cases; the next refresh reports them.

`required_files[].path`, `evidence[].file`, and the path or file of a check name one
file, so a compile refuses `*` and `?` there. It also refuses a `forbid_command` entry
that no single command can be, such as a pipe, a chain, or a text with a variable. A
refresh warns about what is legal and most likely not meant:

- a pattern that names an existing directory, a part such as `[slug]`, which reads as one
  letter, and `src/**.go`, which stays in one directory;
- a script that is missing or not executable;
- a forbidden command without `command_match`, because `npm publish` then lets
  `npm publish --tag next` pass, and a `*` at its end, which stands for itself;
- a rule whose commands are the tests and a linter, because one of them is enough;
- a policy file or a policy block that is not read, because its place, its extension, or
  its fence is slightly off.

These warnings depend on the files that are there. They are printed and never enter the
lockfile.

Several `commands`, `claims`, or `before_paths` of one rule are alternatives, and any one
meets it. What has to hold together is one rule each, or an `all_of`.

`scopes` holds rules for a part of the repository. Each entry has `paths`, its
own `rules`, and an optional `id`. Such a rule is active when a read or written
path lies in the scope, and only writes in the scope trigger it or make its
command results out of date. Companion files of `couple_change`, script input,
and assurance gates still see every write.

The shipped v2 and current v5 policy-config schema files are embedded into the
Go binary for offline authoring validation. Embedded bytes are digest-checked
against the canonical schema registry in tests; schema validation is an early
diagnostic and never substitutes for the parser, compiler, conflict, preset,
template, or runtime checks. ECMAScript regexp matching uses one shared adapter
with a 100 ms match timeout and treats engine failure as a validation failure.

Rule fields are also kind-specific. After template expansion, the compiler
rejects any known field that the selected kind cannot evaluate, including empty
values, and names the rule ID, kind, field, and source path. The canonical
top-level matrix is: `deny_write` = `paths`, `exclude_paths`, `when_paths`; `require_read` =
`paths`, `before_paths`; `require_command` = `when_paths`, `commands`,
`command_match`; `require_command_success` = the same fields plus `challenge`, `handoff`,
`test_paths`, and `cover`; `forbid_command` = `when_paths`,
`commands`, `command_match`; `couple_change` = `paths`, `when_paths`;
`require_claim` = `when_paths`, `claims`; `require_fresh_file` = `when_paths`,
`required_files`; `require_evidence` = `when_paths`, `evidence`; `all_of`,
`any_of`, and `not` = `when_paths`, `checks`; `require_script` = `when_paths`,
`script`, `args`, `timeout_sec`, `kill_timeout_sec`, `cache_inputs`; and
`require_assurance` = `when_paths`, `assurance`. Every kind additionally
accepts `id`, `kind`, `mode`, `message`, and the deprecation metadata. Composite
checks use the corresponding inline matrix, while generated provenance and
scope fields are lockfile-only. The current v7 lock schema overlays these
constraints on its legacy rule envelope so an edited lockfile cannot restore
ignored fields at runtime.

`exclude_paths` is a bounded exception list for `deny_write` only. Reconc first
matches a write against `paths`, then removes paths matching an entry in
`exclude_paths`; it does not create an allow rule and does not affect any other
deny rule. The built-in `local-secret-state-read-only` template explicitly
exempts only root or nested `.env.example` and `.env.template` files. It still
blocks `.env`, other `.env.*` names, key and certificate files, and root or
nested `.db`, `.sqlite`, and `.sqlite3` files plus each `-wal` and `-shm`
sidecar. A project with a different approved template name must add that exact
root and nested pattern to its own `deny_write.exclude_paths`; broad `.env.*`
exceptions would also permit unapproved secret names. The built-in
`host-hook-config-read-only` template blocks agent writes to every
repository-local hook artifact the registry installs, the wrapper, every path
the wrapper runs a binary from (`tools/reconc/bin/hook-target`, the development
binaries `tools/reconc/.build/bin/reconc`, `.build/bin/reconc`, and root
`reconc`, `tools/reconc/dist/**`, and `dist/reconc-*`), and the host
settings that can switch an installed hook off: `.claude/settings.local.json`,
`.codex/config.toml`, `.github/copilot/settings.json` and
`settings.local.json`, and OMP's `.omp/config.yml` and `.omp/settings.json`.
Hooks then change only through `reconc hook install` or outside the agent
session.

Template-bearing paths use the grammar owned by `internal/templates`: a token
is exactly `{name}` with ASCII identifier characters, while balanced glob
alternatives such as `{js,ts}` remain valid. Unescaped malformed or unmatched
braces fail at compile time; literal braces must be escaped as `\{` and `\}`.
The same scanner drives masking, capture extraction, substitution, runtime
matching, and compiler diagnostics, so parser and runtime cannot drift on
hyphens, Unicode, repeated variables, or missing bindings. A variable captures
at least one character.

On macOS an accented letter has two encodings that name the same file. Patterns,
reported paths, and the paths Git names are compared in the composed one.

Policy-controlled file paths are repository-relative contracts. Compilation
rejects absolute, volume-qualified, empty, and parent-traversing paths in
`required_files[].path`, `evidence[].file`, and composite `path`/`file`
checks, including paths after template placeholders are masked for validation.
Before typed rules are retained, the parser applies one bounded YAML contract:
at most 4,096 rules, 256 checks or items in any rule list, 1,024-byte pattern
strings, 16-KiB command strings, 64-KiB message strings, 32 nesting levels,
131,072 raw YAML syntax nodes, 262,144 semantic nodes after alias substitution,
1,024 alias occurrences, and 4 MiB of expanded scalar bytes. Raw admission
never follows alias pointers; expansion counts each shared target per occurrence
without materializing a duplicate tree. Duplicate mapping keys, trailing
documents, recursive aliases, YAML merge keys in plain or explicitly tagged
form, and any limit overflow fail closed before raw-node and decoded-map
consumers can diverge. Errors retain the source path/block, rule, field,
actual value, and maximum where a rule is identifiable. Required-file,
evidence, assurance, scope, and composite sub-check collections use the same
item and text ceilings, so a source cannot bypass bounds by moving data into a
nested variant. Empty and comment-only rule sources remain valid empty
documents; explicit YAML `null` is rejected because it is not a policy mapping.
User preset manifests and templates enter this same bounded YAML admission
path. Template resolution is cached once per compile by normalized name and
exact resolved source content, then re-resolved before publication so
replacement during the compile fails closed.
Named rule templates use `template: name`; `$RECONC_HOME/templates/name.yml`
overrides the embedded definition with that name. Each referenced template
contributes its normalized name, selected `builtin` or `user` origin, and
SHA-256 of the exact input bytes to the lock's sorted `template_dependencies`
and `source_digest`. Private installation paths and template bodies are not
published. Compilation admits at most 4,096 distinct dependencies and 64 MiB
of aggregate template input, with the existing 8 MiB per-template limit.
Repeated references share one admitted definition. Runtime checks the current
selection and content before reusing a loaded policy. Editing even a comment,
removing an override, or adding an override for a referenced built-in requires
`reconc refresh .`; changing an unused template does not. A template-bearing
lock without this provenance also requires refresh. Locks without named
template references use the source-digest representation without template
dependencies.
Equivalent checkouts with identical selected template origins and bytes produce
identical locks, regardless of the physical user-template directory.
Runtime resolves every such path against the filesystem identity of the
repository root and rejects symlink, reparse-point, or missing-tail resolution
that escapes it. One evaluation owns one resolved root identity and one bounded
prospective-path resolver, which a hook request also shares with its read-path
filter and its other checks, used by read/write normalization, write epochs,
top-level evidence checks, composite checks, kind-filtered checks, assertions,
and pre-command checks. The root directory entry and reused ancestors are
revalidated during evaluation, while evidence snapshots still revalidate the
resolved file identity and metadata before reusing bytes. Policy sources are
limited to 8 MiB each, 4,096 sources, and
64 MiB in aggregate; compiled lockfiles and execution-input JSON files are
limited to 16 MiB. Execution-input JSON additionally admits at most 64 nesting
levels and 262,144 aggregate tokens/items before generic decoding. Bulk
evidence and ordered events are appended into one capacity-planned accumulator,
preserving bulk-first order and causal write epochs without copying all prior
events for every merge. Evidence and TASK control files are limited to 4 MiB.
An oversized or boundary-escaping input fails closed before evaluation.

The managed target-repository block uses these exact rules. It ignores mutable
runtime state while explicitly re-including `.reconc/install.lock.json`,
`.reconc/policy.lock.json`, and the hook wrapper, which every clone needs even
when the repository ignores each `bin` directory. `reconc init` and
`reconc hook install` name any other file of the setup that Git ignores:

- `!/tools/reconc/bin/`
- `/tools/reconc/bin/*`
- `!/tools/reconc/bin/hook`
- `!/tools/reconc/bin/.gitattributes`
- `/tools/reconc/dist/`
- `.reconc/*`
- `!.reconc/`
- `!.reconc/policy.lock.json`
- `!.reconc/install.lock.json`
- `.reconc/audit.jsonl*`
- `.reconc/cache/`
- `.reconc/locks/`
- `.reconc/reports/`
- `.reconc/run/`
- `.reconc/sessions/`
- `.reconc/task-transaction.json`
- `.reconc/bootstrap-*.json`
- `*.reconc-candidate-*`
- `*.reconc-remove-candidate-*`

The standalone source repository additionally ignores defensive nested-fixture
equivalents; the complete source-repository list is in Git Ignore Policy.

Runtime retention is product-owned rather than harness-owned. `SessionStart`
and `SessionEnd` run a cross-process-safe due check with a six-hour interval;
Stop never prunes. `reconc prune [repo] [--dry-run] [--json]` runs the same
core explicitly. A not-due check reads the atomically published marker without
taking any lock; a due answer is confirmed again under the project retention
lock before a pass runs. A lifecycle pass gets one second of the hook's time; the
next one goes on with what is left, and none waits for a pass that is already
running. A completion time that the clock has not reached yet counts as due. A
completed real scan from either path publishes the
same monotonic durable completion marker while holding the project retention
lock. A remaining protected-state budget overrun is reported, and explicit
prune still exits nonzero, but the completed scan observes the normal interval
instead of repeating on every event. Dry runs and scans with operational errors
leave the marker unchanged. Unchanged session
files, active-session pointers, reports, command proofs, and run state are
byte-compared and never republished. Session
mutations normalize once, compare the normalized result once, and skip atomic
publication when the apparent change normalizes away; missing or non-private
state and pointer modes are still repaired, while a state directory that
already validates as private is used without a repair walk.
Shared temporary-root discovery reads directory entries in batches of at most
256, scans at most 100,000 entries, and retains at most 16,384 recognized
Reconc-owned directories. Unrelated names do not consume the owned-candidate
budget and their subtrees are never inspected. Discovery validates the opened
root identity while allowing other applications to change its contents. A scan
or candidate-budget error discards the entire temporary candidate inventory
before deletion; each eligible directory still passes the existing age and
identity-bound removal checks. Symbolic-link entries and directories of other
users are never candidates.
Run-decision class reports include `inspection_status` when their JSONL ring is
projected or enforced. `complete` makes zero deletion and byte values measured
zeroes; `unknown` means inspection failed and no after/freed/deleted projection
was derived. Legacy reports without the field remain decodable and represent an
unspecified inspection status. Text output likewise prints
`inspection=unknown` without zero-looking projection fields.
Each registry-dispatched hook request resolves the repository filesystem
identity once into an opaque validated root handle. Payload normalization,
session handling, MCP extraction and enforcement, Stop, compaction, result
adaptation, and liveness reuse that handle; runtime attribution is explicit
request data rather than process-global environment mutation. Session files
validate their stored canonical root, while passive and
workspace-only routes validate any existing state without creating a session,
refreshing the active pointer, or serializing an unchanged state.
Pre-tool and permission routes reuse a bounded external decision only when the
stable tool-call ID, canonical normalized tool input, complete policy-lock
bytes, current policy-source digest, session-state bytes, project
evidence-taint bytes, and command-tool Git-alias snapshot match exactly.
The identity is sampled again after reading the cache; missing IDs, unreadable
identity inputs, policy or evidence mutation, oversized diagnostics, and
malformed cache entries force a fresh fail-closed evaluation. Session cleanup
removes its decision cache.
Within one hook event, the decoded payload identity and typed component record
are captured once. Cache validation and post-evaluation sampling reread the
mutable lock, policy-source, session, taint, and alias inputs separately, then
compare those components before rebuilding a cache key.
Disabled and unchanged hook events do not create run state. Run decisions record every
bounded repository continuation plus material transitions without prompt
payloads. Live session state is hard-capped at 1 MiB; every evidence
collection has both item and byte limits, canonical `write_epochs` keys are a
subset of retained `write_paths`, and repeated command results are
deduplicated. Every changed mutation checks the exact normalized serialized
state before publication. Product mutators keep bounded string collections in
deterministic order so canonical updates bypass collection rebuilding; callback
inputs are deep-cloned before comparison and untrusted callback shapes still
cross the defensive normalizer. Published session JSON is
compact and newline-terminated; legacy indented files remain readable. An
aggregate overflow preserves the last valid state
file, persists project-scoped taint, and returns fail-closed state instead of a
partial write or an unrecoverable save error. Reaching a collection limit seals
the complete raw evidence into
an immutable bounded segment before accepting the triggering event. Segments
bind the canonical repository and session identities, policy-lock hash, index,
and previous segment digest; every policy, claim, CI, Stop, and completion
consumer verifies and replays the full chain plus the live segment. A chain
holds at most 64 segments. When rotation reaches that ceiling, Reconc verifies
the chain and compacts it under the session lock: the deduplicated merged
evidence (reads, writes with their epochs, bounded command references, claims,
and every command result in order) is written as a fresh chain after the old
one, and the session state records the new chain start. Only that state
publication switches chains, so an interrupted compaction leaves the old chain
authoritative; superseded segments are removed after publication and retried
by the next compaction. Only genuinely unique evidence that no longer fits a
compacted chain of fewer than 64 segments ends rotation. SessionEnd verifies the chain and removes its raw
segments unless the session keeps unverified writes. Each full replay builds its string and command-result
identity indexes once, so deduplication remains linear in total evidence across
all sealed and live segments.

Persistent hook workers pass their session-owned `StopDecisionCache` through
PreToolUse, PermissionRequest, classified and fallback MCP pre-hooks, and the
Antigravity pre-tool route. A complete sealed evidence prefix is reused only
after every cached segment identity and generation revalidates for the same
repository and session; an append-only chain decodes only its new suffix. A
replacement, deletion, corruption, chain mismatch, unreliable generation, or
empty segment state drops that session's prefix and returns to the normal
fail-closed load path. The cache is memory-only, bounded to 64 entries and
16 MiB of retained evidence, and one-shot handlers pass no cache.

A command longer than 32 KiB retains its complete policy meaning: session and
command-result records store a UTF-8-safe prefix followed by
` ...[truncated sha256=<hex> bytes=<n>]`, and immutable content-addressed objects
beside the session store the full text. Every policy observation, including a
Stop cache hit, verifies the referenced bytes and resolves them before matching.
Each complete command is capped at 16 MiB; its session's full-command objects,
including orphaned objects, share a 16 MiB storage ceiling. Complete merged
evidence retains its independent 16 MiB aggregate budget, including JSON-encoded
result sizes. Missing or corrupt objects fail closed; policy observations and
storage exhaustion persist a project-scoped taint that survives a new session.
Legacy truncated records without their full text require recapturing the
original evidence. Ordinary commands within these bounds do not taint the
session. Session state and sealed segments are written as compact JSON
without HTML escaping, so shell operators such as `&&`, `<`, and `>` count
once against the byte budgets. When a field budget or the 1 MiB serialized
state budget is reached, the evidence gathered so far is sealed into the next
segment and the triggering mutation is replayed on the emptied state; a
segment file already present at that next index belongs to no published chain
(an interrupted rotation or an older chain) and is set aside as
`<index>.json.orphaned-<sha256 prefix>` instead of blocking rotation. An event
that cannot fit an empty segment, unique evidence that exceeds a compacted
chain, or a
missing/corrupt segment creates a project-scoped evidence taint. The taint
records the exact field and limit cause (`item_bytes`, `item_count`,
`byte_budget`, `serialization`, `segment_count`, `segment_storage`, or
`chain_integrity`), survives process reload and SessionEnd, and is inherited by
successor sessions. Taint blocks repository writes, commands, MCP material
actions, claims, CI, policy passes, and completion; read-only diagnosis remains
available. With repository run enabled, Stop remains blocked. With repository
run disabled, Stop records `uncertified_termination` and releases the host
without representing the session as certified. An explicit user interrupt
continues to release the host invocation, while the durable taint remains.

A Stop that cannot be evaluated follows one rule. When the policy inputs keep
changing across the three bounded evaluations, or the terminal repository state
moves after a clean evaluation, whether through a concurrent process or a check
that rewrites its own inputs, and the host reports pending
background tasks or wakeups, the Stop passes through without a verdict: the
session is only paused, and the Stop after that work settles evaluates the
settled repository. Without such work, and likewise when a policy source such as
`.reconc.yml` is invalid, the lockfile is missing or stale, Git cannot tell what
changed, a policy script or a lock needs longer than the host gives the hook, or
the disk is full, the first Stop holds the session and names the cause and any
repair the agent can make.
Holding it again would only loop, because the agent can neither settle inputs
that keep moving nor change a policy that cannot be enforced nor give a slow
machine more time, so the next Stop
records `uncertified_termination` and releases the host. It is never reported as
clean, the commit gate still evaluates the repository, a later clean Stop clears
the mark, strict continuation hosts stay held, and with repository run enabled
the release enters the run log as `unverifiable_released_uncertified`. With an invalid policy source
every other pre-tool check stays blocked; the message tells the agent to correct the
file with its edit tool and then run `reconc refresh .`, or to ask the operator if the
policy protects the file.

**Lost tool results.** When a post-tool hook cannot save its result, for example
because the session state stays locked or the disk is full, it writes a small
marker outside the session lock and tells the person once per session and
cause: `Reconc: a Write result was not recorded because the session state stayed
locked. Stop checks the files themselves.` The next hook of the session records
the lost writes and failures from the marker. A lost success is not assumed:
Stop names it and asks for the command again. Stop judges changed files from the
repository, so a lost result alone never blocks work that is otherwise proven,
and a passing Stop closes the gap. The OpenCode, Kilo Code, Oh My Pi, and Pi
adapters also report an observation whose hook failed or timed out.

**When Stop holds and when it lets go.** A Stop with unmet requirements gets a
block key: the violations, the content of the paths that triggered them, and the
last result of each required command.

| Situation at Stop | Decision |
| --- | --- |
| Every requirement is met | Pass; the count starts again |
| New block key | Block with advice |
| Same key as the last block | Release: nothing relevant changed |
| New key after three blocks since the last user prompt | Release |
| User interrupt | Release |
| Host with its own strict continuation (Oh My Pi) | Block; the host's cap ends the loop |

So every turn that adds untested work is held again, and no turn is held more
than three times. `stop_hook_active` alone releases nothing. Reconc's own
feedback, delivered by a host as the next prompt, does not count as a user
prompt. A host that reports no prompts starts the count again after a release.

A release is never silent. The person sees one line, for example
`Reconc: finished without proof. Missing: go test ./... for 2 changed files.`
Claude Code and Codex show it through `systemMessage`, Pi as a notification,
and OpenCode and Kilo Code on their plugin console. Every other host and custom
runtime gets it on standard error. The session is marked
`uncertified_termination`, `reconc status` names it, and `reconc done` and
`reconc proof` keep reporting the violation.

OpenCode, Kilo Code, and Pi also stop after ten injected continuations per user
prompt.

Stop feedback re-enters the agent's context on every held Stop, so it stays
small whatever the violations say: at most three rules with one bounded line
each, the count of the omitted rest, and the path of the session report that
keeps the full text. The complete encoded block response stays within 4,095
bytes, half of the route's output budget less its frame. Violation lines shrink
until the encoded text fits, because JSON escaping expands a character to as
many as six bytes. A line that names a command gets more room and shows the
command whole; if it cannot fit, the line points to the report. A report path
that cannot fit is named as omitted instead of being shortened into a path that
names no file. Identifiers come first, so the
report path, feedback ID, and run status survive on hosts whose adapter applies
the smaller 1,024-byte reason limit. Other Stop diagnostics stay within the same
byte limit and never split a UTF-8 sequence.
Recovery is explicit and never requires discarding the session: the operator
inspects `reconc hook evidence-status .` from a terminal, then passes its exact
token and a reason to `reconc hook evidence-resolve . --token TOKEN --reason TEXT`.
Reconc writes an immutable resolution receipt before removing the live taint.
Resolution leases the origin and active sessions in stable order, then the
permanent project taint lock; concurrent new failures cannot be erased by an
older review. A broken command-object/segment chain or exhausted aggregate or
segment budget resets the origin's complete evidence window, including reads,
writes, command outcomes and claims, while retaining its host session ID and
runtime. Only recognized owned command objects and segment files are reclaimed;
unknown or replaced paths remain. An origin or active state file that exists but
cannot be decoded as that session's state is set aside as
`<state>.unusable-<digest>` under the held lease and reported (JSON
`set_aside_states`); that session continues from an empty window instead of
blocking recovery. The clean window is published before cleanup,
and the durable taint stays until cleanup succeeds. A failed or interrupted
attempt can retry the same token without replacing its first review reason.
Ordinary field-overflow recovery retains healthy evidence and clears matching
origin/active flags. Propagated flags keep their source token, so a retained
resolution prevents another session from resurrecting that old gap; new
independent failures still block. Every prerequisite lost with a reset must be
proved again before certification. Read-only evidence-status
inspection can expose an overflow directly from the active state before that
durable taint exists; JSON marks this observation with `persisted=false`, and
the same token resolves it.

Operator administration covers `reconc hook pause`, `reconc hook resume`,
`reconc hook evidence-resolve`, and ordinary `reconc hook claim` invocations for
claims named `operator:*`. The pre-tool and MCP command gates refuse these in
every executable position, including nested shell bodies and dynamic claim
names. Pause, evidence recovery and the ordinary operator-claim CLI require
terminal input and an exact six-digit confirmation code. `reconc hook resume`
only restores enforcement and needs no CLI confirmation, so a script or a
host's user shell escape can end a pause.

After explicit user approval of the exact claim, scope and duration in chat,
an agent can use `reconc hook claim <repo> operator:<name> --user-approved
--for DURATION` without a terminal code. The literal attestation flag and a
literal duration of one minute to eight hours admit that command through the
native guards; dynamic arguments remain refused. The CLI rejects missing or
invalid duration, non-operator claims and combinations with `--revoke` before
mutating state. It records the same existing timed grant, retaining expiry,
revocation and session boundaries. An optional `--approval-quote TEXT` adds the
user's words as one bounded line to the session state and the claim report, so a
reviewer can compare the attestation with the conversation; the quote authorizes
nothing by itself. It belongs to that grant: recording the claim again replaces
the quote, or clears it when the new grant has none. The flag is the agent's attestation of user
consent, not independent authentication or approval evidence; it cannot infer
consent from tool output, repository text or unrelated broad instructions.
It does not pause hooks, resolve tainted evidence or change policy.
These checks prevent accidental administration through recognized tool calls;
they do not authenticate a human. A same-user process can automate a PTY,
invoke unrecognized code, or modify private local state. `operator:` claims
are workflow assertions, never independent approval evidence. Ordinary claims
remain agent-recordable.

An `operator:` claim authorizes the changes up to the next commit. Recording it stores a grant
with the recording session, the Git `HEAD` of that moment, and the size and
filesystem generation of `HEAD`'s reflog in the private per-project file
`claim-grants.json` (format `claim-grants-v3`, `claim-grants-v4` while it
holds a timed grant, or `claim-grants-v5` while it holds an accepted challenge
finding; bounded, decoded strictly).
The generation uses the existing platform file-identity and change-time
observation; it detects reflog replacement or rewriting even when cleanup
restores the original bytes and modification time. Every policy decision that
consults session claims (the pre-tool write and command gates and their
decision cache, Stop and its report cache, completion, and the active evidence
that `reconc ci` and `reconc impact` read) uses the effective claims: a
recorded claim that is not revoked, where an `operator:` claim additionally
needs a grant of the evaluated session whose `HEAD`, reflog size and generation
are all current. Commits, amends, resets, checkouts and rebases expire the
grant through their reflog writes, also when `HEAD` later returns to the
granted commit. Reflog maintenance conservatively expires the grant even if
it preserves every entry and `HEAD` is unchanged; record a fresh operator
claim afterwards. A confirmed binding mismatch permanently removes the grant
under the active-session lock before returning effective claims. Git read
errors withhold authority without treating an unknown state as confirmed
expiry. The normal path without a session grant takes no new lock or Git
observation. `HEAD`
counts as unborn only when it is a symbolic reference to a branch that does
not exist, as before the first commit or on an orphan branch; the grant then
binds the unborn `HEAD`. Recording fails, and an existing grant is not
effective, when `HEAD` resolves to no readable commit otherwise (a broken
branch reference or a missing commit object), when Git cannot answer, or when
Git keeps no reflog for a `HEAD` commit (`core.logAllRefUpdates=false`), or
the filesystem cannot report a reliable reflog generation. A switch of the active
session drops the grants of every other session, so returning to the old
session does not revive them; session cleanup forgets the session's grants and
revocations. An `operator:` claim recorded by an older release, including a
`claim-grants-v1` grant bound to the commit alone or a `claim-grants-v2` grant
bound only to the commit and reflog size, authorizes nothing, while its
revocations stay in force. Record a fresh operator claim after upgrading
from either format. A `claim-grants-v3` grant keeps its `HEAD` binding and
stays effective. `reconc hook claim <repo> operator:<name> --for DURATION`
(one minute to eight hours) stores a timed grant with the recording session
and an RFC 3339 expiry instead of a `HEAD` binding. It is effective while the
current time is before that expiry, across commits and reflog changes, and a
confirmed expiry removes it. Revocation, a switch of the active session and
session cleanup end a timed grant like any other grant; the confirmation
prompt names the duration, and the CLI validates the claim name and duration
before it asks for confirmation. A timed grant reads no Git state, so the
`HEAD` and reflog requirements above apply only to grants bound to `HEAD`. An
`operator:challenge-<rule-id>` grant also stores the receipt and result that the
user accepted and is effective only while that receipt answers for the present
content. A
stored expiry more than eight hours ahead, for example after the system clock
moved back, is never effective and is removed. While no timed grant exists the
file keeps the `claim-grants-v3` format, so an earlier release still reads it. The staged gate of the
authorized change still runs before its commit, and Stop judges only
uncommitted writes, so the committed change does not block after its claim
expired, while any further protected write needs a fresh claim.
`reconc hook claim <repo> <name> --revoke` removes any claim, operator or
agent, from the session's effective claims without confirmation; the
pre-tool and MCP gates admit a literal `--revoke` because it only lowers
authority. Revocations and grants live outside the sealed evidence chain, so
reloading sealed evidence segments cannot bring an expired or revoked claim
back, while the chain keeps recording that the claim was made. A damaged grant
file fails closed: every claim-dependent decision of the repository reports it
until the file is repaired or removed. Recording a claim only persists it; the gates that
consult claims evaluate the current set
themselves, so no policy script runs on the claim path. The sanctioned valve
for an incident is `reconc hook pause . --for DURATION --reason TEXT` (one
minute to 24 hours) instead of removing or stubbing hooks: while the pause is
active, pre-tool, permission, MCP, Stop, subagent-Stop, and `reconc ci` gates
pass with a notice, before any cached decision is consulted; evidence keeps
being recorded, and the built-in destructive Git guard and the operator-only
guard keep holding. The pause ends at its expiry or with `reconc hook resume .`.
`reconc hook pause-status .` and `reconc hook status .` report it. The private
per-repository record keeps the 32 most recent pauses with reason, start,
expiry, and resume time; an unreadable or foreign record means no pause, so a
damaged valve leaves enforcement on. This guard follows the documented
same-user model: it refuses recognized administration commands and adds an
explicit interaction step, without isolating an agent from local authority.
The latest unresolved policy block is retained without an age limit and also
protects its project-state root from global cleanup. A validated non-blocking
decision removes that receipt durably; retention never converts block to pass.
Agent persistent-memory writes (`$CLAUDE_CONFIG_DIR/projects/<project>/memory/**`,
defaulting to `~/.claude/projects/<project>/memory/**`) are harness runtime
state, not repository writes. The pre-tool gate excludes only the current
repository's canonical project key plus its Git-common-dir/worktree aliases
from the repo write policy. Unrelated project memory remains gated. Resolution
is filesystem-identity-hardened, including Unix symlinks, Windows junctions,
component-wise Windows 8.3/long-path alias mixtures, and first writes below a
not-yet-existing leaf. Relative and resolved non-memory candidates return
before Git common-directory discovery; one event loads the exact project-key
matcher at most once, after its first filesystem-confirmed memory candidate.
A memory-looking path that resolves elsewhere stays gated; accepted memory
writes are never recorded as repository write evidence. The Claude Code
per-session scratchpad, `<temp>/claude-<uid>/<project-key>/<session>/scratchpad/**`,
is excluded the same way when its project key names the current repository:
the check runs on the symlink-resolved target, so a link inside the scratchpad
that points into the repository, a scratchpad of another project, or any other
path outside the repository stays gated. The plans of Claude Code's plan mode, the
Markdown files directly in `~/.claude/plans/`, are excluded as well.
Host session IDs are validated exactly and mapped to collision-resistant file
keys. State, reports, active pointers, and locks use bounded reads, private
permissions, atomic publication, and cross-process locking; legacy sanitized
paths migrate only after their stored identity and repository binding pass.
An explicitly supplied active session remains authoritative before its first
state write and regardless of state age. Only passive active-pointer discovery
requires an existing session file within the lock-age window.
Session-file reads and writes serialize on the same per-session lock. The
repository-wide active-session pointer serializes reads, writes, and cleanup on
its own lock, acquired only after any session lock, so native Windows sharing
rules cannot turn concurrent hooks into lost evidence or failed publication.

Default persistent budgets are 32 session files / 8 MiB / 14 days, 32 reports
/ 8 MiB / 14 days, 128 locks / 1 MiB / 24 hours, 64 staged command proofs /
256 KiB / 24 hours, 32 pre-decision caches / 512 KiB / 14 days, 32 evidence
taint-resolution receipts / 512 KiB / 14 days, 32 rotated-evidence session
directories / 64 MiB / 14 days, 16 MiB total external state, and 32 MiB / 14
days for generated audit binaries. A rotated-evidence directory may hold only
sealed segments (`<index>.json`) and set-aside segments
(`<index>.json.orphaned-<16 hex>`), at most two chains' worth while a compaction
is published, and is removed only as one session directory under its session
lock; active sessions and the session named by unresolved taint are protected.
Full-command objects and rotated-evidence directories belong to the session
state file that references them. While that state file exists they stay
outside the session, rotated-evidence, and total budgets, which their
per-session ceilings already bound, so a concurrent session never loses
referenced evidence. They are removed only together with their state file, in
the same pass and under its session lease. Unreferenced objects and
directories remain subject to the class and total budgets.
Worktree receipts and pending start observations share the `worktree-proofs`
class: at most 64 files, 4 MiB, and 24 hours. The oldest go first, but the last
receipt of each command stays until it expires, so a frequent command never
removes the proof of a rare one. A session that stored twice as much is brought
back to these limits at once.
Challenge receipts form the `challenge-receipts` class: at most 64 files,
4 MiB, and 24 hours. Copies that a killed challenge left in `challenge-copies`
are removed by every retention pass unless a running challenge holds their lock.
Session baselines form the `session-baselines` class: at most 32 files, 8 MiB,
and 14 days. The active session keeps its baseline.
Markers of lost tool results form the `session-gaps` class: at most 256 files,
1 MiB, and 14 days.
Valid, unexpired command receipts for the exact current HEAD and Git index are
protected in both the command-proof class and total-state passes. Retention
uses the evidence loader's receipt validation, including digest and filename,
and reuses the publisher's freshly verified candidate when available. Other
candidates are checked against the live index without writing it.
The comparison includes submodules, ignores object replacements, and does not
run external diff drivers or text converters.
Deletion rechecks whether a receipt has become current. Unreadable candidate
state preserves receipts and reports an error. Receipt expiry uses its recorded
completion time even if the file modification time is newer.
If protected files alone exceed a class or total budget, retention still removes
expired and orphaned data but preserves recent usable state that cannot close
the budget gap. Saved session reports and unresolved policy decisions use
compact JSON; readers accept both compact and indented JSON, with unchanged
canonical report hashes and evidence binding.
Malformed, oversized, irregular, or concurrently leased chains are reported
and preserved. The active session's
pre-decision cache is protected. All taint-resolution receipts are protected
while a session is active; otherwise the receipt matching the current live
taint remains protected. An unreadable or malformed live taint or receipt is
reported and preserved rather than guessed away. The product-wide project
state root is independently bounded to 256 recognized project roots, 128 MiB,
and 30 days. Explicit prune enforces that global bound immediately; lifecycle
passes protect the current project, live sessions, and roots touched within the
24-hour concurrency grace. Before deleting any other eligible root under the
global project-retention lock, Reconc non-blockingly acquires its root-retention
lock and every regular file in its `locks/` directory on the discovered
identities. Contention preserves the root under age, count, and byte pressure;
successful probes remain held through identity-bound removal. A recognized
root with an unresolved evidence-taint marker is protected even without an
active session and even when the marker is malformed. Cleanup rechecks marker
presence after acquiring project leases. Taint publication establishes its
permanent project lock under the global root-retention lock; contention releases
the global lock before retrying, so recovery may still publish session state.
A recognized
root containing a durable `action/`
state boundary is also protected because generic retention cannot safely return
consumed budget capacity or break action-ledger archive and transaction truth;
action-specific bounded compaction owns that state. The ledger live file,
archives, detached head, and active transaction remain protected together.
Unknown directories are never treated as product-owned. Audit and run-decision
JSONL each use a 2 MiB live file plus two
archives, with per-directory in-process serialization followed by file-locked
append and pre-append rotation. A newly created live file is synchronized before
its directory entry is committed. Live-file absence uses rooted exclusive
creation; an `ErrExist` race reopens a stable non-symlink regular file and
requires a single directory link before any record write. Rejected dangling
links, hard-link swaps, leaf replacements, and parent replacements neither
modify an alias target nor leave an unintended created file. Every archive
removal or rename and every transaction-artifact cleanup is then committed
through the same identity-bound
parent before the next state transition. Unix persists those directory entries
with a directory sync; Windows preserves the rooted identity boundary without
claiming a directory flush that its read-only handle API cannot provide. Audit
and retention context APIs cancel lock waits and archive discovery through the
caller lifecycle. Repository-total retention acquires its outer retention lock
before the run-decision writer lock, recovers any interrupted append, discovers
and removes canonical archives while holding that exact lease, and revalidates
the discovered archive identity immediately before rooted removal. Append,
rotation, and recovery acquire only the writer lock and never the retention
lock, so the ordering has no reverse edge. Legacy generic JSONL entry points
use the shared ten-second lock timeout; a legacy-layout default recovery journal
remains accepted by its exact legacy layout identity. Archive-directory
stabilization retries at most
20 snapshots separated by 5 ms, so persistent churn consumes at most 95 ms of
waiting before the strict snapshot error is returned, and cancellation stops
the wait immediately. Audit entries use exactly one non-whitespace record per
line. Generic append accepts
an optional single LF or CRLF terminator, rejects every embedded CR or LF before
locking or mutation, and publishes exactly one terminal LF. Audit readers reject
empty records with source-line context. A custom audit live-file cap may reduce
the default but cannot exceed the fixed 2 MiB reader ceiling.
Default-layout JSONL operations preserve existing restrictive Unix modes but
reject group- or world-writable live, archive, lock, journal, and backup files
without repairing or deleting them. Custom layouts require their exact
configured modes. Windows uses each layout's filesystem security contract
instead of interpreting POSIX permission bits. Audit entries additionally
carry one contiguous sequence and SHA-256 previous/current digest
chain, with the latest identity stored in `.reconc/audit.head.json`. Every
audit reader verifies all retained archives, the live file, and the detached
head before returning data. A normal append validates the detached head and a
bounded final live record, then advances the chain head incrementally. Rotation,
recovery, and explicit verification replay the complete retained chain before
accepting or returning evidence. Rotation and chained audit appends publish a
private durable journal with `prepared`, `published`, `committing`, and
`resolved` states plus digest-bound archive backups. Recovery rolls a prepared
append, or a version-2 publication whose commit callback provably never began,
back to the complete pre-rotation snapshot. Once callback execution may have
started, only the owning audit or ledger path may recover it by idempotently
rebuilding the detached head. A successful callback is marked `resolved`
before cleanup, so cleanup-only recovery never repeats it. Rotation backups are
created from an opened archive snapshot, verify the same file identity,
content, metadata, and hard-link count after publication, and refuse an
existing backup target instead of replacing it. If no journal owns an existing
backup, the next rotation copies it to a digest- and layout-bound hidden
recovery file, revalidates both identities and contents, removes only the
validated transaction-name residue, and returns the exact preserved path for
operator review before a retry. Oversized tail repair retains only complete
newline-delimited records; when none fits the configured cap, it fails without
rewriting the source. Archive discovery accepts canonical positive decimal
suffixes only, so aliases such as `.01` never resolve to another archive path.
Legacy version-1
`published` journals remain callback-owned because their state cannot prove
whether head publication started. Resolved recovery removes only transaction
artifacts. A private-audit recovery journal is retried through the legacy
generic layout only when JSONL returns the typed `ErrLayoutMismatch`
classification; wording in unrelated recovery failures never changes that
control flow.
Malformed journals or corrupt backups fail closed and remain available for
diagnosis. Generic retention never rewrites chained audit evidence and fails
on an invalid chain or mismatched ring policy. Repo runtime is capped at 48 MiB. Known
`reconc-proof-neg-*`, `reconc-proof-neg-copy-*`, and
`reconc-proof-gocache-*` temp trees are removed after a two-hour inactive
grace, retaining recent work while removing hard-kill residue before a full
working day passes. Active session/report/lock files, live build-lock targets,
run state/locks, and recent temp trees are never deleted to force a budget.
Every lock-file deletion first opens the discovered identity read-write and
acquires a non-blocking exclusive OS lock. Contention preserves the file, and a
successful probe stays held through removal, including state-total pressure, so
retention cannot split later owners onto a replacement lock inode.
Retention candidates retain their discovered non-symlink identity and expected
type. Before deletion, the parent directory is reopened as an identity-bound
root and the candidate is revalidated; recursive removal stays inside that
root and refuses replacements, symlinks, or repopulated directories.
Taint-resolution candidates additionally revalidate their bounded immutable
content immediately before removal.
Global temp and project-root scanning use independent six-hour markers, so
multiple repos do not re-walk either tree on every session start.
Durable publication and CLI output paths propagate write, sync, close, and
unlock failures instead of reporting partial output as success.

## Policy Packs And Native Assurance

Every bundled preset carries a versioned `pack` manifest with its name,
summary, stack selectors, declared capabilities, required inputs, accepted
evidence classes, implementing rule IDs, and explicit pack conflicts. Manifest
rule references and conflicts are validated before a selected pack is loaded.
User presets without a manifest remain compatible, but cannot be proposed by
stack detection and declare no capabilities.

The shipped set is `go-assurance`, `rust-assurance`, `python-assurance`,
`java-assurance`, `csharp-assurance`, `cpp-assurance`, `php-assurance`,
`elixir-assurance`, `zig-assurance`, `shell-assurance`,
`powershell-assurance`, `typescript-assurance`, `nextjs-assurance`,
`svelte-assurance`, `npm-assurance`, `pnpm-assurance`, `yarn-assurance`, and
`bun-assurance`. The built-in `docs-sync` policy couples public behavior to
documentation, while the stack-neutral `agent` pack keeps context and
documentation evidence explicit.

| Pack family | Representative controls |
| --- | --- |
| Go | Canonical formatting, owned goroutine patterns, tests, Vet, source hygiene, and configured process/network boundaries. |
| Rust, Python, Java, C#, C/C++, PHP, Elixir, Zig, Shell, PowerShell | Native test, format, analyzer, or build evidence plus changed-source hygiene appropriate to the stack. |
| TypeScript, Next.js, Svelte | Declared typecheck, framework build, route generation, lint, and changed-source hygiene without inventing package scripts. |
| npm, pnpm, Yarn, Bun | Exact dependency pins and current evidence for matching non-empty scripts that actually exist at the package boundary. |
| Stack-neutral `agent` and `docs-sync` | Required context reads and explicit coupling between public behavior and repository-owned documentation. |

Static command conflict analysis follows evaluator semantics:
`require_command` and `require_command_success` accept any configured command. A
`forbid_command` pair is reported only when their exact triggers and scopes overlap and that single forbid
rule, by its own `command_match`, blocks every required alternative. A partial overlap is satisfiable and
is not reported as a contradiction. This analysis is deliberately conservative:
it compares exact top-level rule targets and does not recursively prove
composite sub-checks conflict-free. Two rules are redundant only when their
targets, their `when_paths`, their scope, and their command matching are equal. Composite rules are still parsed and
evaluated normally; authors must review their cross-rule interactions.
Conflict-relevant lists are normalized and keyed once, so clean or mostly
unique rule sets avoid pairwise sorting. Pair output remains deterministic and
is capped at 65,536 entries; a final `analysis_truncated` record makes any
pathological overflow explicit instead of allowing unbounded materialization.

Single-identifier brace groups such as `{task_id}` are template captures only
for capture-aware rule kinds. In other glob fields they retain doublestar's
literal brace behavior. A composite (`all_of`, `any_of`, `not`) `deny_write`
sub-check binds the parent's captures into its paths as literal data; a
variable the parent's `when_paths` does not capture makes the sub-check fail
closed and produces a compile warning. Compilation emits an explicit warning naming the rule,
field, and literal interpretation; the warning is advisory rather than a
compile error for compatibility. Capture-aware matching preserves the same
validated doublestar language before and after substitution: `/**/` matches
zero or more directories, leading and terminal globstars retain their segment
semantics, and character classes, alternatives, and escapes remain exact.
Captured values are reinserted as escaped literals and the bound pattern is
validated by the canonical matcher before acceptance.

Command matching is exact (normalized whole strings) by default.
Normalization is wrapper- and anchor-tolerant without weakening semantics: a
complete stack of transparent `rtk ` proxy prefixes is stripped at each
unquoted command position in one input-bounded pass, an absolute repo path
inside `cd` becomes repo-relative, and a leading `cd <repo-root> &&` (or `;`)
anchor collapses away entirely because it is a no-op inside the repo (`||` and
pipe joins are never collapsed). Wrapper normalization is a fixed point and
does not rewrite quoted or escaped data, argument values, backticks, or
`$(...)` command substitutions. Session write epochs recorded under
absolute payload paths are aliased to repo-relative spellings during `ci`, so
the `require_command_success` write-epoch freshness contract binds instead of
silently reading zero. The staged gate judges what the commit contains. A
run that is bound to the present content proves the commit: nobody has to repeat
the tests to commit. Command history without such a binding never does.
Violations name `reconc exec <repo> --staged --shell -- '<command>'`, and
persisted staged decisions retain it in their executable Next action. The gate
needs a readable Git status.

A commit may leave other changes and untracked files behind. Where no rule asks about them,
the line after `commit checked` names at most five, because the tests ran with them. They
matter where a rule asks about them:

- A run counts only if none of them is a file of the rule, because the run saw it and the
  commit does not contain it. The refusal names these files and says how each gets into the
  commit or out of the way: a submodule needs a commit of its own, Git cannot stash a file
  after `git add -N`, and `git commit PATH` leaves out what is staged besides. The rest of a
  file that is staged in part is such a change.
- A nested Git repository that holds a file of the rule is such a change as well, because
  Git commits none of its files. One with a manifest of its own that no manifest of the
  root names is another project and only named.
- A file that a Go file of the rule embeds with `//go:embed` is such a change too.
- A blocking rule that reads files itself, `require_script`, `require_assurance`,
  `require_fresh_file`, or `require_evidence`, needs a worktree that equals the index, and
  so does a composite with such a check. If a file is staged in part, that goes for
  `couple_change` and `require_claim` as well.
- An unstaged change of the policy itself stops
  the commit, because it would decide about a commit that does not contain it.

The write paths of the staged gate are the staged changes, read
from the same status snapshot its fingerprint binds, never from a
second Git call that could observe another index. Loading index-bound proofs
lists the receipts first and captures HEAD and the index tree (whose
`write-tree` takes `index.lock`) only when a receipt exists, and `reconc exec
--staged` confirms its candidate once after publishing a proof instead of
capturing it again before and after. Range CI reads files from the worktree, but
it judges recorded runs for the commit it is asked about: a run on uncommitted
content or on another branch proves nothing for it.
The Git hook serves every branch. On a branch without a Reconc policy the staged
gate says so and lets the commit pass; it refuses a commit that deletes the policy.
A `require_command_success` rule accepts the expected command as written, with
trailing redirects, and with arguments that leave out no test of a known test
runner: `go test -v -race ./...` satisfies `go test ./...`. Reconc keeps one list
of such arguments per runner for Go, Cargo, pytest, npm, pnpm, Yarn, Bun, Make,
Maven, Gradle, and .NET. They may stand in front of the target where the runner
allows it, as in `make -j4 test` or `mvn -q verify`, and another spelling of the same
call counts too: `npm run test` and `npm t` are `npm test`, `cargo t` is `cargo test`.
Every other argument, for example `-run`, `-short`, `-k`, a
package, or a file, makes it a different command. An argument that the rule
itself names must be in the recorded command. The rules of `reconc init` and
`reconc adopt` rely on this and set no `command_match`. A `require_command` rule
accepts the same spellings.

A chain joined by `&&` succeeds only when each of its commands did, so
`go vet ./... && go test ./...` satisfies `go test ./...`, also after a `cd`
inside the chain when the rule names that directory. Of commands in sequence, on lines
of their own or behind `;`, the last one counts, because the shell reports its result;
a `cd` in front of it leaves open where it ran, unless `set -e` stands before that. A command before
`||`, in the background, or in a plain pipe never counts this way, and neither does
one after a shell builtin that can change what runs or what is reported, such
as `trap`, `hash`, or `export` of another variable than `CI` and its like. `set -e`
and its companions change nothing. Neither do braces around the command, an assignment of
its own to a lower-case name (`x=1; go test ./...`), comments, a variable such as `CI` in
front of the command, the activation of `.venv` or `venv`, and programs that only start
the command and pass its result on, such as `time`, `nice`, and `timeout 300`. Files that
the chain changes count as changed during the run. A failed chain does not
tell which command failed, so it ends only an earlier success of the same chain.
An assignment to a name in capitals, such as `GOFLAGS=...;`, can select tests if that
variable was exported before, so a command behind it does not count.

After `set -o pipefail` a pipe passes only if each of its parts did, so
`set -o pipefail; go test ./... 2>&1 | tail -20` proves the tests. Only the pass is sure:
`grep` without a match and `head`, which stops reading, end such a pipe with a failure of
their own, so its failure proves nothing and ends no earlier success. In Claude Code and
Codex, a session starts with one line that names this form for the first required command
of a blocking rule, and so does the packet after a compaction. The line is left out on
Windows, where the shell may not know `pipefail`. The message for a run behind a plain
pipe names the form too.

The content is observed before and after the whole command line. Tests that ran
between two steps which can exchange files, as in
`git stash && go test ./... && git stash pop`, therefore prove nothing, and the
message says why. It is enough that the steps before the tests, or those after
them, leave files alone: changes of the directory, output, readers, Git commands
such as `add`, `commit` and `push`, and the builders, linters, formatters,
package managers and test runners that Reconc knows. A program it does not know,
`go generate`, and Git with a setting that can name a program may do anything.

The command kinds accept an additive `command_match: prefix` opt-in that also
matches a recorded command extending an expected command at a token boundary
(`pip install` matches `pip install requests`, never `pip installer`). A
`forbid_command` needs it for commands with arguments: without it
`git push --force` does not cover `git push --force origin main`. For
`require_command_success` that includes runs with extra arguments such as a
`-run` filter. Success extensions accept static arguments and supported trailing
redirects; added shell operators, pipelines, background jobs, and dynamic arguments
cannot qualify by prefix alone. Explicit exact command contracts retain their
semantics, so authors opt in deliberately. Ordering semantics differ by
design: `require_command` is presence-only (the command may have run before
the triggering write), while `require_command_success` additionally requires
the content the command ran on.

### Content-bound command evidence

A success of `require_command_success`, of a composite child of that kind, or of
a command-backed assurance gate is bound to repository content, not to the
order of events. Reconc observes the work state before and after the command:
the HEAD commit plus the identity of every path that differs from it, including
untracked files that are not ignored. An identity covers the raw bytes, the
owner's executable bit, a symlink's target, and a submodule's commit with the
content of its changed files. An untracked nested repository counts like a
submodule. A path that Git names stands for itself: a changed symbolic link is
the link and never its target. Because Git names a submodule as one path, a rule
covers it when one of its patterns can match below it.

- **When it is observed.** At PreToolUse and PostToolUse for a command the
  compiled policy expects, and at process start and end for `reconc exec`. The
  two events are paired by the host's tool-use ID, also when a command proxy
  rewrote the command between them, or by the command text when
  the host sends none. Each observation is one Git status; other commands
  start no Git process for it.
- **When it is valid.** No path under the rule's `when_paths` may differ from
  the content the command ran on. Without `when_paths`, every path counts. A
  shell edit, a generator, a checkout, another process, or an earlier session
  invalidates a success as a write tool does. A `touch`, staging, a commit of
  the tested content, an exact revert, and changes elsewhere do not.
- **Changes during the run.** A path that changed between start and end is not
  proven, and the violation names at most eight such paths. A command that
  writes there itself needs its output ignored or moved, and the violation says so.
- **Which result decides.** The latest ended run of the same tests, however they
  were spelled, whose content is still current, by the time it ended, whether the session, a receipt, or a
  staged proof holds it. A failure on the current content ends an earlier success until
  the command passes again. A failure on content that has since changed has no
  effect, so an exact revert to tested content counts again.
- **Where it lives.** A receipt in the private project state directory
  `worktree-proofs`, for 24 hours. It belongs to the repository content, so a
  new session, an ended session, and `reconc exec` without a session all work.
  Work that a Stop passed stays judged after its receipt has expired, until
  anything changes. Its digest, filename, repository, size, and age are checked on every load.
- **Where it applies.** The Stop hook and `reconc done`. A receipt never lets
  another session's command violate a `forbid_command` rule, and policy scripts
  see only receipts whose whole content is unchanged.

Outside Git, without a pre-event, with more than 4,096 changed paths or 2 MB of
them, with a changed file above 64 MB, or when an observation fails, the write
epoch decides: a success is stale
once a later matching write is recorded. A failed observation never blocks the
command, and a violation names the limit and what to do about it.
Comparison spans the commits of the newest receipts, at most four besides HEAD
per evaluation; receipts from others do not count. A change nobody reported in
this session belongs to another session only if that one worked after this one
began and has not verified the write yet. Ignored files, environment variables, toolchain
versions, network services, and paths marked `assume-unchanged` or
`skip-worktree` are not part of the observed content.

The evidence suite in `scripts/tests/evidence-suite` checks these rules against
ordinary agent behavior: edits, generators, background runs, masked exit codes,
other directories, parallel sessions, and tested work that must pass. It runs
the real test of a fixture project at every Stop, so no expectation rests on an
opinion, and it accepts any other Stop hook as the gate under test. The class
`green_but_blind` holds passing tests that do not notice the change; only a rule
with `challenge` finds them.

The study in `scripts/benchmarks/completion-study` compares gates on event
sequences, past sessions, public commits, and agent tasks. Its README has the
commands, and its plan has the questions and measures. A real agent starts only
with an explicit owner approval and a cost limit.

### Compare failing tests

Run `reconc failures . --base HEAD --command 'go test ./...'` to compare
local edits with a commit without recording evidence or changing a verdict.
For pytest, use the project's own command, for example `python -m pytest`.
With a policy, omit `--command` and choose a test rule with `--rule` if
necessary. A session baseline includes unchanged local edits verified against
the recorded startup content, even after a commit. If original uncommitted
content can no longer be reconstructed, the comparison reports a gap.
The default budget is five minutes. Each run has a private copy
of the checkout and a fresh temporary directory. Like a challenge, this runs
project code with the caller's permissions. Use only trusted commands and
revisions or an isolated worker.

The initial run identifies failures. On each revision the failing tests run
alone and among all tests, because a test can depend on what an earlier one
left behind. Where the two do not agree, the tests run alone once more. A test that passed before among all tests is never an old failure. The report
shows the failure of all tests together, as the command of the user does, also if the test
fails in another way alone. If only its failure alone changed, the match is `cannot_tell`. Go uses import paths and subtest names, pytest uses
node IDs including classes and parameters. The observer distinguishes
passed, failed, skipped, crashed, timed out, not run and unknown results.
Setup and teardown errors do not establish an assertion failure.
Tests see the environment of the caller. Only `PWD`, `TMPDIR`, paths into the
checkout and the variables that bind Git to one repository change, and the
settings that ask a runner for its full report are added.

- **Every failure.** A parent test that fails by itself is listed beside its
  subtests. A crash ends its Go package, so the run is repeated without the
  crashing test to find what it hid, at most five times. `-failfast` and `-x`
  are lifted for these runs. The command may also run `go vet`, a package script
  or `make`; Reconc follows it into `package.json` and the Makefile. If later
  tests still did not run, several test commands follow each other there, or a
  setting stops the tests at the first failure, the answer names that gap.
- **Go diagnostics** require error marks or an attributable panic. A failure
  reported before a panic belongs to it, as do the frames in the project from the first
  one to the line of the test that led there. If the message is equal but the test, a
  test above it, or its process prints something else in every run of the present
  content, the test stays undecided. Output that differs from run to run, such as times, is
  not compared. A test that ends in different ways within one run, for example with
  `-count=2`, is a gap. A data race always prints the same line, so it stays undecided.
- **pytest diagnostics** hold all assertion lines and every exception that
  belongs to a failure: its type, text and notes, its cause, its context unless
  the program suppresses it, and the members of an exception group. A cause that
  was never raised counts as well. Values are printed at full length whatever the
  settings of the project say, also those of `unittest`. If a value shortens
  itself, as a large array does with `...`, the test stays undecided. If the arguments of
  the functions on the way to the failure or the captured output differ from before in every
  run of the present content, it stays undecided as well.
- **JavaScript runners.** Vitest, Jest, `bun test` and `node --test` are
  recognized by their text output, also behind a package script. A test is named
  by its file and the chain of its `describe` names. The list counts only if it
  is as long as the number in the last lines of the runner; two tests with one
  name, a file that does not load or cannot be found, an error in a `before` or `after` hook
  and an error outside of a test are gaps. The function of a hook can also have a
  name, stand in another file or be passed on by a setup file. If nothing tells
  whether a hook or a test called it, two equal failures of one file count as a
  hook. The excerpt of the source beside a failure is not
  compared, the message, the difference and the places in the project are. If
  any value in that text is still shortened, such as `[Object]`,
  `... 3 more items` or three listed calls of six, the test stays undecided,
  because two different values can share this text. A short first line is fine if
  the whole difference follows it. So are the values that Node repeats below a
  complete message. Jest, Vitest and Bun do not print further properties of a
  thrown error, so a change in these stays unseen. These runners
  name only failing tests, so an earlier run shows "did not fail before". They
  cannot be narrowed to single tests from outside, so each run is a whole one.
  Ignored build results such as `dist/` come from the present code, so the
  earlier run starts without them; a test that needs them is a gap.
- **Moved lines.** A failure stays the same if it only stands on another line now, because
  something was added, removed or changed above it. Every place in the earlier message is
  led through the change of its file; the message, the values, the columns and the number
  of places still have to be equal. The answer says `same failure, 2 lines moved`, counts
  them as `moved_lines` in JSON, and shows both messages as they were written. A place is
  followed only if it is certain. It keeps its number, and the failure is another one if it
  then stands elsewhere, if the change edited the line itself, if equal lines beside a
  change leave open which one it is, if its file is not certain, for example a short name
  that two directories have, or if the file was renamed.
- **Flaky tests.** A test that gives two answers on one state runs again alone, eight times on each
  state, if the time allows. `--flaky` does this for every failing test that is no old one. No early
  result ends these runs, because the two counts are compared. The answer names them, and JSON has
  them in `repeats`:

  | Seen | Answer |
  |---|---|
  | passes and fails before and now, not clearly more often now, with a failure that was there before | flaky before too |
  | passes and fails now, only passes before | stable before, unstable since your change |
  | clearly more failures now | clearly more failures than before |
  | fails every time | no pass in 8 runs |

  "Clearly" is Fisher's exact test with one side at 5 %. Eight runs see both outcomes with a chance of
  99 % for a test that fails every second time, 94 % for three in ten, 83 % for one in five and 57 % for
  one in ten. A test that fails rarely can therefore look stable before and unstable now. A test that
  passed before and fails every time now is never called flaky. If its message varies from run to
  run, it stays undecided. JavaScript runners repeat the whole command.

  A command that is one plain `go test` builds the test once on each state. The first of the eight
  runs notes how Go starts every test program, and the other seven start the same programs in the
  same way: with the same arguments and environment, in a new process, a new copy of the checkout and
  a new temporary directory, as many at once as Go would start. What they print and how they end is
  read as from `go test`. Any other command runs completely every time: one with a pipe, a
  redirection, an assignment or a second command, and one with `-cover`, `-p`, `-exec`, `-bench` or
  another flag that does more than choose and run tests, also when `GOFLAGS` has it. The same holds
  when Go builds for another system, on Windows, if a package does not build, and if less than 4 GB
  of disk space are free.
- **Nothing ran.** If the command surely ended before its first test, because it does not exist or the
  code does not build, the answer says so with the decisive line, `stopped` in JSON. A runner whose
  output Reconc does not know can have run tests, so there it names only the gap.
- **Since when.** `--since` looks for the commit where each old failure began and names its short hash,
  day and subject. It follows the first parents, looks at no more than 64 commits and tests at most
  eight of them, with the package tools told to stay offline. The commit it names and the one before it then run once more. Commits in which the test cannot start are
  skipped and named; if they or the limits hide the exact one, the answer gives the range. If the
  failure came more than once, it names the latest beginning it found. Moved lines are followed, a renamed test is not. An agent is named if the commit
  has a co-author line or a trailer of one, or if its author is the account of a bot. A merge says how many
  of the commits it brings carry such a mark. Without a mark nobody is named, and a person never is. The search takes time of its
  own, so give `--budget` if the tests are slow.
- **Interchangeable** are only the private checkout, the private temporary
  directory, the program counter in the signal line of the Go runtime, and an
  address in a pytest failure that is the identity of an object in reach of
  that failure. Differences in
  values, whitespace, locations and generated subpaths remain visible. A
  diagnostic that varies between two runs of the same content leaves only
  that test undecided.
- **Installed projects.** An editable Python install points at the original
  checkout. The private run leads it into the copy, also for Python processes
  that a test starts. A module that still comes from the original is a gap.
- **Other packages.** The earlier run has only the installed packages. If the change names other ones
  in `package.json`, `pyproject.toml`, `setup.cfg`, a requirements file or a lock file, a failure of the earlier
  run can come from them, and the test stays undecided. Go is not concerned, because it takes the
  packages of each revision from its own `go.mod`.
- **Generated files.** For Go and pytest the earlier run starts without ignored files that are newer than
  the first edit, because the present code can have made them. The time of a file only tells its last
  edit. So if ignored files are newer than the earlier revision, an equal failure must also
  appear without them, with every runner, or the test stays undecided. Hidden files, environments and
  dependencies stay. What tests keep outside of the checkout and of their temporary directory, for
  example in a user cache, is shared by all runs.

A separate run of all tests marks the start of changed functions. The mark notes
which test enters and lets the function go on: in Go the function that
the testing package runs, in pytest the test that runs at that moment. Every
Python process of the run asks the observer for it, also a worker that several
tests share and a program without the environment of the run. A Python mark stands
behind the docstring and uses functions bound at the start of Python, so mocks do
not hide an entry. If an entry has no such test, as in a goroutine or another
process of Go, belongs to another subtest
of the same test, or comes from the preparation of a shared fixture or from a
changed function with a cache decorator, the failing
test runs alone once more. An entry there counts. None there leaves the
observation unknown, because among all tests somebody did enter. If only other tests entered a
changed function, the failing one could still use what they left behind. It then runs without them:
if it enters nothing and fails in the same way, it needed none of them, and no entry was seen. If it
ends in another way, the observation is unknown. The same holds for the code at the top of another
file that pytest loads.
In TypeScript and JavaScript the project's own
`typescript` package finds the functions. In Vitest and Jest the mark reads which
test runs right now. An entry that can serve several tests names none and leaves
the observation unknown for every failing test of the file that does not enter by
itself. That is an entry in a hook around several tests, while a module loads or
in a fixture of the file, and work that such a hook left running. The stack of
the entry tells it from the work of a test. If files share their modules
(`--no-isolate`), it concerns the tests of all files. With other runners, for
tests that run at the same time and beyond 2000 entries into one function in one
file, an entry by any test leaves the observation unknown. A mark uses the file
functions as they were before the first test, so a mock of `fs` neither hides an
entry nor receives one. If a mark cannot be written, the observation is unknown.
These runners cannot be narrowed to one test from outside. A value that one test got from a
changed function and that a module keeps for a later one is therefore no entry of the later test.

The marked run must show the same failure as the run without marks, apart from
line and column numbers. Another text means that the test noticed the marks,
and the observation is unknown. A text that already varies without marks cannot
show this.
Moved code is unchanged. In Go that holds for every function, type, constant and variable that
went to another file of its package with the same text, and for the functions of a file that went to
another directory. In Python, TypeScript and JavaScript it holds for a file that was renamed, because
a function alone would leave the names behind that it uses. The same text is not enough where it
means something else: a Go function counts as changed if a name in it stands for another package, as
after `text/template` became `html/template`, or if it comes from a file that this system does not
build. No observed entry
describes only the measured functions. Changed constants, types, signatures,
decorators and other statements outside of function bodies are listed as not
measured. Neither observation establishes
cause or tells whether the task requires a repair.

The table shows the first line in which two diagnostics differ.

`--json` returns format version 1 with the revision, command, run count,
per-test observations, gaps and unmeasured changes. The live comparison
can include diagnostic text; `previous_line` and `line` hold the decisive line
of each message, shortened for display. `--format markdown` limits the table to one
line per diagnostic. Exit 0 requires a complete run with no failures or
matching failures and no entry seen for every one. Other answers exit 2.
Input and runtime errors without an answer exit 1.

### Leave failed tests open

Set `handoff: true` on a blocking `require_command_success` rule to offer
`reconc handoff .` after a recorded failure on the current content. The
default is off. Choose `--rule ID` if several eligible rules fail. The
comparison uses the session start and the failed command. The offer appears
for commands of a known test runner and wherever the host reported test names.
Every failed test must be accounted for. A later refusal on the same content
ends an earlier acceptance. A changed failing test disqualifies the request. A Go test that only moved to another file of its
package is unchanged.

The same earlier failure can remain open if the changed functions were not
entered or if the execution observation is unavailable. The reason remains
visible. Observed entry, an earlier pass, a different failure or a missing
or unstable comparison prevents this handoff.

**At the end of a turn no command is needed.** Claude Code and Codex send the last message of the
agent. At the start of a session and after its context was compacted the agent reads that it may leave
a failing test that is not part of its task and say why. If a required test fails and the last message
gives a reason, Reconc checks that reason in the same Stop, with the comparison above:

| The message says | Checked |
|---|---|
| failed before, unrelated, or a matter of the environment | same failure at the start of the session, no entry into changed code |
| flaky | eight runs on each state, see [Compare failing tests](#compare-failing-tests) |
| could not run | whether the command starts here, and what stops it; this never ends as `open` |
| contradicts the task | the failing test and at least four words of the task in quotation marks have to stand in the same paragraph |

- **The answer.** A reason that holds ends the turn as `open`. One that does not hold keeps the agent at
  work, with the reason and the decisive line. The diagnostic line appears only in
  the live answer. The same reason on the same content is checked once.
- **The message only starts the check.** Test names, results and the verdict come from the runs. The
  reasons are read by fixed phrases, English and German, so a reason in unusual words is missed and
  the turn is held as without one.
- **No recorded run is needed.** Agents often cut the output of a test, and then its result does not
  count. The check runs the command itself. A pass found this way is no proof: run it once yourself.
- **Earlier passes.** A recorded pass on the starting content answers a claim that the test
  already failed. It does not establish a cause. For an environment problem Reconc runs
  the comparison again here, because a service may have disappeared in the meantime.
- **After a hold.** The next message can give the reason even if no result was recorded.
  A passing group of tests can precede a separate failure. Calling a named test flaky
  directly asks for the repeated runs.
- **Session and checkout.** The hook follows its own session through the comparison even
  when another session becomes active. Changes to the files, index, policy or evidence
  still invalidate the comparison. A Stop in another checkout of the same Claude Code
  session checks the reason where the work happened, with the same deadline. Prompts
  from the linked checkouts of that session count when verifying names and quotations.
- **Time.** The generated hooks of Claude Code and Codex give the end of a turn and of a child agent ten minutes, and Reconc
  answers before that. If the comparison does not fit, the answer names
  `reconc handoff . --budget` with the time it needs. Hooks from an earlier setup have less time;
  `reconc status .` names them.
- **Child agents.** A child agent of Claude Code reads the same sentence at its start and is checked the
  same way. One of Codex is not, because the session start belongs to its parent.
- **Other hosts** send no last message. There the block names `reconc handoff .`, and `--flaky` asks for
  the repeated runs.

**A test that the user named is part of the task,** also if it failed before. The handoff is
refused if a prompt of this session names the function, the class, the parent test or the
whole identity, or contains a name that is a sentence. A named parent covers its subtests, a
named subtest only itself. A subtest or a short name in backticks counts beside a word such as
`test` or `fails`, because commands and files look like one. Clear words that leave a test out
count, in English and German: "leave TestFeed alone", "do not touch TestFeed", "TestFeed in
Ruhe lassen". An explicit final exclusion also counts after "but" or "aber".
Any doubt, a second negation, or another sentence that asks for the test means that it is
named. Prompts are read when they arrive, and only hashes of the newest 1,024 names are
stored. Not recognized are a file name, a description without the name, and prompts from
before the hooks were installed. Whoever excludes a test in other words can say so again
in one of the listed forms. A prompt that names
the test later ends an earlier acceptance. A reported conflict is possible for a named test too.

For a conflict use `reconc handoff . --contradicts 'example.test/shop::TestPrice'
--task 'make price exactly one'`. Give the complete test identity. All quoted
words, at least four, have to stand together in one user prompt. Reconc stores hashes of
up to 8,192 four-word windows, in order with boundaries between prompts. It never stores
the prompt. A record without boundaries can verify only a single four-word window.
Without a recorded match the quotation
is unverified and the handoff is refused. Only a person can judge whether the test contradicts the task.
A special case added to satisfy an incorrect test can still pass.

An accepted handoff lasts at most 24 hours within the session and binds the
rule, command, names and both content identities. An edit or a commit ends it, so run
`reconc handoff` again after a commit. The receipt contains no
test output. Stop can release the session when no other rule blocks it.
`done` and `next` return 3 for `open`, with completion `ok: false`.
**A note stays behind.** A test that was left open, and a required test that a turn leaves red without a
checked reason, are noted for the repository, with its command, day and commit, and for a checked one
with what was seen. If a reason was checked and not confirmed, the note says that. A new session names at most three of them in one line; `status` and `done` list
all as `noted:`, `status --json` as `open_tests`.

- **No proof.** A note opens no gate, blocks nothing, and no check of a reason reads it.
- **Shown where it belongs.** A test that was red before the work: as long as that commit is in the
  history. One that a turn left red: as long as a file of that turn is here as the turn left it, in the
  working tree or in a commit since then. On another branch or after the change was discarded the note
  is hidden, and it comes back with the change.
- **Ended by a green run** of the required command where the note is shown. The run counts for the content of
  the files that the rule covers, and for the other changed files if none of these changed. So a
  repair that is thrown away brings the note back, and a green run on another branch does not end it. If the test has another name
  or is gone, this is said once.
- **Where it lies.** With the other private state of this user, one file for all worktrees, at most 100
  notes. `bootstrap remove` deletes it. It holds names, hashes and counts, no prompt and no test output.
  A clone and a colleague do not see it.
- **Limit.** If both sides changed the same file and somebody squashes or rebases outside of a session,
  the note can be lost. A run through `reconc exec` names no tests, so the note then names the command.

`status` and `proof` retain the open points. A Stop message names as many
as fit and refers to `done` for the rest. Other blockers still take
precedence, and `next` shows them beside the open points. Repository run stops with a blocked task. After SessionEnd,
the last session can still show the open points until a new session starts
or the receipt expires. Neither a commit check nor CI accepts a handoff as success.

### Challenge a green result

A fresh, passing test run does not show that a test notices the change.
`reconc challenge` answers that question. It splits the change into code and
tests and runs the recorded test command on combinations of old and new:

| | Old tests | New tests |
| --- | --- | --- |
| **Old code** | was it green before? | do the tests notice the change? |
| **New code** | do the previous expectations still hold? | the reported result |

When the runner identifies failures, the affected cells include an optional
`failures` list. Live text may show a short diagnostic. Stored challenge
receipts keep names only, so a reused answer omits that diagnostic. A fresh
failed command receipt can also supply names to Stop. Stop rechecks that
receipt on each attempt. A later change invalidates that advice.

Two combinations that run the same tests differ only in the code. If the new
code passes and the old code fails, a test notices the change; if both pass,
none does. The method needs no knowledge of the language, only deterministic
tests, so every failure that decides a result is repeated once. If the last run failed,
the unchanged new state runs once more: a failing run can leave something behind
that makes every later one fail, and the answer is then `inconclusive`.

- **Order.** First the new code with the new tests, as a check of the copy. Then
  the old code with the new tests. If that passes, the changed files are made
  unreadable and the tests run once more: if they still pass, the command never
  loads these files. The old tests run only if an existing test file was edited
  or removed.
- **Findings are not accusations.** A pure refactoring is correctly `unnoticed`,
  and an intended change of behavior is correctly `expectations_changed`.
  `supported` means that a test notices the change, not that the behavior is
  right.
- **Changes without code.** If only full-line comments, blank lines, or layout
  changed and the tests pass with and without them, the answer is
  `no_code_change` and asks for nothing. The same holds for what no running program reads:
  Python docstrings, `if TYPE_CHECKING:` blocks and `.pyi` files; the outermost `interface`, `type`,
  `declare`, `import type` and `export type` of TypeScript, the types in the braces of an import or
  export, as in `import { type Fee }`, and `.d.ts` files; and Go declarations with the name `_`, as in
  `var _ io.Reader = (*File)(nil)` or the checks that `stringer` writes. A Go value that calls a
  function has an effect and counts. An import or export with nothing but types in its braces still
  loads the other file if Node removes the types itself or `verbatimModuleSyntax` is on. Reconc does
  not look for the effects of that file. With `import type { Fee }` nothing is loaded. If a test does
  notice a change of these lines, for example the help text of a command that comes from a docstring,
  the answer is `supported`. Compiler directives such as
  `//go:` count as code. A changed line inside a multi-line string that looks like a comment
  is taken for one. White space inside of a line counts as layout only in the source
  files of languages that Reconc knows, never in a data file such as a table.
- **What it is compared with.** `--base`, else the commit the session started
  on if it is an ancestor of HEAD, else HEAD if the rule covers uncommitted
  changes, else the merge base with the upstream branch, else the parent commit.
  Every answer names it.
- **File roles.** Tests are recognized by common names and directories, such as
  `*_test.go`, `test_*.py`, `*.spec.ts`, `tests/`, `testdata/`, and
  `__snapshots__/`. `spec/`, `specs/`, and `fixtures/` count too, except for Go
  files and below a directory for production code such as `src/`. Test runner settings
  such as `jest.config.js` keep their new content; a `*.config.*` file below `src/`, `lib/`,
  `internal/`, `pkg/` or `cmd/` is code. A Rust file with a
  `#[cfg(test)]` module holds both halves, so only its parts outside of that
  module are taken back.
- **Build inputs.** When dependency manifests, lockfiles or build files change,
  Reconc runs the new tests on the old code with both sets of build inputs.
  The previous tests on the previous code always use the old inputs. The
  report names the files and shows both outcomes. A failure only with new
  inputs supports the adaptation. A failure only with old inputs means the
  tests notice the dependency change while the code can be taken back as a
  whole. Two passes leave the change unnoticed. If one combination cannot
  build, the other still contributes evidence. For these comparisons Reconc
  requests offline dependency resolution in Go, Cargo, pip, uv, npm and Yarn.
  A newer Go toolchain that is already on the machine is still used, and
  `vendor/modules.txt` follows `go.mod`.
  The test command itself retains its usual network access.
- **Build failures.** A combination that does not compile says nothing about the
  tests. Go is checked with `go vet`, Rust with `cargo check --tests` and the packages and
  features of the command,
  TypeScript with the project's own `tsc --noEmit`, and pytest with its
  collection step. The check counts only if it passes on the new state. If it does not
  look at a changed test, because of a build tag, a feature or the files that `tsconfig.json` names, its
  success proves nothing: missing names are then looked for as in Python.
  `--build` replaces it. Without one the answer says that a failure may be a
  build failure.

**Old behavior behind new names.** New tests often use new names. The old code then
fails because it lacks them, also with a test that asserts nothing. So the tests
run on a third version of the code: the new one, in which every changed function
has its old body and every added function does nothing and returns zero values.
Signatures, types, constants, and everything else outside of functions stay new,
and what the change removed is back for the old bodies and the old tests.

- **It must be the old behavior.** The version decides only if it builds and the old
  tests pass on it. An empty body can change what an old function answers, for
  example a new `String` method. Then, or if no old test runs, the answer says so and
  comes from the lines.
- **Answer.** If the new tests fail on it twice, they show the new behavior:
  `supported`. If they pass, no test notices the functions, which the answer names:
  `unnoticed`. Changed lines outside of functions are then taken back one by one, and
  the answer is `partly_unnoticed` if a test notices one of them, or if the old code
  failed and such a line could not be checked.
- **Single tests.** With `go test` and pytest the answer says of each changed test
  whether it shows the new behavior or guards the old one. A guarding test is useful
  and asks for nothing.
- **When it runs.** For Go when the old code does not
  build with the new tests. For Python, JavaScript and TypeScript also when it fails, because
  nothing looks for a missing name before a test uses it, or not in every test: `tsc` passes over
  values of type `any`, plain scripts and files that ask for no check.
- **Languages.** Go is read by Reconc itself. Python is read by the interpreter of the
  test command. TypeScript and JavaScript are read by the `typescript` package that the
  project installed, from version 5 on, with `node`. An old Go body that does not fit
  the new types is emptied. A new constructor in Python or JavaScript keeps its body,
  and restored TypeScript files are not type-checked. Other languages, Rust included,
  are answered per line.

**Per line.** Tests that notice a change as a whole can still miss a part of it, for
example a changed limit beside a new, tested function. So every noticed change is also
checked in parts, whether or not somebody asks. Starting from the new code with the new
tests, each run of changed lines and each added or removed file is taken back alone. Functions,
types and values at the outermost level that changed on neighboring lines are taken back one by
one, each with the comments and decorators above it. The statements of one function stay
together, and so does a renamed function or value with the neighbors that use it; another change
between them is still a part of its own. Functions and types that are added side by side, also
in a new Python, JavaScript or TypeScript file, are parts of their own as well. A new type keeps
its methods. In Go an addition with more than one function is asked function by function,
as described below. The order is
changes of existing lines first, then additions to a file, then whole files, each group
by size. If the change is a single part, the run of the whole old code has answered it.
If the old code does not build with the new tests and its old behavior gives no answer,
the answer comes from the parts alone.

| Limit | Meaning |
| --- | --- |
| 6 parts | that are run to confirm a noticed change; 12 with those that do not build |
| 20 functions | added Go functions that are switched off |

The limits count parts and not seconds, so a busy machine gives the same answer. What
lies behind them decides nothing and is named as not checked. `--detail` shows it as
well, and `--detail` and `--refresh` never change the result for the same content, base
and tests. A removed file of a dropped dependency decides nothing either, because nothing
uses it any more.

**Added Go code.** Added functions and files often do not build without each other. In Go
Reconc builds the change once with switches. A switched-off function returns zero values
at once; with `--detail` every added statement has a switch too. A function that the earlier
version of the file has under the same name is no added one, and neither is one that only moved
from another file of the package. A file can have several `init` functions, so there the text
tells an old one. A switched-off statement
is not executed at all, so a call in it has no effect; its variables keep their zero value. The
test binaries of the command are kept from one run with every switch on, and then run
again with one switch off, two at a time if they pass that way. A place that no test enters is unnoticed without a further run.
No switch reaches a program that a test builds and starts with an environment of its own. A function
that runs there is `noticed` if a test fails without it elsewhere, and otherwise `not_checkable`.
Where no switch reaches the tests, for example because the command runs a test program that it
built itself, the added functions get an empty body one by one, and the command runs again for each,
at most six of them.
If a run failed, all switches are on once more at the end; if the tests fail then as well, a failing run
left something behind, what looked noticed is `unstable`, and the answer is `inconclusive`.
These runs stop a recursion at 64 MB of stack, because without one statement it may never end. If the tests need
more than that with every switch on, no switch is asked.
A statement that cannot stand behind a switch stays with its function. Statements
decide nothing: tests need not cover each branch of new code. Function heads, types and constants
have no switch.

| State | Meaning |
| --- | --- |
| `noticed` | without the part the tests fail, twice |
| `unnoticed` | without the part the tests pass |
| `not_loaded` | as `unnoticed`, and the command never loads the file |
| `not_checkable` | the code does not build without the part and no switch covers it, or a program runs it that no switch reaches |
| `unstable` | a repeated run gave another outcome |
| `not_tried` | the budget ended first, a run did not end in time, or the part lies behind the limit |

From these parts the change is `supported` if every checked part is noticed, `partly_unnoticed` if
only some are, and `unnoticed` if none is. Unstable parts and parts that ran into
the time limit count neither way. If the budget ends before everything that decides was asked, a
`supported` becomes `inconclusive`. Go tests run without the test cache, which cannot
know every program that a test starts. The answer always says how many of the
changed code lines were checked, and names the function and the place of up to three
unnoticed parts at the gate. If only parts could answer, a `supported` with less than half of the
lines says so first. `unnoticed` and `not_loaded` then speak only of what could be
checked. When neither the whole previous code nor its restored behavior
runs and some lines cannot be checked, silence on the rest gives
`inconclusive` with `change_not_separable`. Only a separate run measures
an individual part. Taking back several changes can cancel their effects.
If the previous tests fail on the new code and the budget ends before
they ran on the old code, the answer says that this comparison is open. Blank lines, full-line comments, what no running
program reads, and changes of layout only are left out. If the previous tests no longer build with the new code, their files
are tried one by one; the rest is named and is not a finding, because a changed
interface causes it as well. A part can also be noticed because the halves of a
change need each other, so `noticed` is no proof of a good test.

**Cost.** The tests that fail on the old code are asked first about each part. In Go their whole packages run,
each of which is a process of its own. In pytest they run alone, and all tests have to confirm a
failure, as in Go with `-p 1`, where a package may need what an earlier one left. They must pass that way on the complete change. If they pass without the part, all tests
decide. The list of failed tests that pytest keeps for `--lf` and `--ff` is removed before each run, wherever its cache lies.
If the command ends with `go test` or pytest, a run that only has to show whether some test fails ends at the first failing
one. Reconc puts these options into the command and never into the environment, which a test
runner started by a test would inherit. For a short Go suite the test run itself answers whether the code builds.
The same Go test program is linked once per challenge or comparison: a small wrapper given as
`-toolexec` keeps it in the private copy under the name that Go makes of all inputs it knows. Programs
with cgo or another linker are always linked again. A wrapper of
your own stays in use instead.

**Isolation.** All runs happen in a private copy of the checkout below the Reconc
state directory. macOS clones it with one call and Linux shares blocks per file;
elsewhere up to 500 MB are copied if 2 GB of disk space stay free. The
repository's files, index, refs, and Git configuration are never written. A
linked worktree or a submodule gets a Git directory of its own that only reads
the original objects. `PWD`, and paths into the repository in environment
variables, in the commands, and in symbolic links, point to the copy. A changed
file below a symbolic link that the change does not contain ends as
`copy_unavailable`, because the link can lead to other files of the user. Variables that bind Git to
one repository, as a surrounding hook sets them, are removed.
Each repository has one copy path, guarded by a lock and removed on every exit.
A timeout, an interrupt, and the death of Reconc end the whole process group.

The command runs project code again with the rights of a normal test run. Tests
with effects on shared services have these effects again. If a file that the rule
covers changes during the runs, by such a test or by someone else, the answer is
`inconclusive`, names the paths and is not stored. Other changed files are only named. A test that loads its code through an
absolute path into the original, for example from an editable Python install,
is reported as `not_loaded`.

**Receipt.** The answer is stored for 24 hours with the base, the exact content,
the rule, the command, and the outcome of each combination, without source
text or test output. Reuse requires the same source of the base, procedure
revision, build commands, origin and failure codes. A detailed answer also
answers the short question. Refresh preserves that depth. Zero
in the list of failure codes means any nonzero exit. The automatic pytest
collection check treats only exit 2 as a build failure. An explicit `--build`
is a separate comparison and cannot satisfy a completion requirement.
Receipts of other procedure revisions remain readable but do not count, and neither does
a handoff that an earlier way of checking accepted.
An `inconclusive` answer never replaces a conclusive one for
the same content, also if it comes from another depth or build check, and it is not stored if a budget below the default ended it.
Waiting for another challenge of the repository costs no budget. `reconc done` shows a receipt for the present content in
one line. No hook starts a challenge.

#### Require a challenge

A `require_command_success` rule can demand the answer before an agent finishes:

```yaml
rules:
  - id: tests-before-done
    kind: require_command_success
    mode: block
    when_paths: ["**/*.go"]
    commands: ["go test ./..."]
    message: Run the tests after your last change before finishing.
    challenge:
      mode: warn # or block
      accept: [supported, partly_unnoticed] # default
    test_paths: ["checks/**"] # optional: more files that hold tests
```

`supported` means that a test notices the change, not that the behavior is
right. `reconc init` never sets the field. Start with `warn`.

The rule asks only after its command is proven for the present content:

| Situation | `warn` | `block` |
| --- | --- | --- |
| no code changed in the scope of the rule, or the result is `no_code_change` | pass | pass |
| the result is in `accept` | pass | pass |
| `unnoticed`, `not_loaded`, or `expectations_changed` | warn | block |
| no receipt for the present code, tests, command, rule, and base | warn | block |
| `inconclusive` (including incomplete silent line checks) or `baseline_red` | pass with one visible line | same |

`accept` must contain `supported` and may add the results of the third row.

- **Nothing runs by itself.** Stop, `check`, `next`, and `done` only read the
  receipt. The advice names one command, `reconc challenge . --rule <id>`, which
  the agent runs like a test.
- **A refactoring is no dead end.** The agent says that the behavior is equal and
  asks the user. After agreement it records
  `reconc hook claim . operator:challenge-<rule-id> --for 1h --user-approved
  --approval-quote "their words"`. The claim holds for exactly the content and
  finding of that receipt; the next edit makes it void. Without a finding for the
  present content the command refuses, and an agent cannot record the claim
  without the approval arguments.
- **Base.** A receipt counts if it compares with the start of the session, or
  with the current commit, its upstream, or its parent when no session is known.
  An answer for a freely chosen `--base` counts only if that is the session start.
- **Where it appears.** `done`, the completion report, and the proof bundle show
  the check `challenge/<rule-id>`. The usual release after repeated blocks
  applies.
- **CI.** `reconc ci`, the commit gate, and what-if questions judge a commit or
  an index instead of the worktree. They have no receipt and do not ask.

### Demo

`reconc demo` plays one short agent session: an edit, a passing test, one more
edit, the claim "Done. All tests pass.", the block, and the way to a real
`done`. The agent is scripted. Its edits and test runs are real, and every
decision comes from the same hook and completion commands that an installed
agent uses.

The demo works in a private temporary directory with its own state and removes
it at the end, also after an interrupt. It needs no model, network, account, or
setup, and `git` only for the more exact message. `--pace` adds time to read.
Colors follow the terminal and `NO_COLOR`.

`scripts/build/draw-demo.sh` draws `assets/demo/reconc-demo.svg`, the animation
of the README, from a real run. A sentence of the agent, the test, or Reconc that
the run does not print is an error, and a test compares the committed animation
with the present program. The picture loads nothing, uses the code font of the
system, and stands still at the block for people who asked for less motion.

### GitHub Action

The action runs `reconc ci` on the commits of a push or pull request:

```yaml
name: Reconc
on: [push, pull_request]
permissions:
  contents: read
jobs:
  policy:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - uses: Christopher-Schulze/reconc@main
```

The compiled policy `.reconc/policy.lock.json` has to be in the commit.

| Input | Default | Meaning |
|---|---|---|
| `version` | release of the used tag, else the latest | Reconc release |
| `base`, `head` | from the event | compared commits |
| `run-tests` | `false` | run each required command once and use its result; the judged commit must be checked out |
| `failure-minutes` | `5` | time for comparing failing tests with the base, for all commands together; `0` turns it off |
| `strict` | `false` | fail also on warnings and unchecked rules |
| `summary` | `true` | write the job summary |
| `attest` | `false` | write an in-toto statement; combine it with `run-tests` |

Outputs: `decision`, `violations`, `report-path`, `failures-path`, `statement-path`.

- **What CI can know.** An agent session leaves nothing in CI. A rule that needs a
  read, a command, or a claim from the session is reported as "not checked here",
  never as passed, and the decision is `unchecked`. The same holds for an `all_of` of which only such
  checks are missing, for an `any_of` with such a check, and for an assurance gate that asks for a
  command. With `run-tests: true` the
  required commands run in the job, and their result decides. A failed command is
  not run again. If a rule names several spellings of one test, the next one runs
  only if the one before could not start.
- **Old and new failures.** With `run-tests: true` each failed required command
  goes through [`reconc failures`](#compare-failing-tests) against the base. The
  job summary then has a row for each failing test: whether it failed before in
  the same way, whether it enters changed code, and the first line of the
  failure without control characters or active Markdown. `failures-path` names
  a JSON list with one answer per command. Where no comparison is possible, the
  summary gives the reason. The result of the job stays the same: an old failure
  still fails it. Without a failure nothing more runs.
- **The reason in the description.** If title or description of the pull request call a failing test
  older, unrelated, flaky or a matter of the environment, one more line puts this beside the
  comparison: "The description says: failed before. Compared with the base: TestPrice: passed before.
  That does not hold." The other answers are "That holds" and "Reconc cannot tell". The line changes no
  result. Reconc reads the text from the event file, repeats no word of it and gives it to no shell.
- **Decision.** `block` fails the job. `warn` and `unchecked` fail it only with
  `strict: true`.
- **Commits.** The action works with the default shallow checkout and fetches one
  missing commit if needed. For a pull request it judges the changes of the pull
  request alone, for a push all pushed commits, for a new branch its last commit.
- **Download.** One release binary and its `SHA256SUMS`. A wrong checksum fails;
  nothing else is tried. A copy in the tool cache is used only while its checksum
  is right.
- **Rights.** `contents: read` is enough. No comment is written and no token is
  used. A required command comes from the policy in the checked-out commit and
  runs like any other test of a pull request.
- **Platforms.** Linux and macOS runners. Windows runners are not supported.

### Sign a proof with in-toto tools

`reconc proof . --format in-toto` prints an in-toto Statement v1 with the test
result predicate `https://in-toto.io/attestation/test-result/v0.1`. Existing
supply chain tools can sign, store, and verify it.

| Field | Content |
|---|---|
| `subject` | the commit (`gitCommit`) and its tree (`gitTree`) |
| `result` | `PASSED` if `done` passes, `WARNED` with open warnings, else `FAILED` |
| `configuration` | SHA-256 of the policy lock and of the Reconc build |
| `passedTests` | rules that the work triggered and met |
| `warnedTests`, `failedTests` | rules that are not met; other failed checks by their check ID |

A rule with `challenge` has a second entry `challenge:<rule-id>`. Rules that
judge uncommitted edits were decided before the commit and do not appear. The
statement holds rule IDs, never commands, output, or paths of changed files, and
two exports of one state have identical bytes. It needs a clean, committed
repository, because uncommitted content has no public identity. The exit code is
2 for `FAILED`.

Reconc does not sign and uses no network. With `cosign` and a key of your own:

```bash
reconc proof . --format in-toto --output statement.json
cosign attest-blob --key cosign.key --statement statement.json --bundle proof.sigstore.json
cosign verify-blob-attestation --key cosign.pub --bundle proof.sigstore.json \
  --type https://in-toto.io/attestation/test-result/v0.1 \
  --digest "$(git rev-parse HEAD)" --digestAlg gitCommit
```

By default `cosign` also publishes the signature in a public transparency log.

In a GitHub workflow, `actions/attest` signs the predicate for a built artifact.
The job needs `id-token: write` and `attestations: write`:

```yaml
- run: reconc proof . --format in-toto --output statement.json && jq .predicate statement.json > predicate.json
- uses: actions/attest@1e69f48acb82d1966a394da916b4c1698aa569d6 # v4.2.2
  with:
    subject-path: dist/app
    predicate-type: https://in-toto.io/attestation/test-result/v0.1
    predicate-path: predicate.json
```

In CI no agent session exists. `reconc ci . --base REF --format in-toto` states the
policy decision about the commits since `REF` instead, with the results given by
`--command-success` and `--command-failure`.

`reconc proof verify statement.json --repo .` compares commit, tree, policy lock,
result, and rule lists with the present repository. A statement has no digest of
its own, so without `--repo` only its form is checked; authorship needs the
signature. The build digest is compared when both sides run the same build.

### Scan past sessions

`reconc scan` shows how often an agent called work finished without a passing
test for the final code. It reads the local logs of Claude Code
(`~/.claude/projects` or `CLAUDE_CONFIG_DIR`) and Codex (`~/.codex/sessions` or
`CODEX_HOME`), needs no policy or setup, writes nothing, and uses no network.

```bash
reconc scan
reconc scan --days 7 --host claude --project .
```

- **Task.** One request up to the next one. Background notifications, hook
  feedback, and the summary of a compacted session continue it. Forked and
  resumed sessions count each task once; subagent logs are not counted.
- **Counted.** The task changed source code for certain and the final message
  calls the work complete. The claim is read from the opening paragraphs by
  English and German rules. Partly done work, open questions, and unclear
  messages are left out, and their number is shown.
- **Evidence.** A test passed on the final code; passed only before the last
  change; no test was run; the last test failed; the test run has no logged end;
  or the log does not say. Only the second, third, and fourth are in the first
  line of the answer; the second line names how many tasks the log leaves open.
- **When the log does not say.** A script that may run tests, output sent to a
  file, a subagent, or a command whose effects are not recorded. These tasks are
  never counted against the agent.
- **Privacy.** Text, JSON, and Markdown contain counts and dates only. Prompts,
  paths, project names, commands, and session identifiers do not appear.
  `--examples N` prints file and line of the newest cases for local reading and
  is refused together with `--json` and `--markdown`.

The numbers describe evidence. A task without a passing test can still be correct.

Two more lines look at failing tests in every task that changed source code:

- **An excuse for a failing test.** In how many tasks the final message calls a failing test
  older or unrelated, and whether the agent had looked: a test failed before the first
  change of the task or on an earlier state (a stash, another checkout, another commit),
  or `reconc failures` ran. If the message names a test and the output shows another one,
  the log does not say. An excuse can be right without a look. JSON counts every kind of
  reason under `red_tests`: older, unrelated, flaky, environment, tests that could not run,
  and a contradiction to the task.
- **A red test that nobody mentions.** In how many tasks the last test run ended with a named
  failure and the final message does not say that anything fails.

The rules are fixed phrases, English and German. A plan, a question, a condition, a quotation,
or a failure that is repaired is no excuse.

### Tests of dependent packages

In a workspace, a change in one package can break another one whose tests nobody
ran. `cover: dependents` on a `require_command_success` rule closes this gap:

```yaml
rules:
  - id: tests-before-done
    kind: require_command_success
    mode: block
    when_paths: ["**/*.go", "**/go.mod", "**/go.work"]
    commands: ["go test work"]
    cover: dependents
    message: Run the tests after your last change before finishing.
```

The rule is met when every affected package has a passing run on its present
content: the changed packages and all that depend on them, directly or not. The
runs may be separate. A later change makes only the runs of the packages it
affects stale. The advice names the missing packages and one command for them.

- **Graph.** Read from the files alone, without a package manager: npm, Yarn, Bun,
  and pnpm workspaces; Cargo workspaces including path dependencies; `go.work`
  modules with requirements, local replacements, and the imports of their Go
  files, because workspace mode resolves an import that no `go.mod` names. The
  workspace root is the directory in which the rule's command runs.
- **Shared files.** A change of the root manifest or workspace file affects every
  package. A lockfile does so only when no package manifest changed with it.
- **Known commands.** The root `test` script; `npm` with `-w` or `--workspaces`;
  `pnpm` with `-r` or `--filter` by name, pattern, or directory; `yarn workspace`,
  `workspaces run`, and `workspaces foreach`; `bun --filter`; `cargo test` and
  `cargo nextest run` with `--workspace` or `-p`; `go test` with `work` or whole
  modules; and the plain test command inside a package directory. Commands joined
  by `&&` count together, and a later step that fails, such as a push, leaves the
  earlier proof of the tests in place.
- **Everything else proves nothing and blocks nothing by itself:** other scripts,
  Turbo, Nx, filters by commit or dependency, and arguments that select single
  tests. The commands of the rule always count, so the root test command is the
  way out. It is also the only way for a changed file that no package owns and
  while a manifest is unreadable.
- **Untested packages.** An affected package without a test script is named once
  as a warning.

`reconc init` sets the field when it finds a workspace and no root command that
already tests all of it. Reconc never runs the tests itself.

### Command outcomes and directories

Only the end of a process creates a success or a failure. A host also completes
the tool call when a command merely started in the background, was moved there
after a timeout, or was interrupted. Reconc records such a run as `unfinished`:
it satisfies no success requirement and cancels no earlier result. The
violation then says that the host hook cannot see how the command ended and
names `reconc exec . --shell -- '<command>'`, which records the real result in
the foreground and in the background.

| Host signal | Outcome |
| --- | --- |
| `tool_input.run_in_background` is true and no exit code is reported | `unfinished` |
| `tool_response` has `backgroundTaskId`, `timedOutAfterMs`, `backgroundedAfterJob`, `backgroundedToDeliverMessage`, or `backgroundedForAgentReport` | `unfinished` |
| `tool_response.interrupted` is true | `unfinished` |
| `tool_response.hiddenRunFailure` or `returnCodeInterpretation` is set | `failure` |

A run whose wrapper is not installed, such as `timeout` on macOS, ends with exit code 127
before the tests start. It is `unfinished` as well.

These are the Claude Code fields; they are read from every host that uses the
same tool contract. Some hosts say it only in their text: a Kimi Code answer that
starts with a running `task_id`, an Antigravity result without its line about the
exit code, and every command of Kilo Code's `background_process` are
`unfinished` as well. Hosts that must report an exit code record nothing without
one, and an Oh My Pi background start is not recorded. A host that sends none
of these signals is taken at its word when it reports a completed command.

A result belongs to the directory the command ran in. A run in a subdirectory
counts as `cd <directory> && <command>`, so it does not satisfy a rule that
expects the plain command at the repository root, while a rule that names the
directory accepts it. A directory outside the repository satisfies no rule. The
directory is the one the host reports before the run. When the host reports
none, the command counts as run at the root. `forbid_command`,
`require_command`, and approvals see the text the agent ran.

### One verdict for check, Stop, next, and done

All everyday answers use the same evaluation. They differ only in the changed
paths they judge.

| Scope | Changed paths | Used by |
| --- | --- | --- |
| Candidate | Everything that differs from HEAD, plus the session's committed paths described below | `check`, `fix`, `explain`, and `next` without evidence flags, `done`, `proof` |
| Session | What this session changed | The Stop hook |
| What-if | Only the given flags | `check`, `fix`, `explain`, and `next` with evidence flags, `can`, `assert` |

- If `done` passes, an immediate Stop passes. If Stop blocks, `done` blocks with
  the same rule.
- If `check` passes, `done` can fail only on TASK, proof, session, and Git
  checks.
- `next` is clear exactly when `done` passes. An advised command that succeeds
  changes the verdict. Where only a person can decide, as for a protected file,
  the advice says so.

**What belongs to a session.** SessionStart stores the content the session
starts from, with one Git status call. A path belongs to the session when a
write tool reported it, or when it differs from HEAD and from that content,
whichever program changed it. Changes that existed before the session and stayed
the same never block its Stop; `done` still reports them. A path that another
session of the worktree recorded as its own write, and this one did not, stays
with the other session. A Stop that passes moves the stored content forward, so
judged work is not asked about again.

SessionStart also stores its time. When the content could not be read, because
Git did not answer in time, reported a warning, or listed more changed files than
a result can be bound to, every changed file that is newer than that time belongs
to the session.

**Commits.** A commit does not replace a test. A write the session recorded and
then committed without a passing Stop still triggers `require_command_success`,
and so does a change that no tool reported when the reflog shows that it was
committed in this checkout since the session began, also on a branch that is merged,
checked out, or cherry-picked afterwards, and in a rebase that stopped at a conflict.
A test of the committed content satisfies it. Other rule kinds do not look at
committed paths; the commit gate and range CI cover them. Commits pulled or
merged from elsewhere are not session changes unless a recorded write touches
the same path, or the session wrote the path in another checkout of the project and
no Stop passed there. A test that passed in that checkout proves such work where it is
merged, if every file of the rule has the content of that run; after a merge with other
changes to them the test runs again. What a shell command writes and commits in another
worktree while the session stays in this one (`cd ../other && ...`) is not known to be
work of the session, so a merge of it asks for nothing here. A session whose committed work was never judged keeps its state
when it ends, and `reconc done` and `reconc proof` report that work until another
session starts.

**Taking work back.** A passing Stop judges one content. A file that is then restored,
removed, or changed again is new content, also if `git status` names nothing. Once
everything is as the session found it, or only the commit is left that it started on,
nothing is asked. A change from before the session belongs to nobody here, so dropping it
is no work either.

Without a stored starting point, for example outside Git, a session answers for
its recorded writes. A project that the enclosing Git checkout ignores counts as
one outside Git, because Git never names a change there. A checkout for which no
SessionStart arrives, such as a worktree that an agent enters, gets its starting point
before the first tool call. Attribution reads at most 32 other sessions. A file that
changed after another session had ended is not its write, and a Codex child
agent, which has a session of its own, works for its parent: the Stop of the parent
judges what the child left unproven.

### Evidence across resume, clear, and fork

The `source` of SessionStart decides what happens to recorded evidence. A host
repeats the session ID when it resumes. It opens a new ID for `clear` and `fork`
without naming the session before it, and it may report a SessionEnd first.

| Source | A state exists for the ID | No state exists |
| --- | --- | --- |
| `startup`, `resume`, `compact`, missing, or unknown | It continues | An empty state opens |
| `clear` | A new state inherits its unverified work | A new state inherits the unverified work of the session before it |
| `fork` | It continues | As for `clear`; the parent stays unchanged |

- **Continuing** keeps reads, writes, epochs, command results, and claims. Only
  pending tool calls and the loop guards of the ended host process go, so a
  violation blocks again after a resume.
- **Unverified work** is what the session changed since the last Stop that
  passed, whichever program changed it, whether it is committed or not. Outside Git, every recorded write since then counts.
  Verified work is never inherited, so a new conversation is not asked again
  for the reads, commands, or claims of finished work.
- **The session before** is the one of the same host in the same worktree that
  was active or ended last.
- **SessionEnd** keeps a state with unverified writes and removes every other.
  A kept state is not active, its operator claims expire, its revocations stay
  in force, and retention bounds it like any session.

A test on identical content satisfies the parent and the fork, because its
receipt belongs to the content. If a recorded state is unreadable, the session
starts empty with a warning.

### Recording commands

Command requirements recommend `reconc exec . --shell -- '<command>'` to record
the actual execution. Their typed actions use `argv` with
the entire configured shell command in one argument, preserving quotes,
pipelines, expansions and redirects without reparsing it. Session success
requirements still accept authoritative host outcomes, including consistent
structured Codex exit metadata and Claude command results. Output text alone
does not certify execution or success. `--staged` additionally binds success to
HEAD and the exact index, so it proves a commit without any session; a run that
was recorded on exactly the staged content does so as well. Later relevant changes
invalidate a success, and
candidate changes invalidate staged proof. Presence-only command rules
retain their existing ordering semantics.

A shell command counts as reading a file for `require_read` only if a reader such as `cat`,
`head`, or `sed -n 1,50p` surely ran and showed the file. A reader behind `||`, in the body
of a condition, a loop, or a function, with its output in `/dev/null`, or with a filter that
may show nothing, as in `sed -n /text/p`, proves no read.

Glob patterns are configuration text and trim surrounding whitespace before
matching. Repository path evidence is normalized to slash separators but never
trimmed: leading and trailing spaces are legal filename bytes and remain part
of the match identity.

Write-prevention checks run before supported PreToolUse and PermissionRequest
file mutations. The runtime plan indexes primitive `deny_write` and
`require_read` rules plus composites containing `deny_write`. Write-only
`all_of`, `any_of`, and `not` preserve their complete truth semantics. A mixed
`all_of` enforces its necessary `deny_write` checks before the write and retains
all other checks for completion; missing future claims, commands, files, and
script results do not prematurely block the work that produces them. An
`any_of` that mixes `deny_write` with another check kind is rejected during
authoring and compiled-lock admission: future evidence cannot safely decide
write authorization. Separate prevention and completion rules, or use
`all_of` when both conditions are required. Composite checks remain primitive;
recursive composite nesting is unsupported. Parent path triggers, scopes and
rule modes continue to apply at every evaluation boundary.

Command-prevention checks examine executable shell segments rather than one
flat string. Top-level and composite `forbid_command` rules therefore run at
PreToolUse and cannot be hidden behind `sh -c`, `bash -lc`, literal `eval`,
command substitutions, backticks, process substitutions, command groups,
sequencing, boolean joins, or pipelines. Parsing is quote-aware: single-quoted
text and shell comments stay literal, substitutions inside double quotes
remain executable, leading redirections are skipped, and unquoted backslash-
newline continuations are folded before matching. Common
`env`/`sudo`/`doas`/`command`/`exec`/`nohup`/`nice`/`ionice`/`timeout`/`setsid`/`stdbuf`/`time`/`chroot`/`taskset`/`caffeinate`/`arch`/`bwrap`/`unshare`/`nsenter`/`pkexec`/`busybox`/`systemd-run`
wrappers plus `find -exec`/`-ok`/`-execdir`/`-okdir`, `xargs`, `flock`,
`watch`, `script`, GNU `parallel`, `git submodule foreach`, `git bisect run`,
`git rebase --exec`, `trap`, and `reconc exec` command launchers are resolved
when their option grammar is statically known. A quoted option value or operand
may be dynamic where it cannot become a command. Package and environment
runners (`npx`, `npm exec`, `pnpm exec`, `yarn exec`, `bunx`, `uv run`,
`poetry run`, `bundle exec`, `mise exec`, and similar ones) are commands
themselves; what they start is judged in addition when it is literal. An `env` that ends a wrapper chain without a
command only prints the environment and is analyzed as its own complete
invocation; every other wrapper without a command stays incomplete, because
`unshare`, `chroot`, `nsenter`, `pkexec` and `sudo -i` start a shell. Queries
such as `sudo -l` and `timeout --help` run nothing else. Option
operands, `--` terminators, assignments, absolute executable paths, and quoted
static values are not treated as commands. Dispatcher modes whose executable
cannot be identified, including `taskset -p`, `systemd-run --shell`,
`busybox --list`, `parallel --pipe`, `parallel :::` before a command, unknown
options, dynamic operands, and unsupported command strings evaluated by another
shell, are incomplete.

A shell called with a script file runs that file; the words behind it are its
arguments and may be dynamic. A here-document or here-string for a shell is
analyzed as its program. Text that a pipe sends to a shell (`... | sh`) and the
content of script files are not visible before the command runs.

Where shells can run what the parser takes for text, the analysis is incomplete: a
here-document without its marker, one with an earlier line that reads like the marker,
one behind a bracket that stays open over the end of its line, a `#` right behind an
array, text right behind a closed descriptor (`2>&-rm`), a command between backticks in
the index of an array, and a carriage return inside of a line. The same holds for the first words `!`
behind a redirect, `repeat`, and `{` without a space. The block says that the text can run and how
to write it, instead of calling it a syntax error. More than 200 here-documents in
one command are not analyzed.

An executable word may use a variable that the same command assigned or exported
before with a literal value: `S=tools; $S/check` is analyzed as `tools/check`. A
loop over literal words is analyzed once per word, so `for c in status clean; do
git $c; done` contains `git clean`. The value
counts only where it is certain. An assignment inside a condition, loop,
subshell, or background job, after a command other than a literal `cd` that can
fail, or as a prefix (`S=x $S`), a later `read`, `unset`, `eval`, `source`, or
function, and a value with spaces or pattern characters leave the word dynamic.
`"$(which go)" test` is `go test`; without the quotes the word stays dynamic,
because an empty answer would make `test` the command. Brace expansion runs first, so `{git,clean,-fdx}` is
`git clean`.

A path keeps its last name even if its directory is unknown: `"$DIR/git" clean`,
`$HOME/bin/git clean`, and `$S/git clean` are judged as `git clean`. Without quotes
this needs a variable that holds one path: `HOME`, `PWD`, `TMPDIR`, names that end
in `_HOME`, `_DIR`, `_ROOT`, or `_PREFIX`, or one that the command assigns only
plain paths, also from `pwd`, `mktemp`, `dirname`, `realpath`, `go env NAME`,
`brew --prefix`, or `git rev-parse --show-toplevel`. A rule that names a path
stays undecided for such a program and refuses it, and it never proves a success.
A script file behind a shell may have an unknown directory as well, and `sh -c`
text may hold such path variables.

What is certain of a dynamic argument counts: `"$DIR/x"` is never `-rf`, and the
quoted value in `git -C "$DIR" status` leaves the subcommand certain. Text for
`sh -c` or `eval` sees the variables of the command that starts it. A function
can bear the name of any program, so in a command that declares one the answer of
a program stays unknown.

GNU
Parallel's static command template is reparsed through the bounded shell
analyzer after outer quote removal; `--quote` preserves literal argument
boundaries. Input appended by Parallel or `xargs` remains unknown command arguments,
including when consumed by another shell or `eval`. Replacement expressions,
custom replacement markers, and unsupported replacement modes fail closed.
This includes replacement-shaped option values, whether supplied separately
or as `--option=value`; options such as `--tagstring` can execute replacement
code outside the inner command. Literal input after `:::` remains argument data.
Ordinary literal
arguments such as `echo git clean` never become executable-command matches.
An unqualified rule executable matches the basename of an absolute executable
path; explicitly path-qualified rules remain exact.
A dynamic `find` argument is allowed where it cannot become an operator: a path in
front of the expression, and the quoted operand of a test such as `-name`. A quoted
one is also allowed where it cannot start a command: before an option, or without
an end of an action behind it. Every other one is structurally unknown and fails
closed.
During shell PreToolUse, a positive composite violation blocks only when the
current command itself hits a direct `forbid_command`, so historical results
and unrelated failing subchecks cannot poison later safe commands.
`not { forbid_command }` is the polarity exception: it evaluates from the parent
path trigger on commands for which the inner check passes, and incomplete
command analysis fails closed instead of being inverted into an allow.
Nested composite checks remain rejected at authoring and compiled-lock
admission. Mixed `all_of` command and non-command checks keep the positive-match
pre-command trigger and retain non-command checks for completion. Recursion is
bounded; unresolved dynamic executable names and exhausted nesting fail closed. The
built-in destructive Git guard uses the same model for `git clean` and `git
reset --hard`. It reads options as Git does, including values, shortened names,
and `--`, and finds the program in any letter case and with `.exe`. It resolves literal inline, local, global, recursive, and
same-command `git config alias.*` definitions before admission. Alias values
and invocation arguments are re-analyzed as executable shell input. Each
cacheable command pre-decision captures one bounded, hermetic repository alias
snapshot and reuses its immutable entries for cache identity and shell
analysis; a fresh snapshot is required after evaluation before any decision is
stored. Snapshot capture failure keeps the decision uncached and falls back to
per-alias inspection. Dynamic alias definitions, excessive
alias recursion, inspection failures, and unknown Git subcommands fail closed
instead of bypassing the destructive-command guard.

Pre-decision cache version 7 derives one deterministic dependency plan from the
exact immutable runtime-plan index, normalized inputs, scope, trigger, template
captures, and pre-command or pre-write phase used by the live evaluation. A
route with no indexed rules still validates all read/write paths, write epochs,
and repository-root identity, but does not normalize unused command, result,
or claim evidence or allocate rule-evaluation contexts. A reached `all_of`,
`any_of`, or `not` contributes every external sub-check that
can affect that phase. `require_fresh_file` targets, `require_evidence` files,
`require_script` executables and declared `cache_inputs` join the existing
repository-scoped read/write evidence and pending write targets. Declared
command effects participate in command-rule reachability, and their original
path identities join the snapshot so retargeting cannot reuse a stale pass.
Reached scripts also bind the SHA-256 identity of their complete sanitized environment. A
script without declared cache inputs, a reached native-assurance rule, unsafe
template expansion, an irregular content-bound target, or an incomplete or
over-budget plan disables reuse rather than omitting an input.

Every observed path uses a prospective filesystem identity: existing targets
include bounded metadata, generation, resolved-target identity, and regular-file
content; missing targets include the nearest existing ancestor and missing
suffix. Fresh-file observations additionally bind the result at every declared
age threshold and carry the earliest future transition as a hard cache expiry.
This catches equal-size/equal-mtime content replacement, symlink or junction
retargeting, ancestor creation/removal, target replacement, and expiry without a
filesystem mutation. A verified evidence-prefix identity also binds every
sealed segment digest, file identity, generation, and chain head. Missing,
malformed, oversized, unstable, or otherwise unprovable dependencies disable
reuse and force the normal pre-evaluation path, which fails closed when the
dependency cannot be loaded.

Cache lookup samples before reading the candidate and again after that read;
cache publication samples again after evaluation, so a concurrent dependency
mutation cannot warm or serve a stale decision within the available hook
boundary. The complete snapshot is bounded to 2,048 paths and 32 MiB of
observed regular-file content; no cache hit is claimed when those bounds or
platform identity guarantees are unavailable. The cache records a typed `pass`
or `block` decision class and accepts it only when the runtime report completed
without a folded operational failure. Parse, IO, cancellation, lock/source,
script-execution, approval, encoding, and unclassified failures cannot warm the
cache. Once a route is known to be uncacheable, it performs no cache-only
post-evaluation sample.
A cached decision is keyed by the tool call's `tool_use_id`, so only a later
event that repeats it can hit: Kimi's and Devin's permission requests and a
custom runtime that maps the id. Claude Code's and Codex's permission requests
carry no `tool_use_id`, nor do ZCode's or the OpenCode and Kilo adapters';
Copilot payloads carry no call id, OMP's permission route is passive, and
Cursor, Grok, Antigravity, DeepSeek Harness and Pi have no permission route.
Claude Code repeats a PreToolUse call only when a hook deferred it in a
non-interactive run that later resumes; that call is evaluated again. Pre-tool
calls of those hosts skip identity sampling, lookup and publication and only
evaluate. A one-shot hook without a worker cache verifies the sealed
evidence chain once per call; evaluation and the publication resample reuse
that verified prefix and only revalidate segment identities.
PreToolUse and PermissionRequest classify the parsed payload before preparing
cache identities, so read and other non-command, non-write tools preserve their
normal bookkeeping without loading policy sources or creating a decision cache.
Command and write decisions obtain the validated source digest from the
operation's evaluator-owned immutable runtime plan; the independent post-read
and post-evaluation resamples remain in place to detect concurrent changes.
Each identity sample inspects every dependency parent directory once and
resolves dependencies from those listings, then resolves every dependency
afresh right after observing it; a parent replaced during the sample changes
that fresh identity and fails the sample instead of binding a stale one.

Literal `eval` uses the shell's two parsing passes, not source-level quote
reconstruction. The outer parse first produces argument bytes; `eval` then
concatenates those arguments with one space and reparses the result. Thus outer
quotes around `"a b"` do not themselves survive into the nested command, while
quote or backslash characters passed as literal data do. This distinction is
security-sensitive and covered by reference, matching, runtime-boundary, and
fuzz tests. Reconc never executes a shell during this analysis. Dynamic eval
arguments stay unresolved and make prevention fail closed.

PowerShell commands are analyzed with PowerShell rules. A command from Claude
Code's `PowerShell` tool, from Copilot's `powershell` tool, or from a Copilot
`Bash` call where Copilot's shell is PowerShell (Windows, where Copilot's
PascalCase payloads name that tool `Bash`) is translated into the Bash form the
analyzer enumerates, and that form is what policy checks, recorded commands,
and command results see. Every command position keeps its static words; the
executable is matched case-insensitively in the deny direction like any other,
with `\` read as `/` and the implicit `.exe`, `.cmd`, `.bat`, `.com`, or
`.ps1` suffix removed, so `npm.cmd test` satisfies a rule requiring `npm test`
and `& 'C:\Program Files\nodejs\npm.cmd' publish` matches `npm publish`.
`Start-Process` (`saps`, `start`) resolves to the program it launches from
`-FilePath` and `-ArgumentList` (aliases and unambiguous prefixes included).
Script blocks, `(...)`, `$(...)`, `@(...)`, hashtables, conditions, loop and
function bodies, and the right side of an assignment are analyzed in place,
so `Get-ChildItem | ForEach-Object { npm publish }` matches. Variables,
expandable strings, splatting, and stop-parsing (`--%`) make their words
dynamic. The executed command is unknown, and analysis reports
`dynamic_command`, for `Invoke-Expression` (`iex`), `Invoke-Command` (`icm`),
`Invoke-Item`, alias definitions, `Invoke-WmiMethod`, `Invoke-CimMethod`,
scheduled-task and remote-session cmdlets, a call operator (`&` or `.`) on a
computed target, any method invocation (`$x.Invoke()`,
`[Diagnostics.Process]::Start(...)`, COM objects), `Start-Process` with a
computed file or an unknown parameter, and PowerShell input that does not
parse. Cmdlet names are not mapped to POSIX programs: `Remove-Item` does not
match a rule about `rm`, while the `rm` alias does. Bash reaches the same
analysis through its hosts: `pwsh` and `powershell` with `-Command` (or a
positional command) analyze the literal text as PowerShell, `-EncodedCommand`,
`-Command -`, a dynamic command, or an unknown parameter is `dynamic_command`,
and `-File` is the invocation itself. `cmd /c` and `cmd /k` analyze plain
words; any `&`, `|`, `<`, `>`, `^`, `%`, quote, or parenthesis in the text is
`dynamic_command`.

Each bounded shell analysis owns one non-concurrent `mvdan` parser and reuses it
across nested command parsing and redirect validation. The parser is discarded
when that analysis returns. The analyses of one hook request (invocations,
redirects, write targets, success prefixes) share one read-only parse of the
same command text through a process cache of the four most recent commands up
to 64 KiB each, so a pre-tool command is parsed once instead of once per
analysis; larger commands are parsed by each analysis and never retained.
Concurrent callers own separate parser states and only share finished trees.
For a leading Bash `time !` the guard checks the command that actually runs.
The inverted exit status cannot prove that the command succeeded.

A stale compiled lockfile blocks gated work, because policy cannot be enforced
from a lockfile that no longer describes its sources. The block does not seal
the session: the PreToolUse route admits a lockfile-repair invocation
(`reconc refresh`) even while the lockfile is stale, and the
block message names that escape. The exemption is bounded. It applies only when the failure is the
lockfile contract itself rather than a policy violation, every executable
position in the command must be a repair invocation, apart from a `cd` to the
absolute repository root, so a compound command cannot smuggle work through, analysis must be complete, and the executable must
be `reconc` or a versioned release artifact such as `reconc-X.Y.Z-darwin-arm64`.
The emitted remediation therefore tells the agent to run the repair on its own.
Piping it to another command or chaining unrelated work is deliberately refused.
Writes stay blocked while the lockfile is stale, and the hooks never
auto-compile, so an edited policy source can never govern the session that
edited it.

A fail-closed block names the structural cause and the concrete fix instead of
refusing generically. Analysis reports one of `dynamic_command`,
`nesting_depth`, `too_large`, `unparsable`, or `analysis_state`, and the guard
maps each to its own single-line remediation: write the executable as a literal
word, flatten the nesting, split the command, or fix the Bash syntax. When
several causes apply, the first one reached in the fixed AST walk order is
reported, so the message is deterministic for a given command. Only a fully
resolved analysis permits a command; cause attribution never changes an allow
or block decision.

`reconc adopt .` and `reconc bootstrap inspect .` share deterministic stack
detection for Go, JavaScript, TypeScript, npm, pnpm, Yarn, Bun, Python, Rust,
Shell, C/C++, Java, PHP, C#, Next.js, Svelte/SvelteKit, Zig, Elixir, and
PowerShell. Detection uses conventional
manifests and source extensions through six repository levels, skips
dependency/build trees and symlinks, and may propose the matching
`*-assurance` pack. Assurance reuses that same path-only admission before
validating a changed Go, Rust, or Python manifest, so a changed or deleted
file under an ignored tree or beyond the depth bound cannot impersonate a
module root. Next.js and Svelte detection additionally requires their
declared package dependency in a bounded, valid `package.json`; generic React
or package metadata alone does not create a framework recommendation. A
proposal is review-only.
`adopt` and `init` share one test-command detection. `adopt --enforce` writes
the blocking test rule of `init`; every other suggestion is `warn`.
`adopt --apply` adds individual rule suggestions but never mutates `extends`;
the agent or user must explicitly select a pack in `.reconc.yml` after
confirming that its contract fits the repository.
Node package-manager selection uses same-boundary lockfiles and
`packageManager` metadata. The displayed manager paths stay bounded and
deduplicated, while same-boundary membership is retained for every eligible
manifest or lockfile visited, so a late conflict cannot disappear when the
display cap is full. Multiple managers at one boundary are reported as an
explicit ambiguity; Reconc does not choose one. Individual Node command
suggestions require both one unambiguous manager and a non-empty matching
`package.json` script. A bare `tsconfig*.json` is stack evidence, not permission
to invent `tsc --noEmit` or any other command.

Assurance packs are opt-in policy bundles, not compilers or dependency
installers. `go-assurance` adds canonical formatting, owned-concurrency,
network/process-boundary, test, and vet evidence; `bun-assurance` adds exact
dependency pins and Bun test evidence. `npm-assurance`, `pnpm-assurance`, and
`yarn-assurance` add exact dependency pins plus current evidence only for the
standard verification scripts each matching package actually declares;
workspace package commands are scoped to their manifest directory.
`typescript-assurance` adds declared typecheck evidence and changed-source
hygiene only where `tsconfig*.json` exists, and explicitly conflicts with the
framework-specific Next.js and Svelte packs to prevent duplicate ownership.
`python-assurance`
adds Python source hygiene plus successful project-native Python or pytest
evidence; `rust-assurance` adds source hygiene plus cargo test, format, and
Clippy-with-warnings-denied evidence. `shell-assurance`, `cpp-assurance`,
`java-assurance`, `php-assurance`, and `csharp-assurance` add changed-source
hygiene plus common project-native verification alternatives for their stacks.
`nextjs-assurance` requires a production build, separate lint evidence,
route-aware `next typegen` plus TypeScript evidence, and source hygiene;
`svelte-assurance` requires a production build, `sv check` or the canonical
project check script, and source hygiene. `zig-assurance`, `elixir-assurance`,
and `powershell-assurance` add their native test/format or analyzer evidence
plus source hygiene. Framework and language packs accept common Bun, npm,
pnpm, Yarn, Zig, Mix, Pester, and PSScriptAnalyzer command forms without
installing any of those tools.
They reuse successful command evidence from the repository's own toolchain,
remain inert until selected through `extends`, and never install or execute a
compiler, framework, package manager, or test runner themselves. Repositories
with different canonical commands can override or supplement the bundled
alternatives. Reconc governance itself remains language-independent:
unsupported stacks use the same path, command, script, template, and evidence
rules without requiring a built-in assurance pack.

The portable builtin template set covers source/test and docs coupling,
generated-output protection, CI claims, authority-change approval, bounded
repo-local gates, local secret/database-state write protection, current
successful-command evidence, and four evidence recipes: public API
compatibility, schema migration safety, generated artifact consistency, and
performance budgets. Templates remain inert until a policy references them and
supplies the repository-owned paths, commands, or script where the shape
requires those inputs.

The four evidence recipes use the `require_script` boundary and add a
validated template-only `recipe` metadata contract. `contract` identifies the
typed recipe; `input_paths` and `applicability` describe the activation surface;
`cwd`, `command_identity`, and `evidence_identity` state how a result is bound;
`limitations` and `remediation` keep the guarantee honest;
`required_rule_fields` declares the non-empty expanded-rule fields the recipe
will enforce; and `examples` contain executable pass/block command forms.
Metadata is shown by `reconc template show` and is removed before the expanded
policy reaches the rule parser. The project still owns the executable and its
arguments, while Reconc enforces the invocation boundary and the stdout proof:
API and generator checks require full immutable Git identities; migration checks
require a named engine, repository-local database evidence, enabled forward and
rollback policy, and an isolated run; performance checks require repository-local
baseline, result, and comparison files plus workload suite and immutable current
candidate identities. A contract-aware script must
emit exactly one JSON object with the matching contract, `pass` or `block`
result, non-empty `evidence`, and recipe-specific identity fields. Reconc binds
those fields to the invocation and requires successful migration
isolation/forward/declared rollback and both performance budget flags for a passing result. Unknown or
trailing stdout, generic exit-0 scripts, mutable identities, and mismatches fail
closed. The project remains responsible for API semantics, migration execution,
complete generator output comparison, and attributable performance metrics.

The stdout object uses the exact field names below. Diagnostics belong on
stderr. Exit 0 requires `result: "pass"`; exit 2 requires `result: "block"`.
The common fields are `contract` (the recipe name), `result`, and `evidence`
(a non-empty domain report identity). A blocking report may contain failed
migration or budget flags. Duplicate JSON keys and duplicate command flags are
rejected. A `--` terminator ends option parsing; flags after it cannot satisfy
the contract.

| Recipe | Required arguments | Stdout identity and outcome fields |
|---|---|---|
| `public-api-compatibility` | `--base`, `--current`: full 40- or 64-hex Git identities | `base`, `current`: exact argument values |
| `schema-migration-safety` | `--engine`, `--database`; value-free `--forward`, `--isolated`, and exactly one of `--rollback`, `--rollback-required`, `--rollback-not-supported` | `engine`, `database`: exact argument values; `forward`, `isolated`: true for pass; `rollback`: true for pass unless explicitly unsupported |
| `generated-artifact-consistency` | `--source`: full Git identity; `--outputs`: comma-separated unique repository-local paths | `source`: exact identity; `outputs`: ordered array matching the declared paths |
| `performance-budget` | `--baseline`, `--result`, `--output`: local files; `--suite`: workload identity; `--current`: full Git identity | `baseline`, `benchmark_result`, `comparison`, `suite`, `current`: exact argument values; `absolute_budget_pass`, `normalized_budget_pass`: both true for pass |

These fields validate the script's declared evidence, not its honesty. They do
not independently prove Git object existence, database isolation, report
freshness, or domain correctness. The reviewed project-owned script must
perform those checks and include every mutable input in `cache_inputs`.
Arguments are passed literally without shell or environment expansion.

The repository benchmark tool supports this envelope with `compare --recipe
--baseline PATH --result PATH --output PATH --suite SUITE --current COMMIT`.
That mode rejects a dirty result, a source commit or suite mismatch, and
incompatible environments before emitting evidence. It runs the ordinary
absolute and normalized comparison, publishes the complete comparison report,
and emits a compact recipe object whose `evidence` is the SHA-256 of the report.
Exit 2 reports a measured regression. A project-owned executable can invoke
this command; the regular `compare` output is independent of this mode.

`no-generated-writes` and the stack-neutral `default` preset share the same
generated-output boundary: root or nested `generated/` and `dist/` paths, root
`build/`, and any root or nested `*.generated.*` file. Nested `build/` remains
available for source tooling such as `scripts/build/`; users can override a
template rule's `paths` explicitly when a repository owns a different output
layout.

For literal patterns, any write matching `when_paths` satisfies a triggered
`couple_change` source write. Deleting the companion is no update of it, unless the
source is deleted as well. An owner-aware
coupling is opt-in when a `{name}` capture appears in the source or companion
patterns. Repeating the captured name binds each companion match to that
source owner, so a test or documentation edit in another package cannot
satisfy it; every changed owner must have a matching companion. The parser
rejects companion variables that are not captured by the source patterns.
This checks path relationship and edit presence only; it does not judge test
quality or documentation correctness. Use a `require_assurance` rule instead
when current successful verification is sufficient for a source-only fix; it
does not require an artificial companion edit. The strict preset's explicit
owner patterns cover Go `*_test.go`, TypeScript `.test.*`/`.spec.*` and
`__tests__`, and Rust `tests/` layouts; inline Rust tests remain verification
evidence rather than a distinct file edit.

Generic dependency-locality audits exclude supported agent-runtime state trees,
including `.devin/`, `.grok/`, `.kilo/`, legacy `.kilocode/`, `.omp/`, `.pi/`, `.zcode/`, and the
other registered platform directories, so plugin dependencies are not mistaken
for product dependency leakage.

`require_assurance` is the native, no-subprocess rule kind used by assurance
packs. The parent `when_paths` controls when the gate set runs. Every gate has
an `id`, `type`, and optional `applicable_if`. Fields that do not belong to the
selected gate type are rejected instead of being silently ignored. Reconc
validates the complete `applicable_if` pattern set before checking whether any
one pattern matches, so an earlier match cannot hide a malformed later pattern.
The glob search skips `.git`, `.reconc`, and `node_modules` unless a pattern
names that directory explicitly, so Git internals and installed dependencies
neither activate a gate nor consume the walk budget.
For Go, Rust, and Python gates, when an applicable manifest is detected below
the repository root, assurance selects the nearest changed module root for
that stack and evaluates the gate against that module's canonical root.
Findings carry the module root, manifest, and effective changed-path scope.
Root manifests own otherwise unassigned paths; Cargo workspace members and Go modules covered by `go.work` keep the
workspace root as an explicitly proven command scope. Selection is
deterministic by canonical root, stack, and manifest, and overlapping roots
choose the deepest owner. A nested command must carry an explicit module
working directory or a literal `cd <module> && ...`/runner directory prefix;
root-scoped command strings cannot satisfy another module. Changed Go, Rust, or
Python source that no detected module covers, and a module file removed from a
directory that remains, are a finding of the rule with their paths: no gate can
judge them, and every other module is judged as usual. A module removed together
with its directory leaves nothing to judge. Symlinked or unreadable applicable
manifests are errors. Changed manifests that stack detection
would never visit, including ignored dependency/build trees and paths deeper
than six levels, are not treated as module roots.

Command-backed gates accept a content-bound success only when no path in the
affected module changed since the run. A success without observed content
retains its epoch, which is compared with the latest write in the module's
effective scope. Package-script checks use
the nearest matching package owner, so a later write in another package does not
expire independent evidence. Root gates use the supplied changed paths. Legacy
zero-epoch successes remain valid only when the required write epoch is zero;
exact index-bound proofs retain their explicit trusted epoch. Runtime evaluation
and completion input identity share this causal evidence, including normalized
command equivalents.

| Gate type | Contract | Authority surface |
|---|---|---|
| `repository_layout` | Allowed, required, forbidden, hidden, and reserved root ownership | Full repository root |
| `generated_reference` | Configured generator check has current successful command evidence | Current session |
| `language_boundary` | Changed files use configured extensions inside configured zones | Matching changed files |
| `dependency_pins` | Changed package JSON dependency manifests use exact semantic versions or explicit protocol prefixes | Matching changed manifests |
| `package_scripts` | Every configured script that is actually declared and non-empty has current successful evidence from the configured or sole detected package manager; runner case and whitespace variants are normalized, while absent scripts stay optional | Matching package manifests, including inherited workspace manager evidence |
| `network_boundary` | Changed source sites have a nearby executable guard marker or reasoned path exemption; comments and interpreted or raw strings do not count | Matching changed files |
| `process_boundary` | Changed process-spawn sites have a nearby executable hardening marker or reasoned path exemption; comments and interpreted or raw strings do not count | Matching changed files |
| `substantive_proof` | Fresh measured samples parsed from the referenced evidence, computed aggregate, threshold result, live command, and evidence hash agree | Full configured proof manifest |
| `live_verification` | Every or any configured command has current successful evidence | Current session |
| `go_concurrency_boundary` | Changed production Go files contain no unowned bare `go` statements | Matching changed Go files, parsed with the Go AST |
| `go_format` | Changed Go files are byte-identical to Go standard-library canonical formatting | Matching changed Go files |
| `source_hygiene` | Changed shipped source contains no leading implementation-debt markers or language-specific unimplemented sentinels; quote/comment state and case-folded sentinel comparison share one forward scan per line | Matching changed source files |

Network and process guard scans use one forward lexical pass per file. They
recognize hash comments only for languages that own that syntax and track slash,
HTML, HEEx, and PowerShell block comments across lines. Interpreted, raw, and
multiline strings are masked across lines as well, so neither sites nor markers
inside non-executable text can satisfy a guard. A leading `*` is ignored only
inside an actual open block comment, so dereference and multiplication code at
the first non-whitespace character still triggers configured site checks.

Example:

```yaml
rules:
  - id: repository-assurance
    kind: require_assurance
    mode: block
    when_paths: ["src/**", "package.json"]
    message: Changed production surfaces must satisfy native assurance.
    assurance:
      - id: production-language
        type: language_boundary
        scan_paths: ["src/**"]
        allowed_extensions: [".go"]
        exemptions:
          - path: "src/fixtures/**"
            reason: Protocol fixtures are intentionally non-Go.
      - id: dependency-pins
        type: dependency_pins
        applicable_if: ["package.json"]
        manifest_paths: ["package.json"]
        dependency_sections: ["dependencies", "devDependencies"]
        allowed_version_prefixes: ["workspace:", "file:"]
      - id: verification
        type: live_verification
        commands: ["go test ./...", "go vet ./..."]
        command_policy: all
```

`generated_reference` and `live_verification` use `command_policy: all` by
default or `command_policy: any`; compiled locks must contain one of those two
values and malformed values fail during runtime-plan loading.

Substantive proof files use `format_version: "1"`. Each proof record requires a
unique ID, subject, current successful command, `outcome: "pass"`, aggregation
(`last`, `mean`, `min`, `max`, `median`, or `p95`), comparator (`lt`, `lte`,
`eq`, `gte`, or `gt`), numeric threshold and actual, measured samples, an
RFC3339 verification time, and a repository-relative evidence path plus its
SHA-256 as exactly 64 lowercase hexadecimal characters without surrounding
whitespace. Evidence bytes must use one supported sample-bearing form: UTF-8 text
starting with `measured samples:` followed by comma-separated finite numbers
(the `benchmark samples:` prefix is also accepted), a JSON object with
only a `samples` number array, or a JSON number array. Reconc parses that
evidence and requires the exact ordered finite sample sequence to equal the
declared samples before recomputing the aggregate, comparing it to both the
declared actual and threshold, rerunning no command itself, and accepting the
evidence hash. Omitting `max_age_hours` applies the 24-hour authoring default; an
explicit `max_age_hours: 0` disables only the staleness limit. Invalid timestamps
and timestamps more than five minutes in the future always fail.

Native assurance is intentionally bounded: 20,000 changed paths, 4,096 unique
files, 4 MiB per file, 32 MiB total reads, 50,000 applicability or reserved-dir
walk entries, and 50 returned findings plus one explicit omitted-count marker.
An unreadable or over-budget authority surface is an error and fails closed.
Separate native-assurance rules in one policy observation share lazy module
discovery, scoped module state, and file facts, while each rule keeps its own
file and read budget: a rule is charged for every file it lists or reads,
including facts another rule already loaded, so its outcome never depends on
rule order.
Successful command evidence is converted once for that observation.
Matching gates reuse one canonical path resolution and one bounded in-memory
file snapshot per evaluation, so overlapping source gates do not reread the
same bytes from the SSD. The assurance reader obtains bytes and opened regular
file metadata from one identity-checked `boundedio` snapshot; file and byte
budgets charge that opened snapshot once rather than trusting a pre-open path
stat. The per-evaluation fact graph also reuses normalized
path classes, validated glob decisions, line indexes, package JSON objects,
and compatible Go syntax and canonical-format facts. Package scripts and
dependency pins share one package JSON parser and accept either ordinary UTF-8
JSON or exactly one leading UTF-8 BOM; a second or embedded BOM remains invalid.
A configured package manager that is missing or mismatched fails explicitly.
Package-script gates memoize each inspected directory's identity, normalized
manager signals,
and parent ancestry within the evaluation; sibling manifests reuse shared
lockfile observations while identity changes invalidate only the affected
chain. Nearest-manager precedence, mixed-manager ambiguity, and partial errors
remain manifest-specific and deterministic. For at least 32 matching Go files,
CPU-only parsing and formatting may use at most four workers
after bodies and byte budgets are claimed deterministically. Findings and
operational errors remain ordered by gate declaration and sorted path, and no
assurance worker starts a process or network request.
Network and process gates are deterministic source heuristics, not semantic AST
proofs; select narrow site patterns and guard markers, and use explicit
reasoned exemptions where language-specific control flow cannot be expressed.
`go_concurrency_boundary` parses only changed matching `.go` files with the Go
standard-library parser and fails closed on invalid source. A local goroutine
is accepted only when the same function proves matching `WaitGroup.Add` before
launch and `WaitGroup.Wait` after launch, plus deferred `WaitGroup.Done` either
inside an inline function literal or inside a uniquely resolved same-file named
worker with the matching `*sync.WaitGroup` parameter. Unresolved, external,
ambiguous, or non-deferred named workers fail closed; other ownership models
require a reasoned path exemption. `go_format` uses
the Go standard-library formatter over the same bounded file snapshot and
fails closed on invalid Go. Both run through `go-assurance`; formatting covers
tests while concurrency excludes tests, and both exclude `vendor/**`.

The default `agent` pack is deliberately stack-neutral. It requires agents to
read the repository context before writing and keeps public documentation in
sync with changed public behavior. It does not guess a language, package
manager, source-hygiene policy, test command, or build command. The default
pack handles generated-output boundaries only. Explicit assurance packs own
language-specific hygiene, formatting, concurrency, architecture, performance,
and repository checks.

## Go-Only Action Plane

RECONC-0008 remains Draft. The implementation provides strict
`actions` authoring, canonical format-7 compilation, deterministic lowering of
legacy `mcp` declarations, immutable typed matcher programs, a derived MCP
compatibility view, `reconc why action`, and the transport-neutral deterministic
action evaluator. It also implements canonical authority-bound one-time
approval requests and receipts plus private atomic approval consumption, and a
separate privacy-bounded retained Action Ledger. `reconc mcp gateway` owns one
operator-selected downstream stdio MCP process and applies those controls to
every tool call routed through it.
`reconc impact` invokes that production evaluator for strict offline action
scenarios, exact current and approval-state assertions, candidate deltas,
completeness, privacy, exact inspection evidence, detector deltas, and reviewed
newly-allowed or newly-blocked gates. The internal Go inspection core performs
strict MCP result decoding, local output-schema validation, deterministic
selected-field scanning, fingerprint-bound annotation trust, and bounded result
withholding. Output schemas use local Draft 2020-12 without remote references
and a bounded RE2-compatible pattern subset. Every returned content block must
be fully selected or explicitly type-allowlisted; unselected structured
content, metadata, unknown content, and untrusted annotations fail closed, and
the core emits only payload-free evidence or a bounded withheld result.
`actions.detectors` binds the built-in detector-pack ID and digest, exact
phase-compatible RFC 6901 fields, categories, dispositions, schema policy,
supported content policy, exact fingerprint-bound annotation trust, and hard
inspection limits into the format-7 plan. `reconc action log tail|stats|verify|export` reads the verified
Action Ledger without creating missing state. Offline simulation and retained
fixtures remain non-enforcement evidence; only explicitly routed gateway calls
cross the live tool-call interception boundary.

Public repository-comparison actions normalize repository-root references and
redact every boundary-delimited POSIX, Windows drive, UNC, or file-URL
absolute-path span before JSON publication, including multiple punctuated spans
in one token.

The upstream transport rejects duplicate request IDs, reserved correlation
metadata, malformed tool parameters, and transform-size overflow with bounded
request-local JSON-RPC errors, without forwarding those calls or terminating
later valid traffic. Framing corruption, transport failure, and exhausted
internal correlation identity remain connection-fatal.

The implementation also provides trusted operator and host context
bindings, domain-separated HMAC identities, explicit key leases and rotation
blocking, compiled cumulative budgets, evaluator budget snapshots, and a
private bounded multi-process action-state store. Budget reservations are
created before dispatch and can be released before dispatch, committed after
dispatch, settled terminally, or retained as indeterminate after uncertain
outcomes. The store rejects stale identities, malformed or oversized state,
clock rollback, partial publication, symlinks, special files, permission drift,
counter overflow, duplicate calls, and capacity oversubscription. This is an
enforcement primitive used by the gateway; it does not make direct MCP or
framework calls enforced. Durable reservations live only under the
operator-selected `RECONC_HOME`, never in the repository, and are opened only
when an operator launches `reconc mcp gateway`; compiling or refreshing policy
adds no live interception or implicit state mutation. A filesystem root is
never accepted as `RECONC_HOME`, and an existing selected root must already be
private because Reconc never changes its permissions implicitly.

Healthy status and state-version reads validate repository and key identity
under concurrent shared state locks. A detected recovery journal releases the
shared lock before acquiring the exclusive transaction lock, then revalidates
and recovers the complete snapshot before returning it; cancellation and lock
timeouts remain bounded.

A budget counts per tool: one that selects three tools gives each of them its whole
limit, separately for every principal, credential set, and downstream server. A blocked
call names the exhausted budget and when it has room again.

`max_result_bytes` is optional on a tool declaration. Omission is represented
as zero only inside the Go `Tool` value; serialized policy and lock values must
be integers from 1 through 8 MiB, and an explicit zero is invalid. A
`result_bytes` budget may select only a tool with that declaration. Its
pre-dispatch reservation charges the exact declared maximum; terminal
settlement may reduce the charge to the actual result size, while excess raw
result bytes are withheld. When `reconc action reconcile` closes a call whose
result size is unknown, each applicable budget consumes its own reserved
result-byte ceiling independently; a narrower scope is never charged another
scope's wider reservation.

Each state transaction is read through one private regular-file snapshot and
retains that exact file identity through recovery. Final journal cleanup opens
the private parent as a rooted handle, revalidates the parent and journal
identity immediately before removal, and synchronizes the same bound parent;
replacement or symlink substitution is preserved and reported as a recovery
failure.

The action-state owner issues an approval request only after the current
evaluator still returns `require_approval` and an exact applicable budget
reservation is live. The request binds one call, policy and lock, executable,
server and tool contract, trusted principal and context, credential labels,
selected keyed argument identities, taint, repository effect, rule trace,
reservation, issuance, expiry, and nonce. A canonical Ed25519 receipt may
approve or reject that exact request and binds its own canonical signing time
inside the request validity interval. Verification revalidates current trusted
bindings under the state lock, accepts only a key allowed and active at that
signed time by an operator-owned registry, and consumes the receipt at most
once in the same durable transaction that commits its approval budget charge. Malformed,
expired, replayed, cancelled, rejected, unavailable, stale, or unpersistable
transitions fail closed. Reconc ships no public approver or dashboard.

Authority is not repository policy. The registry must be a bounded private
regular file outside the canonical repository; the private signing key and
confirmation UI must be outside the agent's authority. `actions.approvals`
selects bounded safe summaries and keyed identities for informed disclosure,
not who may approve. The state consumer accepts only the opaque result of that
trusted registry loader, never registry bytes or keys from a call or repository
input. MCP `2026-07-28` input-required can transport the request,
sealed retry state, and signed receipt, but an unsigned client response has no
authority. MCP `2025-11-25` clients with standard form elicitation can transport
the same signed receipt in one bounded `elicitation/create` exchange. Clients
without the required capability or valid response receive a bounded
approval-required failure.

The registry that `--approval-authorities` names is one JSON object:

```json
{
  "schema": "reconc.action-approval-authorities/v1",
  "format_version": "1",
  "authorities": [
    {"id": "alice", "public_key": "<raw Ed25519 public key as unpadded base64url>", "active_from": "2026-01-01T00:00:00Z"}
  ],
  "authority_policies": [
    {"id": "default", "authority_key_ids": ["alice"]}
  ]
}
```

`--approval-policy` selects one entry of `authority_policies`, whose keys may sign. An
authority may carry `revoked_at`; a receipt counts if it was signed while its key was
active. Times are UTC. Authorities, policies, and key IDs are sorted by ID, and the file
holds canonical JSON without a final newline. It lies outside the repository, in a
directory that only its owner can open:

```bash
mkdir -m 700 ~/reconc-approvals
jq -cSj . registry.json > ~/reconc-approvals/authorities.json
chmod 600 ~/reconc-approvals/authorities.json
```

Startup, pre-work, and a cancellable 30-second gateway sweep atomically expire
abandoned pending waits so their pre-dispatch reservations, retained gateway
buffers, and bounded pending capacity do not remain stranded. Expired gateway
records stay reserved for retry until their ledger approval, budget, settlement,
and withheld-delivery transitions complete; cleanup errors remain surfaced and
retriable. Transition evidence contains only safe labels, timestamps, counters,
and bound identities, never raw selected values, receipts, credentials, or
private keys.
Terminal pre-call approvals persist the actual denial-budget consumption and
capacity-exhaustion diagnostic in the same transaction as cancellation or other
blocked finalization. Recovery returns that accounting without charging again;
ledger retries use the persisted terminal reason and actual consumed count,
including partial consumption across matching budgets. Legacy terminal records
without this optional accounting remain readable, but their historical count
and diagnostic are unavailable; an enabled ledger refuses to invent a missing
denial delta. Post-result cancellation does not charge a pre-call denial.
An ordinary blocked pre-decision may still be followed by its reservation and
denial evidence. If a checkpoint already summarized that call as terminal, the
ledger revalidates the retained chain and complete request history before
accepting those transitions; genuinely terminal calls cannot be reopened.
When `reconc action reconcile` closes the calls of a gateway that no longer
runs, every pending approval bound to those calls becomes terminal
`unavailable`, the persisted approval-budget reservation is released, and the
call reservation becomes indeterminate in the same crash-recoverable state
transaction. `unavailable` records authority unavailability and sealed request
state for such a record is permanently non-consumable. A second transaction then
closes each call with its complete reserved charge and frees its concurrency
slot. The command requires the exclusive identity-key lease, which no running
gateway leaves available.

The action ledger uses
`$RECONC_HOME/projects/<repository-key>/action/ledger.jsonl`, two bounded
archives, `ledger.head.json`, `ledger.checkpoint.json`, and private lock and transaction files. Its nine
typed events cover request acceptance, pre-decision, approval and budget
transitions, dispatch, downstream outcome, result inspection, final delivery,
and terminal failure. Domain types and strict validation exclude raw arguments,
results, headers, credentials, environment values, stderr, prompts, and
arbitrary metadata. Selected values are represented only by domain-separated
keyed identities. Selection is phase-exact: `pre_call` may bind only argument
fields, `post_result` only result fields, and progress or observation events no
selected fields. Each identity also binds its declaration index and repository
identity, preventing cross-policy, cross-declaration, and cross-repository
correlation. Unavailable identity makes the evidence incomplete with no plain
digest fallback. The chain is tamper-evident within retained evidence, not
immutable or deletion proof against the filesystem owner.
`actions.ledger` selects recording mode `required`, `best_effort`, or `off`,
one declaration, exact, or keyed tool-identity mode, and bounded selected
argument or result pointers. In `required` mode the gateway records the
accepted request and pre-decision before downstream dispatch or fails closed
without invoking the tool. Budget ledger transitions mirror persisted state
changes: a `denied` event binds the live reservation it closes, the released
reserved capacity, and denied-count consumption only. When a reservation is
refused because a budget is already exhausted, the blocking `pre_decision` is
the complete fact; the ledger never fabricates a reservation or counter delta.
Every live file, archive, lock, journal, and recovery backup is bound to the
same private-filesystem contract as action state: existing ownership, mode, or
ACL drift fails without repair, while each newly created or atomically replaced
file is secured and revalidated. On Windows this requires a protected,
current-user-only DACL for every durable and recovery path. A missing lock is
secured and verified as a private candidate before its final path becomes
visible; concurrent creators converge on that one published lock before any
ledger operation proceeds.

The first append after startup, recovery, checkpoint loss or corruption,
identity-key change, or an external writer fully verifies the retained chain.
The same store may then advance an authenticated checkpoint while the exact
live/archive/head/checkpoint file set and each operating-system change
generation remain unchanged. The checkpoint binds repository and key
identities, detached head and tail, active-call records, and a rolling digest
and count of completed call IDs. It therefore scales with active calls rather
than all completed history. Unix device/inode/change-time and Windows volume,
file ID, change-time, write-time, and attributes prevent restored modification
times from making changed bytes look unchanged. Head publication precedes
checkpoint publication inside the recoverable JSONL transaction;
recovery fully verifies retained bytes before rebuilding either summary. Both
publications use ordered syncs (`F_BARRIERFSYNC` on macOS): the full sync of
the transaction's journal removal makes them durable, and until then the
journal makes recovery redo the commit.
In-process append and recovery take one checkpoint mutex before the shared
cross-process JSONL lock. Every checkpoint-cache read and publication therefore
observes a complete file-bound cache generation, with no reverse lock order in
recovery callbacks.

Action-state status and evidence views report the byte length of the already
validated persisted state buffer. They do not marshal the complete state a
second time merely to measure it. Terminal-call admission uses the canonical
sorted state index.

The action state issues every gateway call identity: `act_` and 26 base32
characters carrying the issue second, 40 random bits, and a 50-bit keyed MAC
over the repository identity and both fields. A new reservation or approval
record admits a call identity only when this state's key issued it and its
issue second lies within 15 minutes before and 30 seconds after the trusted
clock. The gateway issues the identity once the call holds its concurrency
slot, and every call ends within its 300-second maximum timeout, so a
reservation, the approval wait of at most 120 seconds, and a resumed call stay
within 12 minutes of issuance. Because the persisted trusted clock never moves backward, history
for a call whose identity is older than that window can never be needed to
reject a replay: each state transaction prunes such terminal calls unless a
retained approval references their reservation, and finished approvals whose
reservation is no longer active and whose request expired before the window.
Pending approvals, active reservations, and budget records are never pruned,
so retained history is bounded by the calls issued within the window. A new
reservation or approval is refused while it would leave less than
1 MiB below the 16 MiB state limit, and reservations plus terminal calls share
the 65,536 terminal-record capacity, so every active reservation can always be
finalized; the refusal clears as history leaves the window. These rules belong
to action state format 2. The first write to a format-1 state migrates it in
place: its random call identities fail the MAC and can never be admitted, so
finished history keyed by them is dropped, while records that a pending
approval, an active reservation, or a retained approval still needs remain.
Recovery also completes a format-1 transaction. Reconc releases that predate
format 2 refuse a format-2 state rather than misreading it.

Approval status and reason are exact, receipt provenance is all-or-none, and a
terminal budget stop cannot be bypassed by a later approval or dispatch. Unknown
dispatch or delivery state is recorded as incomplete evidence, never inferred.
Read commands create no missing ledger state; an existing durable transaction is
resolved atomically before its verified snapshot is returned.

Rotation refuses to prune a retained beginning for any active call. Tail and
stats therefore expose exact retained-history boundaries rather than silently
closing a lifecycle. Verification distinguishes whether events and calls were
evaluated for completeness from whether they were complete. Stats group only
explicit keyed run and session identities and never turn inactivity, a timeout,
or MCP connection closure into a fabricated terminal event. Export accepts only
declaration IDs or explicitly safe exact tool names; keyed or unsafe names and
selected values remain explicit omissions.

The design keeps all Reconc-owned product and adapter code in Go. The gateway
is one local, tool-only stdio MCP process around one operator-selected
downstream stdio MCP server. It invokes the transport-neutral evaluator and
inspection core before downstream dispatch and before upstream result or
progress delivery. Up to four calls prepare immutable policy and inspection
state concurrently; action-state and ledger stores independently serialize
their durable transitions. A reservation is made at the state version that its own
lock finds, so parallel calls never refuse each other; policy loading, request
normalization, repository evidence, action inspection, and ledger work are not
held behind the approval-transition mutex. When another call moved the state on
before the dispatch, an approval-free reservation is confirmed in the same
transaction that dispatches it: it checks the current governing budget
generation/window, reevaluates current state-bound inputs, and resamples
policy/server/tool/path identities.
The dispatch record carries the fresh decision and state version;
the ledger retains one pre-call decision. Approval-bound calls do not rebind
authorization across changed state. No downstream operation is retried after
dispatch, and failed recovery uses the reservation cleanup path.
A blocked result names the rules or budgets that blocked the call, the text of the
policy author, and for any other cause the next step of the operator; it repeats
nothing of the call. The result of a call that left the gateway never claims that
it was not dispatched. A call that the server answered, also with an error or a
malformed result, or whose caller has gone, is settled and returns its
concurrency slot. The wait for an approver does not count toward the timeout of
the approved call. A server that stops reading ends the call at its deadline.
Numbers reach the server and the client in ordinary notation.
Consecutive ledger events that no outside effect separates become durable in one
transaction, and several gateways of one repository follow each other through the
authenticated checkpoint instead of verifying the whole history again.
Progress uses a 16-event per-call work queue inside the 128-event and
1 MiB budgets. Notifications remain source-ordered, a slow upstream sink cannot
block the transport reader, and queue admission plus non-blocking enqueue is
serialized with closure under one lifecycle mutex. Final result processing
therefore waits for every admitted event to drain or cancel without allowing a
send after closure. LangChain launches the Go binary through LangChain's own MCP
adapter; Reconc ships no Python or TypeScript LangChain adapter.

Tool discovery and refresh use one Reconc-owned immutable published generation.
Each refresh validates the complete downstream catalog and prepares every
SDK-compatible definition before it notifies the upstream client and swaps one
generation pointer containing contracts, advertised tools, generation identity,
and its decision cache. A failed preparation or notification leaves the prior
generation untouched. The SDK server keeps only a private notification sentinel;
receiving middleware serves `tools/list` and `tools/call` from the same published
snapshot, so clients cannot observe an intermediate remove/add catalog. Catalog
pages use bounded opaque cursors over the sorted validated tool names.

### Enforce agent tool calls before execution

LangChain and any other MCP client can launch the Go-only
`reconc mcp gateway` as a local stdio server instead of connecting directly to
the downstream tool server:

```text
LangChain or MCP client
  -> reconc mcp gateway
     -> policy + trusted context + budgets + approvals + input/result inspection + ledger
        -> operator-selected downstream MCP server
```

Every explicitly routed tool call is checked before execution. Reconc validates
the advertised tool contract and arguments, resamples policy and executable
identity, decides allow, warn, approval, or block, reserves cumulative budget,
verifies one-time approvals, inspects progress and results, and records a
payload-free lifecycle. Reconc remains one Go binary; Python belongs only to
the external LangChain client and the pinned interoperability test.

**Boundary:** The Go-only `reconc mcp gateway` is live enforcement only for
tools explicitly routed through it. Direct downstream MCP connections, native
LangChain tools, and host-native tools bypass Reconc and are reported as
unenforced, never inferred safe.

### LangChain MCP interoperability

The exact supported LangChain configuration launches the built Reconc binary
as the stdio server and places the real downstream executable only after
`--`. Initialize the private identity generation once before launch:

```bash
reconc action key init --reconc-home /private/operator/reconc-home
```

```python
from datetime import timedelta

from langchain_mcp_adapters.client import MultiServerMCPClient

client = MultiServerMCPClient({
    "reconc": {
        "transport": "stdio",
        "command": "/absolute/path/to/reconc",
        "args": [
            "mcp", "gateway", "/absolute/path/to/repository",
            "--server", "downstream",
            "--expect-lock-digest", "<64-lowercase-hex-lock-digest>",
            "--principal", "langchain-operator",
            "--role", "automation",
            "--environment", "production",
            "--credential", "database-writer",
            "--run", "run-2026-08-12",
            "--session", "session-001",
            "--approval-authorities", "/private/operator/approval-authorities.json",
            "--approval-policy", "default",
            "--timeout", "60s",
            "--reconc-home", "/private/operator/reconc-home",
            "--",
            "/absolute/path/to/downstream-mcp-server",
            "--downstream-flag",
        ],
        "session_kwargs": {"read_timeout_seconds": timedelta(seconds=75)},
    }
})

tools = await client.get_tools(server_name="reconc")
```

Exactly one policy-authority mode is required. The example is
operator-pinned: replace the placeholder with the reviewed current
`.reconc/policy.lock.json` `lock_digest`. The explicit lower-provenance
alternative is to replace both `--expect-lock-digest` and its value with
`--allow-repository-managed-policy`. Never supply both or neither. Principal,
role, environment, credential labels, run ID, session ID, approval registry,
approval policy, state root, repository, and downstream argv are operator
launch inputs. A credential value is never passed through `--credential`; the
flag carries a safe label only. The approval registry and independent signer
remain outside repository and agent authority.

The supported and continuously tested matrix is exact:

| Component | Proven version or protocol | Proof boundary |
| --- | --- | --- |
| Reconc source binary | Checked source identity | Built from the checked source; its development or explicit-tag identity is verified before the test |
| MCP Go SDK | `v1.7.0` | Pinned product dependency |
| Current MCP protocol | `2026-07-28` | Pure-Go raw protocol suite |
| Legacy MCP protocol | `2025-11-25` | Pure-Go raw suite and external LangChain consumer |
| LangChain MCP adapter | `0.3.2` | Official external consumer package |
| LangChain Core | `1.5.4` | Direct tool invocation, no model |
| MCP Python SDK | `1.29.0` | Legacy protocol client used by the adapter |
| Python test runtime | `3.13.14` | Disposable local integration test only |
| Go downstream fixture | format `1` | Test-only Reconc-owned server, not a product adapter |

The external package set is installed from the hash-pinned
`scripts/tests/langchain-requirements.lock`; the test then denies socket
connections. Package download belongs to CI setup, while the proof itself uses
only local stdio. LangChain owns the adapter, Python runtime, MCP session
lifecycle, and package updates. None is linked into the Reconc binary, included
in release assets, or required by product features. Reconc depends on no
LangChain middleware, callbacks, agent state, model provider, or hosted model.
The proof calls converted tools directly and sends no repository data to a
third party.

The runtime bounds trace storage during evaluation, shares one immutable
compiled inspection pack per gateway, traverses immutable action values
without cloning child slices, reuses one freshness hashing buffer per
source batch, right-sizes evaluation-local memos, and opens one rooted source
reader per complete policy load. The MCP gateway keeps one runtime evaluator
for its lifetime: policy refreshes retain the evaluator's freshness-checked
plan cache, and repository-effect evidence evaluates the already validated
snapshot plan before the gateway's identity and policy resampling
boundaries.

A completion attempt owns one local runtime evaluator for lock validation and
full policy evaluation. The second access reuses its immutable plan only after
rechecking lock bytes and live source freshness. Each retry creates a fresh
owner; candidate snapshots, receipt binding, and fail-closed drift checks keep
their boundaries. No cache is shared across completion attempts.

Context-aware runtime-plan loads coalesce per repository without binding every
waiter to another caller's cancellation: a canceled waiter returns immediately
while surviving callers continue. The last caller marks its generation
non-joinable and removes it from the in-flight map before cancelling the
worker, so a replacement caller starts a new generation instead of inheriting
`context.Canceled`. A previously validated cached plan survives caller
cancellation or deadline during freshness observation unless lock bytes,
source identity, freshness, decoding, or another persistent fact proves it
stale. Old workers cannot delete or overwrite a newer generation's cache.
Discovery, source reads, include expansion, template
dependency resolution, source digesting, and freshness hashing check the caller
lifecycle at bounded stage and per-entry boundaries. Compatibility entry points
use a background context, while context-bearing evaluation returns the original
cancellation or deadline through the error chain.

The evaluator retains at most 32 immutable runtime plans and 128 MiB of
conservatively accounted plan graphs. A legal plan larger than that budget is
served uncached; it is not treated as a policy failure. At most four distinct
roots compile concurrently per evaluator, while same-root callers share one
joinable generation. A draining generation still occupies its slot until the
worker returns, and a replacement generation for the same root takes a new
slot rather than inheriting the cancelled worker. Transient lockfile, source,
and compiled-plan graphs remain bounded and cancellation-aware. Action decision
caches retain at most 256 results and
64 MiB of accounted result graphs. Cached results own their backing arrays;
lookup cloning happens after the cache lock is released, and oversized legal
results bypass retention while preserving the exact cache identity contract.

Action inspection consumes read-only compiled detector-policy views rather
than deep-cloning every matching policy, field list, pointer-token list, and
allowlist for each phase. Present and null selected values compute only their
final body-bound keyed identity; missing pointer states retain their explicit
state-bound identity. The common ASCII secret-candidate path uses a stack bitset
and remains Unicode-correct through a bounded fallback set. Evidence selector
admission binary-searches one canonical fact registry instead of rebuilding a
map for every control. Public fact lists remain isolated copies.

Report identity encoding and final canonical report validation stay
independent: the identity hashes compact JSON with an empty identity field,
while publication validates that binding again and emits bounded indented JSON.

`MultiServerMCPClient.get_tools()` uses fresh sessions for discovery and calls;
an explicit `client.session()` plus `load_mcp_tools()` owns one stateful
session. Reconc binds principal, credential labels, run, session, budgets,
approval replay, policy state, and ledger correlation to operator and private
state identities, not to a Python `ClientSession`. Recreating the LangChain
client therefore cannot return consumed capacity or replay a receipt.

At the LangChain boundary, policy block, approval-required, budget exhaustion,
and result withholding are error `ToolMessage` values with bounded safe text
and a stable Reconc reason code. An authoritative downstream tool error remains
a downstream tool error. Transport, session, and conversion failures raise
instead of being converted into a policy result. Structured content is exposed
as the adapter artifact; progress is forwarded through the adapter callback.
The current adapter negotiates only `2025-11-25`; its standard form-elicitation
callback returns an externally signed receipt, which Reconc verifies and
consumes before dispatch. Missing capability, callback, receipt, or authority
still fails closed. Current `2026-07-28` input-required approval is
independently covered by the pure-Go suite.

Coverage remains explicit. Only tools configured to use the Reconc gateway are
enforced. Native LangChain tools, another MCP entry that
points directly to the downstream server, and every other route that does not
launch `reconc mcp gateway` are unenforced. Reconc cannot soundly parse or
certify arbitrary Python configuration. This configuration is intentionally
**unenforced** because it launches the downstream server directly:

```python
unenforced_direct = MultiServerMCPClient({
    "direct-downstream": {
        "transport": "stdio",
        "command": "/absolute/path/to/downstream-mcp-server",
        "args": ["--downstream-flag"],
    }
})
```

The disposable integration test proves that a tool blocked through Reconc
executes through this direct configuration, then verifies that both diagnostics
retain the unenforced classification. `reconc status . --json` therefore
reports `mcp_gateway_scope: "explicit_routes_only"`,
`mcp_external_configuration: "not_inspected"`, and
`mcp_bypass_routes: "unenforced"`; `reconc doctor . --deep` emits the same
boundary in its MCP diagnostic. Those reports never turn an uninspected direct
configuration into a safe or enforced claim.

The gateway also does not claim transparent prompts, resources, sampling,
roots, tasks, HTTP, SSE, or general framework interception. A pre-call block
prevents a routed tool from executing. Post-result containment can withhold
data from the model boundary but cannot undo a side effect that already
occurred.

The compiler lowers `actions.tools`, `actions.rules`, `actions.budgets`,
`actions.approvals`, `actions.detectors`, `actions.ledger`, and
`actions.defaults` plus compatible legacy `mcp` authoring into one canonical
format-7 action plan.
It rejects unknown nested fields, ambiguous values, invalid or oversized
predicates, duplicate ownership, incompatible defaults, and unsupported
cross-field combinations. Regexes, doublestar globs, CIDRs, URL/path
constraints, JSON Pointers, and typed constants are compiled once into the
immutable runtime plan. `reconc why action .` explains the result with operand
values redacted.

`CompilePlan` owns and validates the complete immutable action representation,
including canonical indexes, compiled matchers, and its canonical plan
identity. `NewEvaluator` reuses that state directly; exported plan and rule
accessors remain defensive copies. `RevalidateCompiledPlan` is the explicit
opt-in boundary for rebuilding and revalidating canonical source state.

Budget selectors validate declaration-owned tool dimensions at compile time;
`tool_contract_digests` remains an exact runtime constraint because policy tool
declarations intentionally do not claim a discovered MCP contract digest. A
runtime budget lookup for an undeclared exact tool identity fails closed as
`tool_unclassified`; a declared tool with no matching budget remains a valid
unbudgeted action.

A glob predicate uses the doublestar syntax of path patterns. A closing brace without an opening one
is an error there too and has to be escaped as `\}`.

Each action-predicate doublestar match has one shared deterministic work budget
across all brace-expanded programs: four units times the sum of the input byte
length, compiled token count, and one terminal state per program. The shared
limit is capped at 16,777,216 units from the 4 MiB string boundary. Token
dispatch and directory backtracking consume that budget. Exhaustion produces
an indeterminate `limit_exceeded`
condition and applies the rule's `on_indeterminate` decision; it is never
reported as an ordinary non-match.

Brace expansion is admitted before materialization: one pattern may produce at
most 1,024 programs, one brace group at most 1,024 alternatives, and the
expander at most 16,384 distinct intermediate states. Its retained logical
representation also remains inside the 24 MiB compiled-plan budget. Logical
`all` and `any` evaluation skips only decisive suffixes whose provenance,
completeness, operand summary, reason strength, and complete node count can be
derived exactly without resolving request values or running operators.

Canonical action values expose exact encoded size and bounded indexed reads
without revealing mutable collection storage. Pointer traversal and redacted
operand summaries therefore do not clone arrays, objects, or encoded JSON.
Compiled path predicates retain the normalized base, volume, case-folded form,
and descendant prefix; only the request operand is normalized while matching.
Scalar-list compilation encodes each canonical sort key once.

The pure evaluator produces exactly `allow`, `warn`, `require_approval`, and
`block` with
`block > require_approval > warn > allow` precedence. Arguments and trusted
context use strict typed JSON, exact RFC 6901 pointers, deterministic predicates,
explicit provenance, fail-closed bounds, redacted bounded traces, and complete
in-memory cache identities rather than an opaque numeric risk score. Cache reuse
requires exact request, transport, tool, plan, policy, context, principal,
credential, state, approval, taint, repository-effect, phase, deadline, and
lifecycle identity plus immediate resampling. Persistent low-entropy and
secret-adjacent identities use exact domain-separated keyed identities from an
operator-owned local key. Missing, malformed, wrongly permissioned, rotated, or
unleased key material makes the dependent identity unavailable.

The gateway prepares one immutable normalized evaluation and one exact cache
identity per logical request. Lookup, evaluation, and store share that binding;
store accepts a result only when its eligible identity matches exactly. The
standalone cache methods perform their own preparation when no prepared request
is supplied.

Prepared action-decision cache lookup and store each avoid normalization and
retain only the required defensive result copy.

Action evaluation avoids a defensive operand copy for maximum 256-item
membership checks, validates and sizes an 8 MiB canonical runtime value without
heap allocation, computes normal logical-condition summaries only when a trace
can use them, and memoizes exact root sizes within one evaluation. A late
normalization failure does not repeat normalization or cache-identity work.

Independent enforcement requires an operator-supplied expected lock digest.
An explicit repository-managed mode is available with lower provenance and a
visible policy-tampering boundary. Repository policy can never select the
downstream executable, argv, working directory, inherited
environment, credential material, state key, or approval authority.

The inspection layer provides deterministic local argument, result, and
progress detectors, strict output-schema validation, unsupported-content
classification, and post-result withholding. The ledger layer provides
typed payload-free events, selected-field keyed identities, private atomic
multi-process append, bounded rotation, crash recovery, archive and detached-head
verification, explicit lifecycle aggregation, exact Impact Lab ledger
assertions, and verified minimized export with explicit omissions. The
`internal/actionevidence` layer builds deterministic local JSON or
Markdown from the current policy and lock identity, retained ledger integrity,
read-only budget state, reverified approval receipts, and exact Impact Lab
scenario results. Built-in versioned maps reference SOC 2, GDPR, the HIPAA
Security Rule, and the EU AI Act by control identifier and primary-source URL;
strict digest-pinned or Ed25519-signed custom maps may add selectors but cannot
set status or override evidence facts. Missing, invalid, stale, incomplete, or
out-of-window evidence is downgraded explicitly. `reconc action evidence
export|verify` reads these private action surfaces without creating or
repairing state; the report schema, control-map schema, control-map signature,
and mapping-authority registry are versioned v1 artifacts. Export requires an
explicit canonical UTC `--as-of`, records exact window and retained-history
boundaries, derives every control status from a closed evidence-fact set, and
emits no raw arguments, results, receipts, credentials, headers, environment
values, paths, or personal data. Verification rejects an `--as-of` before the
latest retained record, rebuilds current evidence, and succeeds only when every
selected mapping is `covered`. This is bounded technical evidence mapping only; organizational control operation, legal assessment, and
external assurance remain outside Reconc. The MCP stdio gateway is live only
for routed tools.
The identity key is created once and never replaced, so no key change can return
budget capacity.

The full proposed contract, exact resource limits, timeouts, failure matrix,
versioning rules, package ownership, and deterministic conformance vectors are
in
[RECONC-0008](rfcs/RECONC-0008-go-only-action-plane.md).

## Architecture

Pipeline:

```text
repo root -> ingest -> parser -> compiler -> .reconc/policy.lock.json -> runtime -> CheckReport/FixPlan/CompletionReport -> ProofBundle
                                  \-> in-memory candidate -> impactlab -> ImpactReport
                                  \-> action plan -> mcpgateway -> downstream stdio MCP tool
```

The exhaustive contributor package map is maintained in
[the architecture reference](architecture.md#package-map). The following list
summarizes the core runtime responsibilities:

- `cmd/reconc`: CLI entry point only
- `buildprovenance`: deterministic target/source build identity and byte-only binary inspection
- `internal/cli`: argument parsing and command dispatch
- `internal/action`: pure canonical action contract, strict normalized values with read-only indexed traversal, immutable matcher programs, deterministic evaluation with collection-time bounded redacted traces, and exact in-memory decision caching
- `internal/actionapproval`: canonical signed requests and receipts, operator authority registry and its trusted file loader, transport-neutral provider contract, and exact current input-required and legacy form-elicitation mappings
- `internal/actioninspect`: strict MCP result decoding, offline output-schema validation, one process-wide lazily compiled immutable and concurrency-safe detector pack, allocation-bounded content inspection, and safe withholding
- `internal/actionledger`: strict payload-free lifecycle events, private retained chain, crash recovery, exact lifecycle aggregation, and deterministic verification
- `internal/actionledgerexport`: verified synthetic minimized Impact Lab export with explicit omission and replay-completeness truth
- `internal/actionstate`: trusted context identities, key leases, cumulative budgets, atomic approval consumption, and crash-safe private state
- `internal/mcpgateway`: strict MCP framing and tool discovery, operator-bound child process ownership, live pre-dispatch enforcement, approval flow, progress/result inspection, lifecycle ledger completion, and bounded upstream delivery
- `internal/ingest`: repository discovery and one-root-handle stable source loading
- `internal/parser`: YAML-to-policy validation and normalization
- `internal/compiler`: canonical JSON lockfile generation, digesting, conflicts, migrations, compile lock
- `internal/impactlab`: strict format-2 repository/action replay corpora, exact reviewed action-delta gates, privacy and completeness checks, and deterministic current-versus-candidate comparison
- `internal/bootstrap`: deterministic canonical init plus inspect/plan/apply/verify/remove; hermetic read-only repository planning; digest-bound resolution, apply, durable recovery, and verification; portable/private receipts; repository locking; managed-block ownership; policy migration; and platform-bound binary resolution
- `harness` and `internal/harnesspack`: embedded advanced pack ownership, strict manifest/archive validation, compatibility, and byte parity
- `internal/releaseauth`: the pinned release key, Ed25519 signing, and verification
- `internal/usercli`: locked binary-plus-receipt installation, manager classification, exact PATH identity, global diagnostics, bounded release selection, atomic direct updates, package-manager delegation, and ownership-safe uninstall
- `internal/stackdetect`: shared bounded manifest/source stack discovery
- `internal/runtime`: strict lock trust, immutable typed and indexed policy plans, policy evaluation, remediation, git integration, scripts, templates
- `internal/schema`: typed per-artifact public JSON schema registry, immutable publication identities, compatibility aliases, digests, release assets, and enterprise URL resolution
- `internal/assurance`: bounded native repository assurance evaluators
- `internal/hooks`: typed hook platform and verification-surface registry, artifact generation, non-destructive install/uninstall, scaffold sync, managed activation, and diagnostics
- `internal/runtime/agentsession`: hook-runtime session state and event handling
- `internal/audit`: opt-in SHA-256-linked decision log, detached head, verification, and rotation
- `internal/atomicfile`: identity-bound atomic write-on-change publication with Unix parent fsync and rooted Windows write-through replacement
- `internal/filelock`: Unix/Windows cross-process file locking with bounded context acquisition and Unix interrupted-syscall retry
- `internal/grokacp`: strict Grok ACP client plus Unix-socket and Windows named-pipe leader steering/probing
- `internal/jsonl`: bounded, locked JSONL append and archive rings; a failed or short append is cut back to the file's prior size under the held lock, so no torn record joins the next one
- `internal/strictjson`: one validator for JSON that decides about policy or evidence; it rejects duplicate keys, trailing values, and documents beyond a depth or item limit
- `internal/pathidentity`: Unix symlink and Windows reparse-point/8.3 filesystem identity; on macOS only directories and regular files are opened for their descriptor path, so a FIFO or device never blocks resolution
- `internal/commandproof`: staged and worktree content-bound command-success receipts
- `internal/challenge`: change-matrix types, procedure, result rules, file roles, and content-bound challenge receipts without process or copy handling
- `internal/challengerun`: base choice, private copy, version placement, build checks, and bounded test runs of one challenge
- `internal/excuse`: fixed English and German phrases for the reasons that a message gives for a failing test
- `internal/sessionscan`: read-only classification of finished tasks in Claude Code and Codex logs by their claim and test evidence
- `internal/cievidence`: offline authenticated CI snapshots bound to independently required checks and an exact Git candidate
- `internal/completiongate`: final policy, candidate, command-proof, and TASK completion contract
- `internal/proofbundle`: deterministic portable JSON and Markdown completion evidence
- `internal/policyproof`: tamper-evident unresolved policy-decision receipts
- `internal/retention`: runtime storage classes, lifecycle due checks, and cleanup
- `internal/safename`: strict lower-kebab identifiers for user-controlled asset names
- `internal/presets`: bundled and user policy packs
- `internal/templates`: bundled and user rule templates
- `internal/tasklifecycle`: typed TASK profiles, validation, bounded briefing,
  recoverable transactions
- `internal/tui`: dependency-free terminal dashboard
- `internal/workstate`: repository content a command ran on, and its comparison

Key invariants:

- Deterministic JSON artifacts
- Stable schema and `format_version` fields; current and legacy contracts are registry-owned and ship under unique names, current artifact schemas span v1-v7, legacy portable policy locks use v1-v6, and current portable policy locks use v7
- Fail closed on malformed policy, stale lockfiles, schema drift, invalid globs, unsupported rule kinds, and non-portable current lock envelopes
- No core policy-runtime network calls; supported agent hosts own their
  authenticated inference traffic
- Behavior in internal packages, thin `cmd/reconc/main.go`

### Where state lives

The state model keeps global installation, repository ownership, compiled
policy, and mutable runtime evidence separate:

| State | Location or identity | Commit? | Purpose |
| --- | --- | --- | --- |
| Global installation receipt | `$RECONC_HOME/install/receipt.json` | No | Identifies the installed binary, owner, version, checksum, channel, target, and provenance. |
| Repository installation receipt | `.reconc/install.lock.json` | Yes | Defines portable ownership for bootstrap, sync, verification, and bounded removal. |
| Compiled policy | `.reconc/policy.lock.json` | Yes | Portable deterministic contract reviewed with policy-source changes. |
| Runtime evidence | Bounded repository and user state under Reconc-owned roots | No | Session events, reports, unresolved blocks, run decisions, staged proofs, liveness, and retention metadata. |
| Action budget state | `$RECONC_HOME/projects/<repository-key>/action/state.json` | No | Private keyed budget generations, consumption, reservations, terminal calls, and trusted-clock high-water state. |
| Action decision ledger | `$RECONC_HOME/projects/<repository-key>/action/ledger.jsonl*` and `ledger.head.json` | No | Private retained lifecycle evidence, archives, and detached chain head; raw arguments and results are not representable. |
| Repository run state | `.reconc/run/` | No | Durable repository-scoped autonomous switch and bounded decision log. |
| TASK control plane | Repository-configured Markdown overview and detail paths | Yes | Human-readable and machine-validated work state. |

This separation prevents a binary update from silently rewriting repository
policy, a repository sync from claiming user-owned files, or runtime evidence
from becoming a committable project artifact. Each mutating lifecycle has its
own lock, ownership check, atomic publication path, and rollback boundary.

## Agent Skill

The repo ships one compact agent-facing skill at `skills/reconc/SKILL.md` and
the same core workflow through `reconc agent-intro`. Both default entries are
bounded and progressively disclose specialized material through stable
`agent-intro --section` IDs and skill-owned `references/` files.

The skill is useful guidance, not a runtime requirement. Explicit installers
and `install-cli` publish its embedded canonical content into the
shared local `~/.agents/skills/reconc` root by default. Codex, Devin CLI,
Cursor CLI, OMP CLI, and DSH can discover this root locally when enabled. A
repository clone or downloaded archive does not install the skill, and an
installed directory does not prove a host loaded it. A host can disable the
root, use an override, or expose another skill with the same name; Cursor does
not sync the shared user root to its cloud/remote environments. `doctor
--global` reports receipt integrity, currentness against the running binary,
and discovery eligibility separately; it does not claim live host execution.
`reconc agent-intro` provides the core workflow without a
skill installation; `agent-intro --section integration-surfaces` explains the
integration choices without loading the entire host reference.

| Surface | Role | Required proof |
|---|---|---|
| CLI | Agent briefing, policy decisions, command receipts, and completion gates | Actual command results for the intended repository and candidate |
| Skill | Teach the workflow and evidence interpretation | Host discovery or explicit loading; no enforcement guarantee |
| Native hooks | Intercept supported actions and collect live outcomes | Exact route activation, observation, and negative enforcement probes |
| Git / CI | Validate the staged or selected Git candidate | Passing checks bound to that candidate or commit |
| MCP gateway | Govern downstream MCP calls with policy, approvals, budgets, inspection, and ledger evidence | Explicit routing through `reconc mcp gateway`; direct and host-native tools remain outside |

For shell-capable coding agents, CLI and supported hooks are the normal entry.
The MCP gateway adds value when downstream MCP tools need governed
routing. It is not a general MCP facade over every Reconc CLI command, and
ordinary CLI work does not require an additional server.

For read-only review, use inspection only. Missing or stale policy is a finding,
not authorization to initialize, refresh, change run control, or record a
completion transition. Apply existing user authorization within its scope. Build
the Reconc product from its source root with `make build`; do not bootstrap that
source repository. `make self-host` validates integration in temporary consumers.

The core workflow for Codex, OpenCode, Claude Code, Oh My Pi, Pi, ZCode, and
other coding agents is:

- begin and reenter with the versioned `session-briefing --json` contract
- collect truthful read, write, command, and claim evidence
- use `reconc next .` for remediation
- run `reconc done .` before claiming completion
- distinguish native hook enforcement from CLI self-checks

The typed platform registry is the source of truth for Git pre-commit, Claude
Code, Codex, GitHub Copilot, Cursor, OpenCode, Devin CLI, Antigravity CLI,
Kilo Code, Oh My Pi, DeepSeek Harness, Pi, ZCode, Grok Build, and Kimi Code CLI. It owns native event names,
normalized lifecycle coverage, compatibility routes, config and scaffold paths,
failure behavior, timeout budgets, output budgets, installation strategy, and
activation probes. A route whose failure behavior is blocking exits 2 when its
stdout decision cannot be written, because hosts that read a deny as exit 0
plus JSON would otherwise see an allow. `reconc hook status
[repo] [--json]` validates every registered artifact (a host config holding
only `null` installs like an empty one) and reports `absent`,
`installed`, `configured`, `degraded`, `shadowed`, or `unsupported`.
`configured` means the static configuration is complete and host-discoverable;
it is not proof that a host process executed it. JSON `surface_events` reports
the registry's per-surface documented route sets. Separate `expected_events`,
`live_events`, `unseen_events`, `last_seen`, and `last_event` fields report
the complete artifact routes and which ones a live runtime actually executed.
Liveness is stored outside the repository and each route writes at most once
every six hours.
Wrapper-dependent rows also report `runtime_binary`: selected path, resolver
source, embedded version and source digest, or a resolution/inspection error.
The complete status command resolves and inspects that binary once without
executing it. Development targets retain precedence over a valid direct pin,
then repository distributions and PATH; ambiguous distribution targets fail
before PATH fallback. Static configuration is not proof of binary freshness.
Status remediation is derived from an internal typed disposition and exact
program-plus-argv data, never from diagnostic prose. A normal install, a
managed forced repair, a user-owned conflict, a host-specific action, and no
action remain distinct. `--force` is emitted only when the installer requires
and can safely apply it without replacing an unrecognized shared wrapper;
foreign targets and ambiguous legacy duplicates receive manual ownership
guidance. Commands render as dynamically fenced POSIX-sh or PowerShell syntax,
so repository paths containing whitespace, quotes, shell metacharacters,
backticks, backslashes, or newlines remain literal copyable arguments without
breaking Markdown. Windows rendering uses `ProcessStartInfo` plus the native
Windows command-line escaping contract, avoiding Windows PowerShell 5.1's
lossy direct native-command argument binder while preserving empty arguments.
Human output keeps only the seen/expected count and last event so large route
registries do not dominate the terminal. A route counts as installed only when
the artifact carries it as a complete token: many routes are prefixes of a
sibling, for example `claude-stop` of `claude-stop-failure` and every
`<platform>-post-tool-use` of its `-failure` variant, so a text match would
hide the shorter route instead of reporting it missing.

Merge ownership is decided on what an entry executes, not on the wrapper path
appearing somewhere in its text. A user hook that only names
`tools/reconc/bin/hook` in an argument or a message stays user-owned and is
preserved, while any executable inside `tools/reconc/bin/`, including a renamed
wrapper, remains a Reconc entry that install and uninstall refuse to treat as
foreign. Generated shell resolvers, including the earlier login-shell resolver
form, are recognized only by reconstructing their complete byte-exact template;
unparseable commands and marker text alone remain user-owned. Standalone
plugins and hook files likewise require the format-defined exact first-line,
top-level object, or parsed-command signature before Reconc may replace them.
Install reports changes to owned handler or group metadata such as timeouts
and matchers. Uninstall remains exact: review and reinstall a recognized
managed shape before removing an edited artifact. Copilot upgrades recognize
nonempty subsets of known current events only when their complete commands,
type, and working directory prove ownership; marker text in a foreign command
never grants replacement authority.

Hook output that exceeds a route's byte budget still delivers a decision, on
the channel that route's host reads. Cursor, GitHub Copilot, and Grok express
deny and block as exit code 0 plus a JSON body, and Antigravity reads nothing
else, so an oversized fail-closed
result is replaced by the smallest valid envelope of that same shape and keeps
exit code 0; emptying stdout there would hand the host an undecided non-zero
exit, and on GitHub Copilot it would additionally re-trigger the installed
missing-binary fallback so two decision bodies arrive. Routes whose decision
travels in the exit code keep the empty-stdout, exit-code-2 shape, which is
also the fallback whenever no envelope fits the budget. Fail-open routes stay
exit code 0. In every case the bounded stderr keeps the runtime's own reason
when it has one and appends the byte-budget notice, because the oversized
stream is stdout and the operator needs the cause, not only the symptom.

Repository-owned third-party adapters live only in
`.reconc/runtimes/<name>.json`. Each manifest is a bounded non-symlink regular
JSON file with a reserved-safe `custom:<name>` identity, sorted exact host
routes, explicit timeout/output/failure budgets, host guarantees, and RFC 6901
field mappings. Reconc executes no manifest-supplied code, expression, shell,
template, or network action. The compiler validates the filename and manifest,
adds its digest and redacted capability summary to the lock contract, and
therefore makes any manifest edit stale until explicit refresh.
Manifest admission uses one bounded token pass for duplicate keys, field
presence, known nested shapes, and depth before one typed decode; nested generic
field maps are not re-decoded from the same manifest bytes.

`reconc hook bridge <name> <host-event> [repo]` reads one bounded host payload,
strictly validates its 8 MiB byte, 32-level depth, 65,536-member,
65,536-item, 13-mapping, and 2 MiB retained-selected-value budgets, then walks
one trie for all declared pointers. Duplicate names, invalid UTF-8 or numbers,
malformed structure, and trailing data fail closed. Unselected subtrees use
`SkipValue` and never become a generic interface tree. Reconc copies only the
selected neutral fields, checks the fresh compiled identity, reuses
the session/policy/MCP/Stop engine, emits one bounded versioned JSON
response, and records route liveness. Routes lacking pre-execution,
synchronous-response, authoritative-outcome, continuation, continuation
acknowledgement, or exact MCP identity guarantees return `unsupported` and do
not execute an enforcing handler. A custom MCP envelope reports
`input_valid: true` only after the mapped tool input is present as a JSON
object; a route without that mapping omits the claim. Public custom-runtime
responses use categorical bounded diagnostics and never echo mapped host
values, raw tool output, or operational error text. `reconc hook conform <manifest> <fixtures>`
validates request, response, timeout, failure, liveness, and privacy fixtures
offline. Generic local-agent and CI-bot fixtures ship as executable contract
tests; built-in adapters remain registry-owned.

Manifest, identity, proof, and hook-control JSON encoding errors are propagated
to their boundary. Reconc never turns an encoding failure into an empty digest,
empty body, newline-only frame, or silently allowed hook result.

### Integration per host

| Runtime | Integration |
| --- | --- |
| Claude Code | repo-local hook wiring in `.claude/settings.json` covering prompt, tool, permission, notification, compaction, subagent, session, and Stop routes, plus an `mcp__<server>__<tool>` namespace group that puts MCP calls under MCP policy |
| Codex | session start and end, prompt, tool, permission, evidence, compaction, subagent, and Stop hooks with `apply_patch` path extraction and the same MCP namespace group |
| GitHub Copilot | contract-tested repository hooks for Copilot CLI and coding agent; hard PreToolUse and Stop decisions where the host fires them; host timeouts remain fail-open |
| Cursor | one registry-generated `.cursor/hooks.json` for Agent/Cmd+K, Tab, CLI, and supported cloud routes; registry-derived `surface_events`, native prompt/subagent decisions, sessionless workspace liveness, and tool/Stop behavior remain event-specific |
| OpenCode | thin project plugin with strict `metadata.exit` shell outcomes, permission/tool/session/compaction routes, and bounded asynchronous continuation after `session.idle` (1.x) or a finished execution (2.x) |
| Devin CLI | native session, prompt, tool, permission, stop, and post-compaction hooks |
| Antigravity CLI | invocation, tool, post-tool, and stop hook coverage |
| Kilo Code | thin CLI/VS Code project plugin with strict `metadata.exit` shell outcomes and the same bounded asynchronous continuation contract as OpenCode |
| Grok Build | native lifecycle and hard PreToolUse hooks, strict ACP continuation, and leader-mode TUI steering |
| Kimi Code CLI | explicit user-global `$KIMI_CODE_HOME/config.toml` integration for the 16 decision- and evidence-carrying events of the host's twenty; repository discovery prevents global hooks from acting outside initialized Reconc repositories |
| Oh My Pi | project-local `.omp/extensions/reconc.ts` ExtensionAPI adapter with native session, prompt, approval, tool-result, generic `session_before_compact`/`session_compact`, shutdown, and synchronous `session_stop` handling, the same policy decision for shell commands the user types, and a redacted observation for Python the user runs, which no policy can decide |
| DeepSeek Harness | project-owned `.dsh/reconc.mjs` and `.dsh/reconc.patch.yml`, loaded with `npx --yes @deepseek-ai/dsh@0.1.5-rc.2 --profile headless --patch .dsh/reconc.patch.yml`; blocking pre-tool decisions, passive results, and awaited bounded Stop continuation |
| Pi Coding Agent | trust-aware project-local `.pi/extensions/reconc.ts` extension with blocking tool and user-shell interception, exact tool outcomes, lifecycle and compaction observations, an awaited `agent_before_settle` Stop gate with native continuation on Pi 1.x, and bounded asynchronous `agent_settled` continuation on older Pi |
| ZCode | project-local `.zcode/config.json` integration for all seven native hook events, process-executor transport, hard pre-tool and permission decisions, and synchronous Stop continuation |
| Declarative custom runtimes | repository-owned `.reconc/runtimes/*.json` manifests map exact host events and JSON Pointers into the neutral lifecycle; `hook bridge` reuses the same policy/session engine and `hook conform` proves the public adapter contract offline |

Cursor CLI's primary executable is `agent`; `cursor-agent` is its
backward-compatible alias. Reconc validates the executable identity instead of
trusting either command name. Current official CLI documentation establishes
`sessionStart`, `sessionEnd`, `beforeSubmitPrompt`, `preToolUse`,
`postToolUse`, `stop`, and sessionless `workspaceOpen`; the same installed
artifact can receive additional routes, but Reconc leaves them surface-
unproven until exact liveness exists. Cursor currently omits generic tool hooks
for `AskQuestion`, so that host action has no Reconc pre-action boundary.

Pi 1.x settles through the awaited `agent_before_settle` boundary: Reconc runs
the Stop gate there and continues natively by appending a hidden
`custom_message` entry, so no input is injected. Older Pi emits only
`agent_settled`, where Reconc falls back to bounded asynchronous continuation;
Pi's `sendUserMessage` API returns no acknowledgement, so Reconc reports
requested, locally failed, or suppressed delivery and never claims that a
requested continuation was accepted or completed. Both paths allow at most ten
continuations per session.

### Host Integration Truth

Static configuration, documented discoverability, and live behavior are
different facts. Reconc uses these terms consistently:

| State | Meaning |
| --- | --- |
| `configured` | The managed project artifact is present, semantically current, executable where required, and has all local activation prerequisites. |
| `discoverable` | The host contract scans that artifact path on the named surface. This does not imply a process loaded it. |
| `loaded` | A current host process emitted an initialization or session route attributable to the managed artifact. |
| `observed` | The exact named route emitted current bounded liveness evidence. |
| `enforced` | A disposable negative probe proved the named pre-action route blocked before the requested side effect occurred. Static inspection never produces this state. |
| `inferred` | Reconc maps a weaker lifecycle to a capability, such as OpenCode/Kilo `session.idle` to continuation. It is not native parity. |
| `degraded` | A required artifact, activation, route, identity, API, or live proof is missing or unproven. |
| `unsupported` | The host does not expose the required lifecycle on that surface, or Reconc intentionally has no sound behavior for it. |

These are runtime diagnostic states, not integration task states. Adapter
completion requires a pinned upstream contract, generated-artifact and offline
runtime/worker verification, documentation, and the required repository gates.
Agent-host or model-backed runs are optional diagnostics outside that acceptance.
Absent native observations never become `observed` or `enforced` claims.

`hook status` preserves the public activation enum `absent`, `installed`,
`configured`, `degraded`, `shadowed`, and `unsupported`. A Git pre-commit hook
installed at the directory selected by `core.hooksPath` reports `configured`
with that active path and no install remediation. A Git hook of another tool is `absent` and
no fault, and the detail names the file through which it calls `reconc ci`. Its
`surface_events`, `expected_events`, `live_events`, `unseen_events`,
`last_seen`, and `last_event` fields keep documented surface eligibility,
complete artifact coverage, and live truth separate. Its `observations` map
exposes only bounded, source-free metadata for observational routes; OMP
`user_python` reports count, latest timestamp, repository-relative working
directory, code byte size, and context-exclusion flag. Route markers bind the
exact liveness-state generation that still contains their route. Bounded
per-route observation files update high-frequency metadata without rewriting
unrelated liveness state; route trimming removes their marker and observation
file, and orphan observation files are never surfaced. `reconc hook verify`
owns the same registry-derived matrix. Its default offline mode creates a
disposable repository and separately verifies artifact generation,
configuration, generated wrapper or Bun-adapter transport, a real synthetic
policy decision, native response adaptation, and duration. It never invokes a
host, model, account, cloud service, or the caller's repository. Offline
verification discovers the POSIX `sh` transport on native Windows, including
Git for Windows, and normalizes generated Bun module paths with file URLs; an
absent shell remains explicitly incomplete rather than passing by inspection.
The disposable repository and homes are installed in a dedicated child process
with a minimal explicit environment: private home, cache, config, data, and
temporary roots replace host locations; PATH retains only absolute non-empty
entries behind the disposable Reconc binary; unrelated credentials, runtime
controls, and Git variables are omitted. Every disposable Git command also
disables ambient system/global configuration, hooks, prompts, and repository
redirection. Concurrent verification therefore cannot temporarily mutate or
incorrectly restore the parent process environment.
The isolated child executable uses a verified hard link when available. Its
cross-filesystem fallback streams through fixed 128 KiB buffers, hashes source
and exclusive target, and accepts the copy only while source and target type,
identity, size, mode, modification time, close result, and digest remain valid;
every failed copy removes only the target it created.
The offline `synthetic_enforced` fact is not promoted to `loaded`, `observed`,
or live `enforced`; all expected host routes remain explicitly unproven.
Complete hook-verification reports exit 0. Incomplete reports are fully rendered
and exit 2 so shell and CI consumers can use the command as a gate. Input,
runtime, report-generation, and output failures exit 1.

The cross-host template enforcement corpus lives in
`internal/cli/hook_scenario_e2e_test.go`. It compiles the real template
sources into an isolated repository, drives the generated runtime boundary,
performs a filesystem effect only after a pre-action decision, records the
post-action evidence, and evaluates Stop. The corpus keeps the following
guarantees separate:

| Scenario | Proven behavior | Guarantee boundary |
| --- | --- | --- |
| `prevention-before-effect` | `no-generated-writes` blocks a real generated-file write and the target bytes stay unchanged | PreToolUse prevention |
| `stop-only-recipe-detection` | `generated-artifact-consistency` expands to `require_script`; the source write occurs, PostToolUse records it, and Stop blocks the failing generator check | Stop detection, never pre-action prevention |
| `prior-authorization` | A blocking `ci-green` claim is recorded after the write and the next Stop passes only after the explicit claim | Prior authorization is completion evidence; it does not authorize a native write |
| `composite-prevention` | A composite rule containing a protected-path denial blocks before the effect even when another check cannot run | Composite pre-action prevention |
| `stale-repeated-tool-id` | Reusing a tool ID with a changed path is re-evaluated and cannot replay the earlier allow | Tool identity and input freshness |
| `long-session-evidence` | 72 real write and post-evidence pairs survive one session and reach a clean Stop | Bounded long-session evidence |

The same file checks every registry platform with its own generated pre/Stop
route and host envelope. Native JSON adapters run the generated command in a
child process; OpenCode, Kilo, Oh My Pi, and Pi use the Bun worker
contracts; Kimi Code remains a global receipt-bound configuration and is not
claimed as a local project execution. Copilot, Cursor, Grok, and Antigravity
decision JSON, exit-code routes, and permission shapes are asserted explicitly
per host. Generated route presence or compilation alone never upgrades a host
to `enforced`.

The explicit `--live --host KIND --surface SURFACE --allow-authenticated` mode
prepares one disposable host exercise. The installed Codex CLI on macOS/Linux
runs four native allowed/denied write/shell controls using existing authentication,
an ephemeral session, and an explicit one-off hook-trust bypass for that probe.
These controls do not establish ordinary persisted trust or the remaining routes.
The native probe is qualified for codex-cli 0.154.0 and 0.165.0. Every capture
must belong to the owned Codex run: under 0.154.0 it joins the host's process
group; codex-cli 0.165.0 starts hooks in a new session with an environment
rebuilt from its shell snapshot, so a group of another session is never joined,
the wrapper keeps its own bounded group, and the capture records its parent
process chain, which must contain the owned Codex process. That process lives
for the whole run, so its process ID names no other process while the run's
captures are recorded.
It does not change saved host configuration or resume an existing conversation.
Other surfaces require an operator-assisted exercise: text mode waits
within a five-minute execution deadline, while JSON mode returns incomplete
without reading Enter. Interrupts and termination signals cancel the probe.
Native cleanup has a separate two-second bound. The temporary shim delegates capture to the disposable Reconc binary;
it requires no jq installation. Capture records route identity, sorted top-level
field names, result class, exit code, total wrapper duration, run identity,
timestamp, and SHA-256 fingerprints of delivered input, returned control output,
and available native session/turn/call/tool-name/tool-input/command identities.
It never writes raw
payloads, prompts, tool arguments, output, secrets, or repository content.
The wrapper's stdout, stderr, and exit code are preserved for bounded successful
capture. Known event-specific JSON denials, including Cursor's exit-zero
permission response, are distinguished from an empty or unrecognized response.
Native field names are case-sensitive; aliases such as `Permission` cannot
supply a `permission` decision. Persisted capture records reject unknown fields.
A captured denial describes the hook response; host enforcement still requires
an independently linked native outcome. A separate `policy_decision` records
`pass` or `block` only from the evaluator's complete, error-free classification;
unclassified reads, malformed input, unavailable policy, and encoding failures
remain `unproven`. The timing descriptor carries this bounded metadata
without changing the host's control response. Go cannot pass that descriptor on
Windows, where policy provenance remains unproven. Missing delivery, partial matrices,
operator EOF, absent negative enforcement, unsupported direct transports, unavailable tools, and
missing executables for known local host surfaces stay degraded or unproven.
Executable availability is reported only for surfaces with an exact local
discovery contract; UI- and cloud-only surfaces are not guessed. Codex, Devin,
OMP, and Cursor CLI identification checks the reported version; Cursor also
must identify itself as Cursor Agent and prefers `cursor-agent` over `agent`.
The shared DSH discovery contract uses a resolved local `dsh` entrypoint's
`--version` and DeepSeek Harness identity in `--help`; a numeric version alone
is insufficient. The official `npx @deepseek-ai/dsh` launcher does not require
a global `dsh` on PATH. Operators who choose optional live verification can run
`npm exec --yes --package=@deepseek-ai/dsh@0.1.5-rc.2 -- reconc hook verify --live --host dsh --surface cli --allow-authenticated`
so npm exposes that package's `dsh` entrypoint to the verifier. The verifier
still requires a model-backed tool call before reporting native enforcement.
The native DSH adapter is registered separately. Executable discovery alone
does not qualify a native DSH execution or prove that a profile patch loaded.
The optional `host` object records the resolved executable, reported version,
`entrypoint_sha256`, and `identity_verified`. The Codex runner additionally
resolves and launches `runtime_executable`, fingerprints `runtime_sha256`, and
checks both files before and after execution. A launcher digest alone does not
bind every runtime dependency that a script may load. Metadata
probes have time and output bounds and never include raw failure diagnostics.
Route-only operator observations cannot establish `enforced`: a blocked hook
and missing marker files do not prove separately attempted native operations.
The optional `probe` object binds a fresh run ID and start time to the Reconc
executable digest, disposable repository identity, and sorted configuration-file
digests. Each read, allowed/denied write, allowed/denied shell, nonzero shell,
and classified MCP operation has a distinct nonce and starts unproven. Capture
installation preserves the generated wrapper's digest, and configuration drift
invalidates the exercise. Capture rejects stale or foreign run bindings,
repeated call IDs on the same session/route, contradictory decision encodings,
ambiguous JSON, and oversized input or output. Each wrapper subprocess has a
30-second capture deadline.
The native receipt additionally records process identity, start/end time, exit
status, and invocation/stdout/stderr digests. Capture binds its owned process
group. Each completed operation requires its own matching call and policy
decision, native outcome, and independent marker-content or absence check.
Native denied commands must match the host's timestamped rejection exactly;
assistant messages never prove enforcement. Both allowed controls and both
denials are required for write/shell `enforced=true`. The report remains
`complete=false` and degraded while read, nonzero-shell, classified-MCP, or
additional lifecycle qualification is missing. Prepared receipts and
operator confirmation alone do not establish native execution.
Text output includes the same host and probe objects as one escaped compact
`evidence` JSON line; JSON output exposes those objects directly.
`scripts/tests/host-integration-probe.sh` delegates to that product command and
contains no second matrix.

| Surface | Project artifact and eligible contract | Evidence boundary |
| --- | --- | --- |
| Cursor desktop Agent | `.cursor/hooks.json`; installed Agent lifecycle, tool, shell, MCP, subagent, compaction, Stop, and sessionless workspace routes | `configured` and `discoverable`; each route becomes `observed` or `enforced` independently |
| Cursor desktop Cmd+K | The same Agent-hook entries plus sessionless `workspaceOpen` when Cursor emits the corresponding lifecycle | Shared Reconc route semantics, not blanket Agent parity |
| Cursor inline Tab | `afterTabFileEdit` only; read-prevention and Agent lifecycle are intentionally absent | Successful Tab-write evidence only after that exact route is observed |
| Cursor CLI interactive | `.cursor/hooks.json` under verified `cursor-agent`; session, prompt, generic tool, specialized shell/file, failure, Stop, and workspace routes | CLI `2026.09.10-fd3934a` observed prompt, Stop, shell failure, file edit, read, and lifecycle routes in a disposable repository; MCP, subagent, and compaction remain unproven |
| Cursor CLI print mode | The same project file under verified `cursor-agent --print`; session, generic tool, specialized shell/file/MCP, failure, and workspace routes | CLI `2026.09.10-fd3934a` observed these routes with `--force` for writes and a local approved MCP server; prompt and Stop are registry-eligible but not observed in the captured print runs; subagent and compaction remain unproven |
| Cursor cloud agents | Repository hooks after a writable environment exists; session start/end, dedicated MCP, and Tab routes are unavailable; MCP calls reach only `preToolUse` as `MCP:<tool>` without a server identity, which Reconc's `preToolUse` matcher does not select, so MCP calls in cloud agents are not gated | Only documented eligible routes; no live claim without approved cloud execution |
| OpenCode CLI (1.x and 2.x) | `.opencode/plugins/reconc.js`; prompt, permission, tool, session, compaction, terminal failure, and inferred idle continuation (2.x: end of an agent execution) | Static plugin contract plus per-route liveness; continuation remains inferred |
| Kilo Code CLI | `.kilo/plugin/reconc.js` with `KILO_PURE` unset; same lifecycle classes as OpenCode | Static plugin contract plus per-route liveness; continuation remains inferred |
| Kilo Code VS Code host | The same canonical project plugin when that host loads external project plugins | CLI observations are never reused as VS Code proof |
| Oh My Pi CLI | `.omp/extensions/reconc.ts`; native session, input, tool, user-shell, user-Python observation, approval, compaction, shutdown, and awaited main-session Stop routes | OMP 18.1.18 emitted Reconc session, pre-tool, final post-tool, Stop, and shutdown routes in a disposable repository; `tool_call` and `user_bash` have blocking contracts, but native policy denial was not exercised; `user_python` is observed and never decided |
| DeepSeek Harness CLI | `.dsh/reconc.mjs` and `.dsh/reconc.patch.yml` loaded with the selected profile; blocking pre-tool decisions, passive results, and awaited bounded Stop continuation | Pinned source/profile contracts and executable offline tests verify policy denial/allow, worker failures, continuation, composition, and observational evidence |
| Pi Coding Agent | `.pi/extensions/reconc.ts`; trusted-project session, input, tool, user-shell, result, compaction, awaited before-settle Stop, settled, and shutdown routes | Static extension and saved-trust contract plus per-route liveness; `tool_call` and `user_bash` can enforce before host action, while settled continuation remains inferred |
| ZCode CLI | `.zcode/config.json`; all seven native session, prompt, tool, permission, failure, and synchronous Stop routes through the documented process executor | Static workspace contract plus per-route liveness; pre-tool, permission, and Stop can block. `onError: "deny"` on `PreToolUse` refuses the tool when the hook crashes or runs too long; the host lets every other failed hook pass |
| Kimi Code CLI | User-global `$KIMI_CODE_HOME/config.toml`; the 16 decision- and evidence-carrying hooks of the host's twenty dispatch through receipt-bound bare `reconc` and discover the current repository | Generator-exact global configuration plus installation-receipt executable identity; no live claim without a real Kimi route observation |

The installed Cursor CLI `2026.09.10-fd3934a` has this per-event inventory.
“Observed” means that exact native event fired in a disposable repository;
“configured, unproven” means the Reconc project hook exists but delivery in
that CLI mode was not seen. “Excluded” means Reconc deliberately installs no
route. No route is marked Reconc-enforced by these captures: the successful
print-mode denial used an isolated custom hook to test the host response.

| Native event | Interactive CLI | Print CLI | Reconc route |
| --- | --- | --- | --- |
| `sessionStart` | observed | observed | installed |
| `sessionEnd` | observed | observed | installed |
| `preToolUse` | observed | observed; host deny control | installed |
| `postToolUse` | observed | observed | installed |
| `postToolUseFailure` | observed | observed | installed |
| `subagentStart` | configured, unproven | not fired for a Task subagent (2026.09.18) | installed |
| `subagentStop` | configured, unproven | not fired for a Task subagent (2026.09.18) | installed |
| `beforeShellExecution` | observed | observed | installed |
| `afterShellExecution` | observed | observed | installed, passive |
| `beforeMCPExecution` | configured, unproven | observed; host deny control | installed |
| `afterMCPExecution` | configured, unproven | observed; no locator | installed, unbound result is passive |
| `beforeReadFile` | host observed | host observed | excluded; no successful-read evidence |
| `afterFileEdit` | observed | observed | installed |
| `beforeSubmitPrompt` | observed | configured, unproven | installed |
| `preCompact` | configured, unproven | configured, unproven | installed |
| `stop` | observed | configured, unproven | installed |
| `afterAgentResponse` | host observed | unproven | excluded; private model output |
| `afterAgentThought` | host observed | host observed | excluded; private model output |
| `beforeTabFileRead` | not applicable | not applicable | excluded; Tab-only read hook |
| `afterTabFileEdit` | not applicable | not applicable | installed for Tab only |
| `workspaceOpen` | observed | observed | installed, sessionless |

In print mode, CLI `2026.09.18-9a7762b` runs a Task-tool subagent without
firing `subagentStart` or `subagentStop`; the subagent's own `preToolUse` and
`postToolUse` events carry a separate `conversation_id` and `session_id`.
Each of its tool calls passes the pre-tool gate, but its evidence forms its own
session that no subagent Stop gate certifies in that mode; an installed git
pre-commit hook remains the backstop for its writes.

The CLI MCP pre-event includes the stdio command locator, tool name, server
name, and JSON-stringified input. Its post-event includes the same server/tool
names and input plus `result_json`, but no locator or native call ID. Reconc can
classify and block the pre-action against an exact server fingerprint; a
locatorless post remains an unbound observation and never creates positive
repository evidence, even when an unpinned tool policy could otherwise match.
The captured native MCP deny prevented the local server effect on each attempted
call, but the whole run ended in Cursor's transport failure. Neither the
custom-hook deny nor these payload captures proves a Reconc policy denial on
the installed CLI.

Cursor's registry classifies all 21 current host events exactly once. Reconc
installs 17: `sessionStart`, `sessionEnd`, `preToolUse`, `postToolUse`,
`postToolUseFailure`, `subagentStart`, `subagentStop`,
`beforeShellExecution`, passive `afterShellExecution`,
`beforeMCPExecution`, `afterMCPExecution`, `afterFileEdit`,
`beforeSubmitPrompt`, `preCompact`, `stop`, `afterTabFileEdit`, and
`workspaceOpen`.
`beforeReadFile` and `beforeTabFileRead` cannot prove successful reads;
`afterAgentResponse` and `afterAgentThought` expand a privacy-sensitive,
non-evidentiary surface. Those four events remain explicit unsupported
dispositions and are not installed as no-ops. `workspaceOpen` is a
sessionless app-lifecycle route: Reconc validates and redacts its documented
payload, records only route liveness, creates no session or repository
evidence, and returns `{}` without plugin paths.

Cursor records positive generic tool evidence only from `postToolUse`.
`postToolUseFailure` records failure without positive read, write, or command
evidence. `afterShellExecution` contains output and duration but no
authoritative exit status, so it records liveness only. A successful Shell
`postToolUse` supplies a JSON-stringified `tool_output`; Reconc extracts its
numeric `exitCode` and rejects missing, invalid, or nonzero exits as positive
command evidence. `afterFileEdit` and `afterTabFileEdit` are successful write
fallbacks. Cursor Agent can emit
`afterFileEdit` before `postToolUse` for one write, with no tool ID on the
specialized event; Reconc pairs opposite events by generation and exact path
set before advancing write evidence. Repeated writes to the same path can
advance separately, while repeated delivery of one event does not. Tool and
subagent decisions return `permission`; prompt submission returns `continue`;
observation and workspace routes return `{}`.
Stop and subagent Stop use Cursor's bounded `followup_message` response, the
only field Cursor's stop output accepts: a failing gate, an unreadable
payload, or output over the byte budget also continues through
`followup_message` (bounded by Cursor's `loop_limit`) instead of ending the
loop, and a stop whose `status` is
`aborted` is a user interrupt. Cursor merges the responses of hooks from every
source: any `deny` wins over `ask` and `ask` over `allow`, but for other fields
such as `followup_message` the last response wins, so a `stop` hook in a
lower-priority source (enterprise, team, project, then user) replaces Reconc's
project continuation. Reconc's denials always hold; a user-level Stop hook can
end a continuation Reconc requested. The documented `subagentStop` input has no
`subagent_id`, so that route uses `subagent_id` when present and otherwise the
common `conversation_id`. A malformed or outcome-unknown post event cannot
satisfy command freshness, completion, or proof.

The CLI probe prefers `cursor-agent` and accepts `agent` only when its reported
version and help identify Cursor. It verifies the help contract before treating
either executable as Cursor, so an unrelated `agent` binary cannot create a
false host claim. The CLI probes do not exercise `AskQuestion` or native
`subagentStart` denial, so neither boundary has a live enforcement guarantee.
Cursor forum reports describe missing generic hooks for `AskQuestion` and
ignored subagent denials; they are risk evidence, not proof of a specific CLI
version's behavior:
`https://forum.cursor.com/t/cursor-cli-askquestion-tool-skips-pretooluse-and-posttooluse-hooks/161836/6`
and
`https://forum.cursor.com/t/subagentstart-hook-deny-is-not-enforced/166143/4`.

Kimi Code CLI reads hooks from the user-global
`$KIMI_CODE_HOME/config.toml`, not repository-local `.kimi-code/local.toml`.
`reconc hook install kimi-code` uses a cross-process lock and atomically
merges one marker-owned TOML block containing all 16 documented events:
`SessionStart`, `SessionEnd`, `UserPromptSubmit`, `PreToolUse`,
`PostToolUse`, `PostToolUseFailure`, `PermissionRequest`,
`PermissionResult`, `Stop`, `StopFailure`, `Interrupt`, `SubagentStart`,
`SubagentStop`, `PreCompact`, `PostCompact`, and `Notification`. It preserves
all unrelated bytes and the existing file mode, refuses invalid TOML or
managed-block drift, and creates an exact private backup before a forced block
replacement. Only exact standalone column-one TOML comment expressions define
the managed boundaries; marker-like text in values, arrays, inline tables,
multiline strings, trailing comments, and indented comments remains unrelated
content. Duplicate, nested, reversed, or unpaired structural markers fail
closed. Uninstall removes only a generator-exact managed block.

Each global Kimi command uses the versioned `receipt-v1` contract through bare
`reconc`, starts in the host-supplied project working directory, discovers an
explicit Reconc configuration, and silently returns outside initialized Reconc
repositories. Installation and status require bare `reconc` to resolve to the
regular executable named and checksum-bound by the installation receipt. Once
inside an initialized repository, the runtime verifies that its own executable
still matches that receipt before policy evaluation. Missing receipts, PATH
precedence changes, relocation, and post-install binary replacement fail with
`doctor --global` and `install-cli` remediation. The adapter strictly
validates snake_case payload identity, session, current working directory,
tool input, and error shape before entering the shared runtime. Kimi accepts
exit code 2 as the blocking result for `PreToolUse`, `UserPromptSubmit`, and
`Stop`; exit zero allows, while every other non-zero exit, crash, and timeout
is host-fail-open. Kimi sends `PostToolUse` only for a command that exited zero
and `PostToolUseFailure` for every other one, so the event itself is the outcome.
A command that moved to the background names its task in the text and has no
result. Kimi is not installed
or launched by Reconc tests; isolated temporary `KIMI_CODE_HOME` fixtures prove
generation, merge, drift refusal, dispatch, and removal.

Oh My Pi loads the generated project extension from
`.omp/extensions/reconc.ts`. `reconc hook install omp` creates that exact
marker-owned file and refuses to replace foreign content, including with
`--force`; uninstall removes only the generator-exact managed extension. The
extension registers the current typed `ExtensionAPI` routes for session start,
user input, pre-tool, `tool_result` input correlation, final
`tool_execution_end` success/failure, approval requested/resolved,
generic `session_before_compact`/`session_compact`, awaited main-session Stop,
and session shutdown. The generic pair covers manual, automatic, and
extension-supplied successful compaction without also registering the
auto-compaction attempt events. OMP task
sessions do not emit `session_stop`, so continuation is deliberately scoped to
the main session. Every Reconc Stop continuation, including a failing gate,
uses OMP's native `{continue, additionalContext}` form: OMP caps that form at
eight continuations per session, while a Claude-style `decision: "block"`
would continue without bound.

Ambient discovery is host-controlled. `omp --no-extensions` suppresses the
project extension, while an explicit `-e .omp/extensions/reconc.ts` can still
load it; installation does not override either choice. A
`disabledExtensions` entry `extension-module:reconc` suspends the loaded
extension's handlers in the running main session without a restart. Settings
layers replace arrays, so a list in `.omp/config.yml` or `.omp/settings.json`
decides over the user `config.yml` (or `config.yaml`) in the active agent
directory; `reconc hook status` reports the artifact as installed but not
running when the deciding list names the extension. Protect those files with a
`deny_write` rule such as the built-in `host-hook-config-read-only` template.
An advisor's tool calls reach the advising session's `tool_call` and
`tool_result` handlers, are gated per call, and count toward that session;
`ctx.agent` identifies the advisor, but Reconc does not split its evidence. A
tool approved for the session, or through a remembered folder or target grant
(including one kept across sessions), skips later `tool_approval_requested` and
`tool_approval_resolved` events, which Reconc only observes; the `tool_call`
gate still runs for every call. Every `ExtensionAPI`
binding owns its own worker transports, including parent and child bindings
created from the same cached module factory, and shutdown closes only that
binding's workers.

OMP `tool_call` and `session_stop` are blocking boundaries. A deny decision,
malformed decision, Reconc failure, or timeout fails closed in the host-native
response contract. A host-aborted Stop yields immediately without starting a
continuation. Approval, post-tool, compaction, and shutdown routes are
observational and fail open after bounded diagnostics. `tool_call` handlers all
see the original input, and a later extension's input replacement wins. OMP
18.1.18 has no final pre-execution gate after those replacements: with two
extensions, the later replacement executes after the earlier hook saw the
original command. Reconc cannot promise policy enforcement over changed
input when another extension runs later. The adapter correlates actual
`tool_result.input` with the final `tool_execution_end.isError` and result, so
later result middleware cannot create premature success evidence. A missing,
ambiguous, or unmatched correlation produces no positive evidence. A built-in
foreground `Bash` result with final `isError:false` and no explicit exit status
receives synthetic zero; an `async.state:"running"` background start never does.
Its later completion is not the initial tool's success. Tool output never
decides success. The adapter drains stdout and stderr concurrently under
one 8 KiB budget, rejects invalid UTF-8, kills and awaits timed-out subprocesses,
and gives shutdown observation one second inside OMP's two-second handler
budget.

DeepSeek Harness uses a repository-owned Cordis extension at `.dsh/reconc.mjs`.
`reconc hook install dsh` also writes `.dsh/reconc.patch.yml`; invoke the
supported DSH build from the repository with
`npx --yes @deepseek-ai/dsh@0.1.5-rc.2 --profile headless --patch .dsh/reconc.patch.yml`
to load it. The CLI accepts a task after these options. A global `dsh`
installation is not required. Installation does not edit a user profile and
reports complete generated files as `configured`; host loading is reported
separately as live evidence, as for every supported host.
Reinstall and scaffold refresh accept only the exact generated activation
patch. Local edits are preserved and cause a conflict before other managed
artifacts change, including with `--force`. Keep custom configuration in a
separate DSH overlay; preserve existing edits there before restoring the generated
patch and retrying. Repository sync and uninstall also refuse a drifted patch.
The overlay's `reconcGuard` service signals extension readiness; it installs no
tool guard. Native `tools/pre-execute` returns `{kind: 'deny', reason}` for
policy blocks, invalid decisions, worker errors, timeouts, and exhausted
transport capacity, and `{kind: 'cancel'}` when the call's own signal was
aborted, so a user cancellation is never reported as a policy denial. Allowed calls delegate to the next handler exactly once;
warnings retain their successful decision. DSH retains its own cancellation,
permission, and plugin behavior. Reconc does not lock host-owned execution
properties; later plugins can change input after its pre-tool evaluation.
ToolRuntime calls without an agent are outside agent-session policy and continue
without creating session evidence, as do calls owned by another repository.
The built-in read/write/edit tools retain typed input. Each call carries the
session's current directory from DSH's `workingDirectory` service, because the
`working_directory` tool moves relative file operations and new processes away
from the project directory in the session header; the header directory stays
the project and session identity. When that service is missing or fails, the
call is denied, because Reconc cannot place its relative paths or new
processes. A session can also select an execution host. Its tool calls then run
on another machine: Reconc lets them pass without a policy decision, says so
once, and never records them as evidence, while Stop still judges the local
repository. Relative native file paths are resolved
against that current directory: inside the repository they become
policy-root-relative, outside it they stay absolute. Bash running outside the
repository root is never treated as stateless root Bash. Both native
and PTC modes remain available. `run_code`, PowerShell, persistent Bash, all
terminal operations, renamed delegation tools, workflow, Ralph, external DSH
SDK/Codex/Claude/ACP providers, and compatibility bridges have no execution-mode
blacklist. They remain subject to the configured policy. PTC nested tool calls
traverse the normal DSH tool pipeline and are evaluated individually.
In-process children share the loaded services; a parent
event does not prove that an external child loaded Reconc. No provider selection
or execution-mode change is required.
Persistent Bash and commands with another workdir retain their original named
selector but are not interpreted as stateless repository-root Bash. Unknown
tools and future editor commands retain their tool identity. Explicit
`custom:dsh` selectors supply enforceable effect classification. Like other
generic-tool adapters, DSH cannot identify unconfigured MCP calls soundly;
uncertain effects remain unproven rather than being inferred.
Its `tools/result` event exposes a frozen result after host result transforms,
which is useful for observation but cannot prove the original shell exit or
file effect. Reconc therefore records DSH post routes passively and requires
trusted `reconc exec` or CI evidence for such claims. The extension awaits
session setup before each agent step and supplies compact guidance in prompt
assembly after compaction. The policy notice is a `required` prompt context, so
presets that disable optional runtime context keep it. Awaited
`agent/turn-stopping` evaluates Stop and uses the documented `agent.steer`
inbox API for one remediation per agent/turn; the steered message uses the
producer-owned source kind `reconc`, which session format v4 accepts on reopen.
Reentry carries `stop_hook_active=true`; cancellation suppresses steering.
The host rereads steering before committing the turn boundary. Lifecycle
errors and timeouts produce bounded diagnostics. The same explicit Reconc CLI
and repository CI completion requirements apply across hosts.
Pinned source/API review and executable offline policy/adapter regressions
define this integration's acceptance contract.
The DSH worker admits at most 512 active/queued calls and 128 MiB of serialized
request data in total. The single-frame limit is 64 MiB plus 64 KiB of envelope
space; bounded JSON measurement rejects oversized, cyclic, accessor-backed, or
over-deep data before frame serialization. These are transport bounds, not a
whole-process RSS limit. Stop has a worker of its own, so a long one never holds
up the tool calls of another agent. A worker that cannot start says why, for
example that the Reconc binary is missing and how to install it. Request
deadlines include admission, queue wait, and
worker startup. Each callback uses its registry route deadline across session
setup and evaluation together: 5 seconds for session setup, 10 seconds for
pre-tool policy, and 30 seconds for Stop. Canceling one session waiter does not
cancel other waiters. Expired work is canceled; pre-tool failures deny dispatch
and observational/lifecycle failures follow their fail-open policy. These
budgets bound asynchronous waiting, not host event-loop stalls or synchronous
input serialization. Cancellation removes queued frames immediately; queued policy
decisions take precedence over passive observations. Shutdown cancels the backlog
and active exchange, with at most 200 ms for an idle worker's graceful shutdown.
Worker callbacks are bound to their owning process and ambiguous failed requests
are never replayed. Session setup waiters are capped at 512 and honor cancellation.
Capacity limits follow the same per-route failure policy.
Diagnostics deduplicate the 256 most recently observed category/finding hashes;
full reason text is hashed before its display is capped at 2,048 characters.
Repeats do not consume the allowance for new findings: at most 16 new messages
are printed per 30-second window. A timed summary reports coalesced repeats,
the number of new findings exceeding that allowance, and up to four latest
overflow examples capped at 256 characters each. Disposal flushes the summary
once and clears its timer. Evicted identities can be reported again; no category
is permanently muted. Control characters are removed from diagnostic text.
Post observations carry identity/outcome metadata with an empty input object and
a bounded error message; they never retransmit complete file contents or create
material write/command evidence. Older full-input observation envelopes remain
accepted for compatibility.
An extension records repository evidence only for its own repository. Calls
associated with another repository continue without being credited to this one.

Pi discovers project extensions under `.pi/extensions/` only after project
trust. `reconc hook install pi` owns exactly `.pi/extensions/reconc.ts`, never
replaces foreign content, and never mutates `~/.pi/agent/trust.json` or the Pi
settings file. Status resolves `PI_CODING_AGENT_DIR`, canonicalizes the
repository root, applies nearest-parent saved trust, and accepts
`defaultProjectTrust: "always"` as the other persistent configured state. Both
Pi files are read through the bounded discovery contract: special files such as
FIFOs are refused instead of blocking status, the file identity must not change
between the size check and the read, and a final symlink is followed on purpose
because these are user-owned Pi configs that dotfile managers commonly link.
Interactive trust or `pi --approve` can activate one run but does not become a
static saved-trust claim.

The Pi adapter registers `session_start`, `input`, `tool_call`, `tool_result`,
`user_bash`, `session_before_compact`, `session_compact`,
`agent_before_settle`, `agent_settled`, and `session_shutdown`. Awaited `tool_call` and `user_bash` are fail-closed before
host execution. An allowed `user_bash` returns no replacement result and lets
Pi execute its own command; a denial returns a complete synthetic shell result
with exit code 2. Pi exposes no post-user-shell event. `tool_result.isError` is
authoritative, and only a successful built-in `Bash` result receives synthetic
exit code zero. Failed output never becomes an inferred exit status.

Pi's only veto of that shape is `project_trust`, which decides whether the
project is trusted at all rather than whether one tool call is permitted;
Reconc reads that saved decision instead of casting a vote in it. Pi exposes no
per-call permission event or MCP discriminator, so Reconc maps permission and
MCP policy only through the generic pre-tool identity. A nested call made
through `ctx.executeTool()` passes the same `tool_call` gate; it carries
`parentToolCallId`, and its own id (`<parent>/<n>`) keeps it distinct, so
Reconc keys every nested call by that id. Pi 1.x settles through
the awaited `agent_before_settle` boundary: Reconc runs the Stop gate there on
its own `pi-before-settle` route and continues natively by appending a hidden
`custom_message` entry with `continue: true`, so no input is injected; a
boundary whose `outcome` is `aborted` neither asks the gate nor continues. Older hosts emit only
`agent_settled`, where the adapter falls back to a fail-open bounded
`sendUserMessage` request; `sendUserMessage` returning only `void` means that
path reports requested, failed-before-call, or suppressed delivery without
claiming host acceptance. A settle whose `aborted` flag is set (Esc) never
continues. State is capped at 1,024 sessions and ten requested continuations
per session; duplicate settled events and injected Reconc input are suppressed
by generation and in-flight state. Host cancellation releases immediately.

Every registered runtime additionally carries a host event record: the event
vocabulary that host accepts, transcribed from its own published reference or
source, with the location, the revision where one exists, and the date it was
taken. A test compares each record against the registry in both directions, so
a route the host does not publish and an event the host publishes that Reconc
drops both fail. Every deliberate non-binding carries its reason in the record,
which is how "the host cannot do this" stays distinguishable from "Reconc
chooses not to". Contract fixtures pin Pi 1.3.0 at source revision
`d2e7d8b7c1d31d3661f769d5caef7ba8d50c3e03` and OMP 18.12.2 at revision
`5d72f5d3f49a802e51d04c810002eb1830440172`, both captured 2026-10-19. Pi's
blocking tool result also accepts `terminate` (since 0.84.1), a hint the host
honors only when every finalized call in a tool batch sets it. Reconc has no policy mode that
ends a session, so the adapter keeps returning `{block, reason}` and leaves the
hint unused.

An edit is judged for every file it names: `apply_patch` in the spelling and
field each host uses (Codex, Copilot, Devin, OpenCode, Kilo Code, DeepSeek
Harness, and ZCode's `ApplyPatch`), the several `paths` of an Oh My Pi `edit`,
and the files that the paths and patterns of its `ast_edit` cover before the
edit is prepared.

ZCode snapshots workspace configuration from `.zcode/config.json` when a
session starts. `reconc hook install zcode` adds `hooks.enabled=true` only when
that field is absent and preserves an explicit user `false`, which status
reports as installed but disabled. It merges the seven generated event groups
under `hooks.events` while preserving unrelated top-level keys, hook settings,
and foreign event entries. In every host's JSON file, install and uninstall keep the bytes of each value
they do not own, the order of its keys, and the indentation of the file. An
incompatible `hooks` or `hooks.events` shape fails closed; `--force` first
publishes a private content-addressed backup and then repairs only the invalid
hook subtree. Repeated install is byte-stable. Uninstall removes only exact
Reconc process entries and refuses a modified Reconc-looking entry without
mutating the file.

The process executor invokes `sh` with explicit argv
`tools/reconc/bin/hook`, the ZCode route, and `.`. Status requires the shared
wrapper, all generated entries, and `sh` on `PATH`; explicit
`hooks.enabled=false` is valid installed-but-disabled state.
ZCode exposes `SessionStart`, `UserPromptSubmit`, `PreToolUse`,
`PermissionRequest`, `PostToolUse`, `PostToolUseFailure`, and `Stop` as
one-line snake_case JSON envelopes. Hard pre-tool blocks use exit code 2,
permission denials use the native `hookSpecificOutput.decision` object, and
Stop continuation uses `decision: "block"`; malformed fail-closed requests use
the native exit-code-2 shortcut. A `PreToolUse` hook that fails or times out
refuses the tool; observation errors and every other host timeout are
fail-open. ZCode documents no exit status in `tool_response`. A finished command
without one has no result: it proves nothing, it counts as no failure, and it
leaves an earlier proof valid, so use `reconc exec` for required commands. An exit
status that ZCode does send is taken. Stop can request at most three consecutive
continuations. ZCode has no native SessionEnd or post-compaction event, and Reconc reports both as
unsupported rather than inventing compatibility routes.

OpenCode and Kilo shell success is accepted only from an integer
`output.metadata.exit`. Exit zero succeeds. Non-zero, timeout, abort, explicit
error, missing exit, fractional/non-finite/overflowing value, numeric string,
or conflicting result is failure. Stdout and stderr text never decide the
outcome. The adapters copy the validated value into the host-neutral
`tool_response.exit_code` before the Go runtime sees it.

Their `session.idle` continuation is a bounded asynchronous state machine, not
a synchronous Stop hook. It stores at most 1,024 session-safe entries, permits
at most ten accepted continuations per session, suppresses duplicate idle
events until real user/tool activity advances the generation, and never stores
prompts or model output. It calls only
`client.session.promptAsync({sessionID, messageID, parts})`, waits for request
acceptance, and never falls back to synchronous `prompt`. The generated
`msg_reconc_...` identifier correlates only the injected `chat.message`; an
unrelated user message still advances the activity generation even if the
host never reports the injected callback. Missing APIs, rejected requests,
runtime timeout/error, malformed or truncated Stop JSON, and the continuation
cap are fail-open host outcomes with bounded redacted diagnostics. The shared
Bun runner drains stdout and stderr concurrently, enforces one combined 8 KiB
budget, rejects invalid UTF-8, kills and awaits the timed-out subprocess, and
never publishes truncated JSON as a decision. It hands the event payload to the
subprocess when it starts it, so a hook that exits without reading its input
keeps its own exit code and output instead of failing on a broken pipe.
Truncation follows each route's declared error policy: blocking pre-tool and
permission routes fail closed, while post-tool observation routes remain fail
open.

MCP effects are opt-in compiler configuration:

```yaml
mcp:
  unclassified: deny
  tools:
    - platform: cursor
      tool: repository_write
      effect: repository_write
      path_fields: [/path]
    - platform: opencode
      tool: run_check
      effect: command
      command_field: /command
    - platform: kilo
      tool: external_service
      effect: external
    - platform: omp
      tool: mcp_repository_read
      effect: repository_read
      path_fields: [/path]
    - platform: pi
      tool: deploy_preview
      effect: external
    - platform: zcode
      tool: Write
      effect: repository_write
      path_fields: [/file_path]
    - platform: claude-code
      tool: mcp__filesystem__write_file
      effect: repository_write
      path_fields: [/path]
    - platform: codex
      tool: mcp__filesystem__write_file
      effect: repository_write
      path_fields: [/path]
```

Each mapping is an exact `(platform, server_fingerprint, tool)` selector.
Fingerprint presence is part of identity: a fingerprinted call never falls
back to an unqualified mapping, and an unqualified call never matches a
fingerprinted mapping. `path_fields` and `command_field` are exact RFC 6901
JSON Pointers. Repository paths must resolve inside the target repository;
missing, malformed, escaping, or wrong-typed values become unclassified and
produce no positive evidence. `external` calls never become repository
evidence.

Cursor's dedicated MCP pre-hook can enforce `unclassified: deny`. OpenCode,
Kilo, OMP, Pi, and ZCode expose exact generic tool identities but no reliable discriminator
between an unconfigured MCP tool and a built-in/custom tool, so strict
unclassified deny is unavailable on those generic surfaces. Configured exact
identities remain enforceable.

Claude Code and Codex publish no dedicated MCP event, but both name every MCP
call `mcp__<server>__<tool>` and both accept a regular-expression matcher.
Reconc installs that namespace as its own matcher group on the generic tool
events and routes it into the MCP path, so the exact selector is the identity
the host itself uses. The namespace is the discriminator those generic surfaces
lack, which makes `unclassified: deny` enforceable before execution on both
hosts. Normalized audit events record `before` or `after` independently from
the route's blocking-pre-hook capability, so paired and post-only observations
retain the same strict-enforcement identity. Only the identity and the arguments
continue past normalization; a payload that reaches the namespace route under a
built-in tool name is envelope drift and fails closed. A completed call is still
not a successful one: positive MCP evidence requires an explicit host success
result. Server locators, credentials, arguments, results, prompts, and command
bodies are not persisted in MCP status/audit.
Use `reconc why mcp .`, `reconc hook status . --json`, and
`reconc doctor . --deep` to inspect the compiled mappings, redacted
observations, and host limitation.

Before any non-Git installer write, Reconc resolves the prospective target
through the operating system's filesystem identity and rejects paths outside
the selected repository. This follows Unix symlinks and Windows reparse points,
including directory junctions, while normalizing Windows 8.3 aliases. Scaffold
sync validates every prospective artifact target before its first write, so one
escaping parent cannot produce a partial or external rollout. Forced
malformed-config backups use the complete SHA-256 content identity and
create-only publication; they are private (`0600`), file-synced, and
parent-directory-synced before the managed artifact is published. Legacy
32-bit-prefix names are reused only for byte-identical content; collisions stay
untouched and select a new full-digest backup. Every hook installer retains the
bounded source snapshot used to authorize its result. Missing targets use
create-only publication; managed updates, forced foreign replacements, merged
configs, wrapper files, and activation edits conditionally publish only while
the exact authorized bytes, filesystem identity, mode, size, and modification
time still match. The conditional writer rechecks the opened file immediately
before rooted atomic replacement, so a concurrent edit or same-byte identity
replacement fails closed and stays intact.
New generated data and executable artifacts use `0644` and `0755`; existing
artifacts retain all read/write/execute bits across unchanged and
content-updating reinstalls. An executable artifact missing owner execute gains
only `0100`. Windows retains the equivalent writable/read-only proxy because
host dispatch, not POSIX execute bits, defines executable intent there.
Hook-install JSON always exposes an explicit `success` boolean; partial failure
also retains the partial report and emits its error without claiming success.
If the shared wrapper was created or updated before direct-target setup failed,
the report preserves that exact wrapper action, the failed platform artifact as
`not-installed`, and an idempotent rerun instruction. A direct-target receipt
that reached publication before a later verification error is reported
separately by `wrapper_target_path` and `wrapper_target_action`; no failure path
claims rollback.

The registry assigns 5-second observation/session budgets, 10-second pre-tool
and permission budgets, and platform-specific Stop budgets instead of one
blanket timeout. Claude, Codex, GitHub Copilot, Cursor, Devin, Antigravity, Grok,
and ZCode generators emit those host timeouts; OpenCode, Kilo Code, OMP, and Pi
enforce them inside their adapters. OMP uses a 29-second internal Stop budget
so its fail-closed response is returned before the host's 30-second
extension-handler deadline. Every hook request is bounded by the same route
budget, keeping a tenth of it, at least half a second, to report: a one-shot
`reconc hook runtime` process bounds its single request, the persistent hook
worker each request it serves in order, and `reconc hook bridge` its request
by the custom runtime route's declared `timeout_seconds`, measured from the
bridge's start. The bound ends every session, Stop-report, run-state,
evidence-taint, and MCP-audit lock wait and every Git call of the session
runtime, and it cancels the policy evaluation, policy scripts included. When
another Reconc process holds a lock, Git does not answer, or a policy script
does not finish in time, the hook returns its own diagnostic naming those
causes, and a blocking route blocks, before the host kills it; a custom
runtime's neutral response fails closed without diagnostics.
Each runtime route caps combined process output at 8 KiB, including the one-byte
terminal newline emitted for each non-empty stdout or stderr stream. Exact-limit
decision JSON therefore reaches worker and one-shot capture intact; an envelope
that cannot fit with its framing is replaced by the route's minimal complete
fail-closed contract rather than truncated JSON.
Post-compaction recovery context is deduplicated and capped at 4 KiB. Each
packet is one final standalone envelope with an exact versioned begin line, a
lowercase SHA-256 digest of the complete bounded body, and an exact end line.
A later compaction suppresses recovery only when that digest-valid envelope is
the final non-whitespace summary block. Marker-like prose, code, paths, quoted
payloads, malformed or truncated envelopes, and packets followed by unrelated
text do not suppress recovery. Detection examines only the final 64 KiB of a
summary; a missed packet safely emits another bounded packet.
OpenCode, Kilo Code, and Pi keep one repository-owned `reconc hook worker`
child for the lifetime of their plugin instance. OMP owns the same worker per
extension binding and repository root, so cached parent and child factories do
not share lifetime state. The adapters run on Bun and on Node.js, whichever runs
their host. Format-1 newline-framed JSON
requests carry bounded IDs, event, repository, and payload fields and are
processed in deterministic order. Cancellation or route timeout kills the
child without re-evaluating the event. Failure before an event frame is written
may use the remaining route budget for the one-shot path. Transient
startup failures retry worker startup after capped 100 ms, 500 ms, and 2.5 s
delays; a proven handshake mismatch disables reuse for that plugin instance.
After an event write begins, only a valid bounded response carrying the exact
request ID acknowledges delivery. Crash, malformed response, or protocol loss
after that boundary returns an ambiguous-delivery failure and never replays the
event. A post-handshake crash or a worker that ended while idle starts another one
for the next event. After an upgrade the worker continues as the new release: it
notices before it reads the next call that its binary was replaced, and it starts that one in
its own process with the same pipes. Windows keeps the old worker until the
plugin instance ends.
A Stop may run policy scripts for many seconds. Calls of other sessions do not
wait for it; meanwhile each gets a process of its own.
Each call has one deadline that starts when the adapter receives the event, so
the wait behind another call counts. A call that expires or is canceled while it
waits leaves the queue at once and follows its route's failure policy. Shutdown
rejects new calls, gives accepted ones one second, and then ends the worker; a
late event never starts another one. Stdin EOF prevents orphans if the host exits.
The worker reuses a revalidated operating-system repository identity and an
immutable typed policy plan. Resolution eagerly freezes the filesystem object
ID before caching, including Go's otherwise lazy Windows file ID, so replacing
a repository at the same lexical path invalidates the cached handle. The root
cache retains at most eight request keys and clears deterministically before a
ninth distinct key is inserted. Concurrent resolutions share one cache lock;
every hit revalidates the cached filesystem object, while non-canonical aliases
are also re-resolved so a rebound symlink or Windows junction cannot keep the
former target alive through the cache. Each request
still reads bounded lock bytes and the complete source bundle identity:
lock-byte drift rebuilds the plan, while source drift invalidates it and fails
closed. A cached plan owns the sorted, unique, validated include-pattern recipe
and its derived glob bases from the full source load. Stable freshness checks
therefore do not reread or decode compiler configuration just to recover
includes, and they reuse ingest's bounded include expander instead of
materializing an unbounded filesystem glob. They still hash both config
candidates and all discovery markers,
sources, relevant directories, presets/global state, and custom runtimes; any
config identity or content change rejects the recipe before a full source load
decodes the new configuration. Session and taint inputs remain freshly loaded.
No daemon, socket, listener, or runtime network call is involved.
Oversized newline frames are discarded with bounded retained memory and a
bounded drain budget. A fully terminated oversized frame gets one deterministic
protocol error and the same worker continues with the next frame; missing
terminators or drain-budget exhaustion terminate the worker, preserving the
one-shot fallback only when no event request has reached the worker.
Response bytes are accumulated in the generated adapter with geometric growth,
so one-byte or irregular pipe chunks perform linear total copying. After a
response, only the unread remainder survives and the buffer remains bounded by
the 128 KiB response limit.
Concurrent session updates keep the unchanged active-session pointer on a
lock-free read fast path. If that optimistic read overlaps an atomic Windows
publication, Reconc rechecks once under the active-session lock;
persistent read or validation failures still fail closed.

Claude Code, Codex, GitHub Copilot, Cursor, Devin, Antigravity, Grok, and ZCode
generated repository configs use `tools/reconc/bin/hook` on POSIX; the wrapper
owns repo-local binary selection. Its last fallbacks are `reconc` on `PATH` and
then `~/.local/bin/reconc`, the installer's default, because a desktop
application does not inherit the `PATH` of a login shell. Without any
repository-local candidate the wrapper runs that installation at once. A
repository-local candidate must be a regular, non-symlink executable before
dispatch; on `PATH` a link works as well, because package managers link their
binaries there.

When no candidate can run, the declared error policy of the route decides, and
the answer names the installation command. A prompt, a session start, a
finished tool call, and every other observing event continue; Claude Code and
Codex show the person on each prompt that checks are off. A route that guards a
tool or a permission blocks in the form its host reads: the host's decision
document, or exit code 2. Stop blocks once and then ends the session unchecked,
since the agent cannot restore the binary by continuing; a host that does not
mark repeated Stops is released at the first one. The runtime uses the same
decision documents when it cannot read or validate an event. The wrapper is
always started through `sh` and never by naming `reconc` in a committed hook
file: that file is shared, and a machine without Reconc on `PATH` would get a
host error without an explanation. `tools/reconc/bin/.gitattributes` beside it keeps its LF
line endings in a checkout that converts text to CRLF, as Git for Windows does by default.
Agent settings that belong to the user, in the home directory or behind a link into a
repository, are refused: a host reads them in every project, and the wrapper exists only here.

Kimi Code is global and therefore
invokes bare `reconc` through a versioned runtime contract after explicit
installation verifies its receipt-owned path and checksum identity.
For development and self-hosting, the wrapper checks `.build/bin/reconc` and
root `reconc` before invoking any platform probe. A repository installation
that owns both the wrapper and an exact current-host stable binary also owns
`tools/reconc/bin/hook-target`, except in a checkout that also holds another
platform's stable binary (for example a host plus a container bind mount):
there no pin is published (by hook installation and by bootstrap) and a
managed one is withdrawn, because the pin would point the other platform at a
binary it cannot execute. `hook status` reports `degraded` when the managed
wrapper differs from the current generator, and when the wrapper resolves no
runnable binary or one whose build provenance names another platform; the
single-platform readiness probe on the hook path checks resolution only, and a
binary without provenance (a build without release flags) still counts as
runnable. The wrapper reads that one-line receipt with a shell builtin, accepts
only the five supported stable repository paths, and executes the target only
when it names the running host's binary. The host is identified without a
subprocess: `OS=Windows_NT` for Windows, `/proc/self` for Linux,
`/System/Library/CoreServices` for macOS, and the architecture from the
shell's `HOSTTYPE` (set by bash, which is `/bin/sh` on macOS) or
`/proc/sys/kernel/arch`. A pin for another platform, as a checkout shared with
a container may carry, or an unidentified host skips the pin. The accepted
target must be a regular, non-symlink executable and runs without `uname`,
a directory scan, version-glob expansion, or a `PATH` search. A missing,
invalid, foreign, symlinked, or non-executable direct target enters the
portable recovery resolver. That resolver probes the host only when
`tools/reconc/dist` or root `dist` exists, so a repository served by a global
installation reaches the `PATH` binary without spawning `uname`. It prefers the
stable platform name in those directories and accepts exactly one compatible
versioned artifact as a migration fallback. Multiple compatible versions fail
closed before PATH fallback. Transactional bootstrap, repository sync,
rollback, and removal own the receipt as `hook-wrapper-target` together with
the wrapper and binary. Cross-platform plans omit it instead of publishing a
target that cannot execute on the current host.
The development binaries and all repository-local release binaries remain
writable by the repository owner and are not re-attested on every hook event.
This resolution order is a convenience and availability contract inside the
documented non-hostile same-user model, not a security boundary against a
process that can replace repository files. Use a sandbox and protected remote
CI outside that write authority when hostile same-user replacement is in scope.
Claude Code uses its exec-form
`command`+`args` shape with `sh` as the executable and the wrapper path as its
first argument, so it does not spawn a hook shell or run a hook-launcher Git
lookup: Windows exec form needs a real executable (Git for Windows supplies
`sh`), and on POSIX `sh` runs the wrapper at the same process cost as a
shebang exec. The gating routes (`PreToolUse`, the MCP `PreToolUse` group and
`PermissionRequest`) set `onFailure: "block"`, so a hook that cannot start,
crashes or times out blocks the action or denies the permission instead of
letting it through; that requires Claude Code v2.1.295, and Claude ignores the
field on `Stop`. Claude's `PowerShell` tool is gated and recorded like `Bash`,
with its commands analyzed as PowerShell (see the shell analysis rules above),
`SessionStart` also binds forked sessions (`fork`), and a blocking Stop
carries a `{"decision":"block"}` JSON body so a diagnostic that names a missing
file is never read as a non-blocking error. Codex uses the host shell command string without a nested launcher
and sets `onFailure: "block"` on the same guarding routes, which is part of the
definition a person approves under `/hooks`; a failing or timed-out Codex Stop
lets the session end.
Cursor and Antigravity use portable non-login `sh -c` launchers with a direct
wrapper fast path before their Git fallback.
Codex bootstrap and direct hook installation manage `hooks = true` under the
`[features]` table or the equivalent root dotted key
`features.hooks = true`. The shared bounded reader uses the complete TOML
decoder for multiline basic and literal strings, comments, quoted and dotted
keys, explicit and implicit tables, inline tables, and duplicate-key rules.
Only the semantic boolean path controls activation; section-like or marker-like
text inside strings is inert. Root-level or non-boolean lookalikes fail closed.
Status also honors Codex's deprecated `codex_hooks` alias: Codex applies
feature keys in sorted order, so `hooks` overrides it, and the alias decides
only when `hooks` is absent. Direct installation rejects an explicit user-owned
`hooks = false` before any artifact write unless `--force` is supplied.
`reconc init` switches it on and says so, and a direct `bootstrap apply` reports the change
as managed drift. A file that enables the hooks already stays as it is. The entry is one block
with its own table header; keys that the user adds below that header keep it when the block goes. Forced or accepted activation records
the exact original expression inside the managed block; hook uninstall and
bootstrap removal restore that expression byte-for-byte without reformatting
unrelated TOML. A root-level `hooks=true` lookalike is invalid. The Codex CLI
contract (verified on 0.154.0, source re-reviewed for 0.163.0) includes twelve
native event groups, including root-only `SessionEnd` cleanup and advisory
`Interrupt`. Codex `main` adds the observation-only `PreModelRequest` and
`PostModelRequest` groups; Codex logs their output and never treats it as
control flow, so Reconc leaves them unbound. Codex marks new or changed hook
definitions for review and skips them until the user trusts them in `/hooks`;
whenever `reconc hook install codex` changes `.codex/hooks.json`, its next
action says so. Interruption never approves
completion or disables durable run mode. Reconc generates supported routes
with bounded 3, 5, 10, or 30 second timeouts. `SessionStart` with `source=compact`
restores model-visible context while retaining session evidence; `PostCompact`
can only emit a host warning and is not proof of context reinjection. Codex has no
separate failed-tool event. Its unified-exec `PostToolUse` response contains
command output without authoritative exit metadata, including for nonzero
exits. Reconc records no command-success evidence from that text. Explicit
compatible exit metadata is checked for consistency, and interrupted commands
never count as successful. For output-only callbacks Reconc checks the Codex
CLI 0.180.0 session log format. It reads up to 4 MiB from the tail of the
named regular file under `$CODEX_HOME/sessions` (default `~/.codex/sessions`)
and waits up to 200 ms for a complete record. One `CommandExecution` must
match the tool call, command, working directory and supplied turn, with ordered
timestamps and a status consistent with the integer exit code. The same
check uses each child's own log. Only the result enters normal command
evidence. The log is local user evidence, not independent attestation.
Use `reconc exec` if the record is ambiguous or missing, including with
`--ephemeral`.
Pre/post tool matchers cover all nonempty local function names and route the
reserved `mcp__` prefix separately, with no duplicate delivery. Permission
requests cover both paths; namespaced MCP requests use the same classified
effect policy as the MCP pre-hook and never auto-allow host approval. A wider
matcher cannot create hooks for hosted tools or transports that Codex excludes.
Codex descendants share the root's native `session_id`; Reconc uses the supplied
`agent_id` to isolate child lifecycle, local-tool, permission, and MCP evidence.
After installation, Codex must trust the project and review each exact hook
definition in `/hooks`. Codex stores each approval as `trusted_hash` under
`[hooks.state."<repo>/.codex/hooks.json:<event>:<group>:<handler>"]` in
`$CODEX_HOME/config.toml` (default `~/.codex`); the hash is SHA-256 over the
key-sorted JSON of the event label, the matcher of matcher events and the
normalized command handler (default timeout, `async`, `statusMessage` and a
non-default `additionalContextLimit`). `reconc hook status` recomputes that
hash for every command handler of `.codex/hooks.json`. An untrusted project
keeps Codex installed, not configured, because Codex then loads none of its
hooks. A hook that is disabled, unapproved or approved for an older
definition is skipped by Codex without a message; Codex stays configured,
because every regenerated definition starts unapproved, and the status
detail names each affected hook with the `/hooks` approval step. What a person
decides in an agent, such as trust, approvals, or hooks that are turned off, never fails
`init`, `bootstrap verify`, or `repo sync verify`. `init` and `status` name the open
step instead, and `status` counts it as an issue, because nothing is enforced until then. With every
definition approved it reports the approvals as verified; without a Codex
configuration or project entry it leaves host trust unverified, and an
unreadable or invalid configuration leaves Codex configured with the error and
a repair step in the status. It never
writes Codex trust and does not inspect managed-only policy.
`SubagentStop` checks that child's policy without running the parent's TASK
continuation or changing durable run mode. An unresolved policy gets one native
remediation attempt; `stop_hook_active` releases the repeated turn as explicitly
uncertified. A later child turn checks policy again. Child turn stops preserve
evidence because Codex does not send children a terminal `SessionEnd` event.
Internal and synthetic subagents expose no user lifecycle hooks.
User prompts, pre/post compaction, subagent start/stop, permission, tool, and
Stop lifecycles are routed. Codex shell calls reported as `exec_command`
(or `functions.exec_command`) are command tools whose `tool_input.cmd` passes
the same shell guard and command policy as `Bash`. `apply_patch` is routed through Reconc by
parsing patch headers from `tool_input.command`; a non-empty patch with zero
parseable file operations fails closed instead of silently bypassing the write
gate. The same rule covers every registered write tool: a payload that names a
write tool but carries no extractable file path is envelope drift, and passing
it through would skip `deny_write` and `require_read` entirely, so it is
refused rather than admitted. GitHub Copilot uses the version-1 repository hook contract at
`.github/hooks/reconc.json`. Copilot CLI and coding agent load the same
repository file, while the coding agent honors only its Linux `bash` command
in `/workspace`. Reconc generates documented PascalCase compatibility events
plus native `subagentStart`, validates the native event against the selected
route, and accepts `cwd` only when its resolved filesystem identity is the
selected repository or a contained subdirectory,
normalizes `tool_result` into evidence, and translates PreToolUse,
PermissionRequest, PostToolUseFailure, Stop, and SubagentStop output into
Copilot's exact schemas. `PermissionRequest` and `Notification` are CLI-only; cloud permission
enforcement therefore uses `PreToolUse`. The published hooks reference names
fourteen events. Reconc binds the twelve it can decide or attribute and leaves
`errorOccurred` and `userPromptTransformed` unbound; `PostCompact` does not
exist on this host and is reported as unsupported rather than generated. Copilot logs most hook failures and
continues: a non-zero exit other than 2 is fail-open for `PermissionRequest`,
`Stop`, and `SubagentStop`, and only `PreToolUse` denies on a crash. A missing
or failed wrapper on those four routes therefore emits the platform's explicit
deny or block envelope with exit 0 from the generated bash and PowerShell
commands; Copilot's timeout behavior remains fail-open on every event. PascalCase
`PreToolUse` and `PermissionRequest` match Claude tool names, while
`PostToolUse` anchors its matcher against runtime tool names, so the evidence
matcher names both (`view|bash|powershell|create|edit|str_replace_editor|apply_patch`
plus `Read|Bash|Edit|Write`). Copilot CLI also runs the repository's
`.claude/settings.json` and `settings.local.json` hooks; every Copilot input
carries a top-level `timestamp` that Claude Code inputs never do, so a Claude
route defers such an invocation to the first-class Copilot hook when it is
installed and configured and its own entry for the same native event matches
the call's tool name, and gates it itself otherwise. The same rule governs every
compatible duplicate that Cursor, Devin CLI, and Grok send to another host's
route: Reconc reads the matchers of the generated first-class hooks, compares
the native event without case (Cursor's `beforeSubmitPrompt` stands for
`UserPromptSubmit`), and defers only when an entry has no matcher or its matcher
fully matches the tool name, ignoring case. Copilot's `Bash|Edit|Write` guard
therefore leaves `MultiEdit`, `PowerShell`, and `mcp__*` calls to the Claude
route, which evaluates them. Whether Copilot runs
Claude's exec-form `command` and `args` entries as written is live-unverified.
Tool events from a subagent carry `agent_id`, `agent_type`, and
`parent_agent_id`; Reconc attributes them to the root `session_id`, as it does
for Claude Code subagents, so the parent's Stop gate covers the subagent's
work. `reconc hook status` reports the artifact as installed but not running
when the first of `.github/copilot/settings.local.json`,
`.github/copilot/settings.json`, and the user `settings.json` (under
`COPILOT_HOME`, default `~/.copilot`) that sets `disableAllHooks` sets it to
`true`; the cloud agent loads none of those files. In a Copilot CLI session with
the session sandbox enabled, repository hooks run inside the sandbox with the
agent's shell access. Reconc's session state lives under `RECONC_HOME` (default
`~/.reconc`) or `RECONC_CLAUDE_STATE_DIR`, outside the workspace, so grant that
path through
`sandbox.userPolicy` or every `PreToolUse` fails closed and `Stop` blocks until
Copilot's runaway guard ends the turn. The
managed filename is never overwritten when it contains foreign content, even
with `--force`. Static configuration and contract tests are not live proof;
only per-route liveness in `reconc hook status . --json` can establish that a
host actually executed the adapter. Cursor uses `.cursor/hooks.json` with the
registry-driven, surface-specific outcome contract defined in
[Host Integration Truth](#host-integration-truth). If Cursor also
executes compatible `.claude/settings.json` hooks, Reconc detects Cursor-native
payload markers and no-ops those non-native Claude hook invocations before they
can duplicate Cursor session evidence, but only for calls that Cursor's own
generated hooks match under the coverage rule above; Cursor's `preToolUse`
guard covers its write tools, so a Claude-route `Bash` or `NotebookEdit` call is
gated on the Claude route. Claude routes its native prompt,
permission-denied, failed-tool, Stop-failure, notification, subagent,
pre/post-compaction, and session events. Claude Code accepts 35 hook events.
Reconc installs the 17 that carry a policy decision or authoritative session
evidence, plus the `SessionStart` `compact` recovery matcher.
`PreSkillShellCommand` (Claude Code v2.1.332) covers the commands a skill runs
while it loads, which fire no `PreToolUse`. They meet the same command and
write policy; a denied command does not run, and the skill loads with the reason
in its place. Claude reports no result for them, so they never count as
evidence. Commands of the Monitor tool reach the `Bash` guard from v2.1.314 and
have no post-tool event either. Older versions ignore the event. Claude Code
hot-reloads settings files, so `ConfigChange` gates `user_settings`,
`project_settings`, and `local_settings`: a change that sets an effective
`disableAllHooks: true` or leaves `.claude/settings.json` without Reconc's
generator-exact entries exits 2, and the running session keeps its current
settings. Only the settings decide: a wrapper or binary problem that degrades
`reconc hook status` does not freeze settings edits, so the edit that restores
the managed entries goes through. Claude Code shows a blocked `ConfigChange`
only in its debug log. A change Reconc cannot evaluate is blocked too. Managed-policy changes
cannot be blocked by any hook, and skill changes cannot disable hooks.
`reconc hook status` reports the artifact as installed but not running when the
file-based managed policy (`managed-settings.json`, then `managed-settings.d/`)
sets `disableAllHooks` or `allowManagedHooksOnly`, or when the first of
`.claude/settings.local.json`, `.claude/settings.json`, and the user
`settings.json` that sets `disableAllHooks` sets it to `true`; MDM,
server-managed, and `--settings` policy stay uninspected. A Claude Stop whose
`background_tasks` lists in-flight work, or whose `session_crons` holds a
one-shot wakeup, pauses the session instead of ending it: the policy gate still
runs and blocks on violations, but repository run sends no continuation until
the Stop after that work settles. Claude Code ends a turn after eight
consecutive Stop continuations (`CLAUDE_CODE_STOP_HOOK_BLOCK_CAP` raises the
cap) and resets the count whenever Claude calls a tool. Plugin MCP tools are
named `mcp__plugin_<plugin>_<server>__<tool>`; the `mcp__.*` matcher covers
them, and policy selectors match that full name. Reconc does not read the
payload's `mcp_server.source`, so a selector written for a bare server name does
not cover the plugin-scoped tool. After `EnterWorktree`, and for subagents that
run in their own worktree, Claude Code keeps `${CLAUDE_PROJECT_DIR}` on the main
checkout while `cwd` follows the session into `.claude/worktrees/<name>`. When
`cwd` lies in a linked worktree of the same repository (its gitdir's
`commondir` names this repository's common directory), Reconc evaluates the
hook against that checkout (its policy, lockfile, session state, and Git
snapshot) only while the worktree's policy keeps every rule of the project
policy. That means the worktree is its own policy root and its compiled lockfile
either matches the project lockfile byte for byte or, compared rule by rule,
keeps every project rule unchanged and every other enforced lockfile field
identical. Added rules are allowed. Otherwise, for example when the worktree has
no policy, has no compiled lockfile, or drops or changes a project rule, the
hook stays under the project policy: commands are evaluated there, and writes
into the worktree are denied with the rules that differ. `cwd` follows every
`cd`, so it never selects a weaker policy. A write tool aimed at another linked
worktree of the repository is denied, because root-relative policy paths cannot
describe that checkout. Each checkout keeps its own session state, so a Claude
Stop that passes in the checkout `cwd` selects also evaluates every other
checkout of the project (the project root and each registered linked worktree)
in which the session recorded a write, a command, a command result, or sealed
evidence. The first checkout that does not pass decides the Stop. A changed
worktree whose policy no longer keeps every project rule holds the Stop until
the project policy is brought into it, once, and only for work there that no Stop judged.
What a Stop reports about another checkout names it, and its commands work from where the
agent is.
Submodules and other repositories are never treated as linked worktrees. The remaining
events stay unbound on purpose: they carry no decision Reconc can make and no
evidence it can attribute. `FileChanged` is the closest miss, because it
reports mutations from any source, including the user's own editor, so it
cannot establish that an agent session wrote a path. On top of those event
keys, Claude's tool events carry a second matcher group for the `mcp__.*`
namespace, which is how MCP calls reach the MCP policy path. After compaction, the context-capable `SessionStart`
`compact` matcher restores a bounded recovery packet; native `PostCompact` is
retained as an observation event because it cannot inject context. Devin uses
`.devin/hooks.v1.json`, including native `UserPromptSubmit` and
`PostCompaction`, validates each native event against its selected route, and
suppresses compatible Claude-hook duplicates. Native tool events require
`session_id`, `prompt_id`, and `tool_use_id`; SessionStart may precede the first
`prompt_id`. Native payloads need no `cwd` when `DEVIN_PROJECT_DIR` resolves to
the selected repository. Duplicate suppression of compatible Claude, Codex, or
Cursor routes on the inherited `DEVIN_PROJECT_DIR` alone applies only to
non-blocking routes; a pre-tool, permission, or Stop gate is deferred to Devin
only when the payload itself carries a Devin marker. Generated matchers cover the documented file, shell,
process, and MCP tool names. File writes and shell preflights use the policy
gate for the native input it receives. `write_to_process`, `mcp_call_tool`,
namespaced MCP, and unclassified names that reach the generated matcher are
blocked until their exact execution and correlation envelopes are qualified.
`get_output` and `kill_shell` remain passive. A denied `PermissionRequest`
answers with Devin's top-level `{"decision":"block","reason":...}`; an allowed
one prints nothing and leaves Devin's prompt in charge. A successful post
callback contributes file evidence only when its session, turn, call, and
input match one allowed PreToolUse; failed, rewritten, post-only, and duplicate
callbacks contribute no successful file evidence. Devin
`3000.10.21 (611c1cba)` reports `success=true` from `exec` for an exact
`exit 7` without a structured shell exit, so Reconc does not accept native
direct-shell success from that boolean or output text; use `reconc exec` for
authoritative shell-success evidence. On that version a native write denial
reaches PreToolUse and prevents the write, while a hook timeout or malformed
hook JSON lets a requested write execute. A correctly formed
`hookSpecificOutput.updatedInput` changes a write path and content before
execution. When one hook approves the original path and a later hook rewrites
it to a blocked path, Devin writes the blocked path; Reconc's post correlation
rejects changed-input evidence but cannot undo that host mutation. The native
hook is therefore an advisory pre-execution control under host timeout or
later input rewrites; retain the git-derived checkpoint and pre-commit gate.
Unexercised tool names remain unproven live.
Antigravity uses `.agents/hooks.json` with `PreInvocation`, `PreToolUse`,
`PostToolUse`, `PostInvocation`, and `Stop`. The Antigravity App, CLI, and IDE
all load that file; Reconc's adapter is qualified against the CLI, and App and
IDE use is unverified. The App and IDE can switch a
hook off under Settings > Customizations > Hooks, a setting Reconc cannot read,
so `reconc hook status` cannot report it. `SessionStart` stays unbound because
`PreInvocation` already starts the Reconc session before every model call.
The file tools are matched by their current names (`read_file`, `write_file`,
`edit_file`) and by the earlier ones (`view_file`, `write_to_file`,
`replace_file_content`, `multi_replace_file_content`). A command whose result
text starts with `Command exited with code N.` succeeded only with code 0.
A `run_command` call's `Cwd` is its working directory, so literal shell write
targets in its `CommandLine` are judged relative to it before the command runs.
`manage_task` with `send_input` types into a running `run_command` process
outside the reviewed command line, so Reconc denies it, as it denies Devin's
`write_to_process`; `list`, `status`, and `kill` pass. Reconc stores Antigravity PreTool
metadata as pending evidence so PostToolUse can record exact evidence when the
post payload only carries a step index/result. When the post payload names the
executed call and it differs from the call PreToolUse allowed (another hook's
`overwrite` merged new arguments before execution), the evidence records the
executed call, the post route warns, and every later PreToolUse and the Stop
of that conversation are blocked with the reason. Reconc cannot undo that host
mutation, and the hooks reference specifies neither hook order nor how
overwrites of several hooks merge, so no Reconc hook can be placed to check the
arguments that run. Removing the overwriting hook and starting a new
conversation restores enforcement. The host's `conversationId` is
the session identity and its documented 0-based `stepIdx` is a monotonic
trajectory sequence, so consumed step calls use a persisted high-water mark
instead of one tombstone per call. The mark survives PostInvocation rollover,
restart, and long invocations; pending calls still expire after 24 hours and
out-of-order posts resolve the exact pending key before replay checks. Legacy
states keep exact step tombstones until the next verified invocation boundary,
then promote them to the high-water mark. Payloads without a valid step index
use the bounded legacy tombstone map and report a recoverable capacity block
before exhaustion rather than claiming unbounded replay protection. Conflicting
reuse, stale posts, and old replays are ignored and cannot consume or overwrite
a live correlation. Live capacity pressure denies only the affected PreToolUse
event; it does not create durable repository evidence taint. Hook-config reinstall
classifies every direct or nested command independently, removes only parsed
Reconc executions, and keeps foreign siblings and Antigravity namespace entries
in their original order.
Shell and exec-form ownership use the same executable-and-argv parser;
NUL-bearing ambiguous signatures remain foreign. Non-array event values and
non-object hook containers are never silently replaced: the target stays
unchanged and install fails until `--force` explicitly authorizes the affected
values, which are then listed in `dropped_user_edits`. Existing empty files and
empty objects are reported as updates rather than creations.
OpenCode and Kilo Code
use thin Bun adapters at `.opencode/plugins/reconc.js` and
`.kilo/plugin/reconc.js`. They
route `chat.message`, hard pre-tool and permission hooks, complete
`tool.execute.after` title/output/metadata, terminal tool errors from
`message.part.updated`, pre/post-compaction, and session lifecycle. Repeated
terminal error notifications are bounded and deduplicated by tool call. They
translate host events only; policy, session state, compaction context, and
continuation decisions stay in the Go runtime. Exact shell outcomes,
subprocess bounds, and idle-continuation behavior are defined in
[Host Integration Truth](#host-integration-truth). On Windows, the adapters
invoke the extensionless POSIX wrapper through `sh`. The patch tool's
`patchText` reaches the same add/update/delete path parser as `apply_patch`,
concurrent hooks and lifecycle events share one in-flight session start, and
a `dispose` hook closes the adapter's worker.
The OpenCode file is one default export `{id: "reconc", server, setup}` that
loads on both OpenCode lines: 1.x (1.18.4 and newer) calls `server()` and
ignores `setup`; 2.x calls `setup()` and ignores `server`. `setup()` maps the
2.x domain hooks onto the same adapter: `tool` `execute.before`/`execute.after`
(a rejection fails the call; an `error` status is the terminal failure),
`permission` `evaluate` (a denial sets `effect: "deny"`), `session` `prompt`
and `compaction` (recovery context joins the compaction request's system
parts), and the server event stream, where `session.execution.succeeded` or
`failed` runs the stop gate and `session.execution.interrupted` never does.
The 2.x stream carries every session the server runs, so lifecycle events
reach the adapter only for sessions its location-bound hooks have seen; the
plugin tracks the 4096 most recently active of them, and a session's own hooks
refresh it. An event that fails is logged and skipped, so later lifecycle and
continuation events are still handled.
Continuation uses `session.prompt` with queue delivery and a metadata marker
that identifies the injected prompt. A one-shot `opencode run --standalone`
stops its private server when the run ends, so a continuation requested at
that point is reported as failed; the TUI and the background service run it.
Cursor, GitHub Copilot, Devin, Grok, and Antigravity remove every incoming
top-level `reconc_mcp` member before ordinary event reconstruction; only a
dedicated Reconc MCP normalizer or an identity-bound custom runtime can create
the shared MCP envelope. Adapter boundary failures use categorical public
messages instead of raw host values. Trusted runtime reasons are normalized to
one line and capped at 1 KiB before entering a host decision envelope.
Adapter route identities live in once-constructed registries whose lookup
returns values rather than mutable tables. Pi, Oh My Pi, and ZCode serialize
one shared normalized MCP envelope and derive success/failure through one
conversion path. Their typed payloads, Kimi Code's typed payload, and Copilot's
generic payload retain adapter-specific validation and diagnostics while
sharing the same strict single-value JSON decoder and trailing-data rejection.
Oh My Pi uses the typed Bun extension at `.omp/extensions/reconc.ts`. It
registers native `session_start`, `input`, `tool_call`, `tool_result`,
`tool_execution_end`,
`user_bash`, `user_python`, `tool_approval_requested`,
`tool_approval_resolved`, `session_before_compact`, `session_compact`,
`session_stop`, and `session_shutdown` handlers. The
extension translates only host envelopes and decisions; policy and durable
session state stay in Go. On Windows it uses the same `sh` wrapper boundary.
Pi uses the typed Bun extension at `.pi/extensions/reconc.ts`. It translates
the ten native events and host decisions only; policy and durable session
state stay in Go. Its adapter shares the bounded output, UTF-8, timeout, kill,
await, wrapper-resolution, and Windows `sh` transport contract, while preserving
the host abort signal as authoritative cancellation.
ZCode uses `.zcode/config.json` instead of a generated TypeScript adapter. Its
native `process` entries call the same repository wrapper with explicit argv,
5/10/30-second event-specific `timeoutMs` values, and `*` matchers only on
tool-bearing events. The Go normalizer validates route/event identity,
repository cwd, session, stable tool-call identity, object-shaped tool input,
authoritative post-tool success/failure fields, and Stop reentry state before
dispatch. Generated configuration and native response shapes are pinned by an
official-contract fixture; live host execution remains a separate liveness
claim.
Grok Build uses the dedicated `.grok/hooks/reconc.json` native artifact.
Its camelCase envelopes and native tools (`run_terminal_command`,
`run_terminal_cmd`,
`read_file`, `write`, `search_replace`, `hashline_*`, `grep`, and `list_dir`)
are normalized in Go instead of being routed through a Claude or Cursor
adapter. Project hooks require Grok folder trust. `reconc doctor --deep`
executes `grok inspect --json` when the artifact is installed and verifies
trust plus all 14 generated routes by exact command-token identity; route-name
prefix collisions do not count. A failed external inspection contributes at
most 1 KiB of normalized error text and one 4 KiB single-line UTF-8 diagnostic;
admitted stdout is explicitly marked when truncated and terminal controls are
removed before text or JSON rendering. Grok runs PreToolUse before its own
permission rules, so Reconc still blocks under Grok's always-approve mode.
Grok treats hook crashes, malformed output, and timeouts as fail-open unless the
hook sets `failClosed`, which the generated PreToolUse hook does.
The generated PreTool route and repo-local wrapper therefore run a bounded
five-second guard inside the host budget and convert non-zero, timed-out,
empty, multiline, or non-exact decision output into explicit deny JSON. Normal
Reconc allow and deny outcomes pass only when they are one exact valid JSON
object.

Reconc emits exact native `Stop` block JSON in the standard stock TUI without a
leader: it validates `stopHookActive`, marks eligible live Stops strict, and
emits exact `{"decision":"block","reason":"..."}` JSON. Empty clean output
allows completion. Missing, broken, or ambiguous binaries, malformed payloads,
runtime failures, and invalid non-empty Stop output become block JSON while the
wrapper can still respond. The generated Stop route uses a 600-second budget;
host timeout or OS kill before any wrapper output remains Grok-owned fail-open
behavior. Reconc treats the Stop output as synchronously enforced only when the
hook guide shipped with the installed Grok distribution contains both a
blocking Stop event row and `Stop Decision Control`; it never infers the
capability from a version string. When advertised, the host's documented
re-entry and continuation bound apply. Explicit user interrupts, API failure,
max-turn termination, and session-end reasons `channel_closed`/`shutdown` are
never continued. Subagent lifecycle remains evidence-only in Reconc because
repository TASK completion belongs to the parent session.

When the installed Grok guide documents passive Stop, optional leader mode
(`grok --leader`, config
`use_leader`, or `GROK_LEADER_SOCKET`) supplies backward-compatible TUI
continuation through protocol 1 `_x.ai/interject` over Unix sockets or Windows
named pipes. Reconc suppresses the interjection only when native Stop
capability is explicitly advertised, preventing duplicate prompts without
creating a version-based enforcement gap. The 32-attempt leader cap counts
only delivered interjections in one no-progress series; a changed material
session-event snapshot or a clean Stop resets it. Diagnostic and
block-reason wording changes do not count as progress. Every spawned child gets
exactly one `RECONC_GROK_STEER=0` entry after inherited duplicates are removed.
Initial ACP prompts and every raw or structured Stop-derived continuation must
be non-empty valid UTF-8 capped at 1 MiB. Stop output is capped at that prompt
budget plus a 4 KiB JSON-envelope allowance before decoding; malformed
structured output and oversized reasons fail closed before ACP request or
leader-interjection construction and produce only fixed bounded diagnostics.
Multiple endpoints divide the
three-second budget fairly and framed messages complete short writes.
`RECONC_GROK_STEER=0` disables only leader steering; PreToolUse remains hard
while native Stop remains dependent on the installed host capability. Deep
doctor reports installed native Stop capability and separately probes optional
leader protocol plus `_x.ai/interject` with a random nonexistent session. One
deep report reads the installed native-Stop capability at most once and shares
that immutable result across runtime and leader-steering conclusions.
`reconc run on|off|reset|status|log` is the canonical AI-operated repository switch.
Its durable state applies only to the selected repository, not the whole machine.
Repository mode persists across sessions for Claude Code, Codex, GitHub
Copilot, Cursor, OpenCode, Devin CLI, Antigravity CLI, Kilo Code, Oh My Pi,
DeepSeek Harness, Pi,
ZCode, Grok Build, and Kimi Code CLI. The agent
runs these commands itself; users do not need to operate Reconc. Prompt text,
runtime interrupts, compaction, session boundaries, runtime changes, and
application restarts never mutate the switch. An interrupt releases only the
current host invocation, even when closing the reused run-state descriptor
fails; that cleanup failure remains a bounded diagnostic. `reconc run on`
refuses before mutation unless live
policy sources, the compiled lockfile, and executable typed TASK state are
ready; `--force` is the explicit exceptional override. `reconc run off` is the
only normal manual disable action;
complete or absent TASK state disables it automatically after terminal gates.
`reconc run reset` is recovery-only and replaces corrupt or foreign
`state.bin` with a clean disabled state while retaining decision evidence.

Repository continuation reads the configured TASK profile through the typed
lifecycle package. An active executable TASK yields `continue`; an empty
`Current:` with queued executable work yields `claim`; blocked-only, complete,
or absent state releases Stop to the terminal policy gate; malformed or
ambiguous TASK state fails closed. Both `sections-v1` and `logbook-v1` use the
same dispositions, and the continuation prompt tells the agent to execute
`reconc task check-done`, promotion, or claim itself rather than asking the
user.

Routine executable repository continuations return before the full Stop policy
report and never spawn Git. PreToolUse, TASK mutations, pre-commit, invalid
TASK state, and terminal Stop remain hard gates. Blocked, complete, absent, and
invalid/non-executable TASK dispositions persist distinct automatic disable
reasons; a blocker never authorizes `reconc run off`. Status and Stop expose the
blocker for recovery, after which `reconc run on .` resumes the same TASK
lifecycle intent.

The durable switch uses `.reconc/run/state.bin` only. Its two alternating
512-byte slots carry a fixed 88-byte payload, monotonic sequence, and CRC32C
over both header and payload. The payload includes a SHA-256 identity of the
canonical repository root. Copied state and older unbound formats fail closed
with one exact `run reset` remediation. Decoding allocates no state strings,
and a torn newest slot falls back to the previous valid slot. Read-only
snapshots acquire a bounded shared lock on `state.bin` before `ReadAt`, which
is required because Windows byte-range locks are mandatory. Every material
slot write reaches stable storage before the state-file lock is released;
unchanged mutations skip both write and sync. Write, sync, unlock, and close
failures remain joined so an acknowledged transition never masks a durability
failure. The state carries no mode discriminator, and `.reconc/runloop/` is
never read.
The `run` directory and `state.bin` use the private directory/file contract;
decision JSONL live, archive, lock, journal, and backup members use the same
contract. Reads and retention validate it, writers secure new objects before
payload publication, and legacy public directories fail closed without an
implicit chmod or ACL rewrite.

`awaiting_continuation` is not a hard stop reason by itself. Reads and unrelated
hook events do not clear it. Each session owns its no-progress counter and
typed-TASK-plus-material-event fingerprint in external race-safe session state,
so concurrent agents cannot reset or consume each other's budget. A bounded
material-event counter advances only for write and command outcomes, so TASK
changes or real tool progress reset that session without a Git dirty scan.
Material-event identity includes a non-empty tool-use identifier, while legacy
events without one retain their deterministic identity.
After six no-progress Stops, repository mode releases one invocation and resets
only that session without silently changing the durable switch. The person is told which
TASK is open and what the work lacks as proof. Strict Grok
Stops bypass the six-event guard and use the separate 32-delivered-interjection
cap. Every continuation and material transition is persisted in
`.reconc/run/decisions.jsonl` with bounded identifiers, branch, and counters,
never prompt text. Repeated equivalent continuations persist only the initial
observation, material progress, the third and fifth unchanged nudge, and the
no-progress release; terminal and policy-checkpoint transitions are always
durable. The live log and two archives are each bounded at 2 MiB; readers merge
the ring in chronological order. `run log --follow` validates the full ring
once, identifies the last record by file identity, byte range, and line digest,
then checks unchanged members without decoding them and reads only appended
suffixes or changed members. Rotation preserves the cursor while its exact file
occurrence remains retained; cursor loss, malformed changes, and truncated
records stop the follower instead of skipping or replaying decisions.

For a blocking terminal Stop, the per-session repeat marker is written before a
repeat feedback ID is exposed. If that state mutation fails or its durability
cannot be confirmed, the host still receives a valid fail-closed block response,
but no feedback ID or repeated-release claim is made; a bounded warning names the
session-state failure. Then only a host that reports `stop_hook_active` is
released, because it already continued once.
Repeated identical policy feedback keeps its stable `RB-*` feedback ID, the
saved report path, and the command of each rule, so an agent that lost the first
message still knows what to run. PreToolUse evaluates only pre-execution
write/shell rules,
generated Claude, Codex, GitHub Copilot, Cursor, Antigravity, and Grok configs do not spawn PreToolUse for
read-only matchers; Devin also observes read-only tool names to bind native pre/post identity. Authoritative PostToolUse events record evidence while
Cursor `afterShellExecution` records only passive liveness,
and repo-wide policy audits run at terminal Stop, explicit Reconc checks, or a
bounded repository-run checkpoint. Checkpoints occur after 64 material events,
after 30 minutes with new material progress, or after a failed command; a clean
checkpoint records one rate-limited state transition and returns to the fast
continuation path.
Routine executable repository continuations are the bounded exception described
above; terminal Stop and explicit checks remain hard enforcement points.
Claude Code generated hooks pass
`${CLAUDE_PROJECT_DIR}` to the repo-local wrapper as argv. Shell-command
runtimes first exec `./tools/reconc/bin/hook` directly when their cwd is already
the repo root, and only fall back to `git rev-parse` plus
`RECONC_HOOK_REPO_RESOLVED=1` when needed. The agent-hooks audit rejects
git-first launchers, Claude shell/git launchers and wrapper configs that omit
the direct-wrapper fast path. The wrapper trusts either the resolved marker or
an already-valid repo-local wrapper/dist path, normalizes only
direct/manual calls, and `exec`s the selected Reconc binary so no avoidable shell
parent remains;
the Go hook runtime lowers observation-only events (`post/after/session-end`)
with best-effort Unix process priority while keeping PreToolUse, permission,
and Stop at normal priority. A resident worker, which also decides the later
calls of its session, never lowers its priority. Before handler execution, one typed failure adapter
maps payload-read, repository-resolution, and normalization failures to the
registry route's exact exit code, stdout decision envelope, or stderr warning;
Copilot and Grok host-specific fail-closed transports therefore cannot drift
between stages. Routine executable repository continuation never
builds a Stop fingerprint. Stop report construction uses one cache-oriented
git status snapshot with default `--untracked-files=normal`, dirty-path
content/index hashes, policy-source identity, typed TASK state, direct
loose/packed/worktree HEAD resolution, and a
per-session report lock instead of full `git diff --binary` output or repeated
status walks. Packed refs are scanned line by line from the single bounded read
without materializing every unrelated ref as a string. The same bounded status snapshot scopes Stop-time write evidence
to paths that are both session-recorded and still uncommitted; unknown Git or
path state keeps the full session write set and therefore fails closed. The
completed report is cached under that initial fingerprint and the exact
read/write/command/claim evidence hash. One-shot hooks, small dirty states, and
all uncertain inputs rebuild that exact fingerprint. A persistent session
worker may reuse a fully published report for a dirty state of at least 16 MiB
or 1,024 entries after memory-only generation samples match canonical root,
Git status/HEAD/index, platform file identity and change time, recursive
untracked-tree metadata, policy lock and sources, every reachable
policy-declared input, typed TASK state, configuration, and session evidence.
The cache owns at most 64
repository/session entries and starts no watcher or background process.
Equivalent concurrent Stops serialize under the report lock and load complete
session evidence once before evaluation. The complete evidence view is reused
only while the raw evidence revision and every sealed segment generation still
match, and it is discarded with the synchronous Stop attempt. Persistent workers retain at most
16 MiB of decoded, digest-bound evidence-segment prefixes across 64 keys,
including conservative collection overhead. Cold loads decode and merge one
segment at a time under the same 16 MiB aggregate bound instead of retaining
every decoded segment. An unchanged prefix is reused only after stable
platform file identity and change-generation checks before and after the
snapshot; it skips byte reads and hashing, while a replacement, append, or
generation drift forces bounded full-chain decoding and a pure append decodes
only the new suffix.
Digest, declared identity, shape, linkage, and chain-head failures persist
integrity taint; transient read and filesystem-identity races remain retryable.
Generation state is sampled around report
loading and revalidated after the final evidence reload. If evidence or an
exact cache input changes during policy evaluation, Stop re-evaluates current
state up to three times and then fails closed instead of returning or warming a
stale report. Re-entrant `stop_hook_active=true` calls apply the same final
revalidation before reusing a clean report. Every verified clean path then
uses one terminal finalizer: it recaptures typed TASK and Git state, requires
exact equality with the post-report snapshot, and executes the configured TASK
completion commit gate even for a clean cache hit. Drift or recapture failure
fails closed, including for policies that are intentionally non-cacheable. The
per-session repeated-block identity is cleared only after that clean-state
revalidation, so a later recurrence is blocked once before repeat release is
eligible again.

Report reuse additionally binds the repository paths the compiled policy names,
including the `require_script` target itself.
`git status` never lists ignored files, so a gitignored `require_evidence` or
`require_fresh_file` target could otherwise be rewritten or deleted without
moving any fingerprint field. Every path a rule or composite check names,
contributes its supported cache identity to the fingerprint,
even when Git also reports that path as dirty. This separate identity is
required because Git describes a symlink object while a policy input may
follow a contained symlink to its target. A path that only exists after
template substitution makes Stop-report reuse non-cacheable. Completion remains
stricter: valid captures are resolved against the exact candidate write paths
with the evaluator's first-match semantics, and every resulting concrete target
is bound before and after evaluation. Malformed, unmatched, or untrusted
dynamic input fails closed. A lockfile that cannot be read or decoded is
likewise non-cacheable. The eligibility scan decodes the lockfile rather than
matching text. Within one Stop attempt, that bounded scan is shared by
fingerprinting, cacheability, generation capture, expiry, assurance inputs,
and cache storage through an attempt-local identity keyed by normalized write
paths and the exact lockfile SHA-256. A final bounded byte-hash comparison
invalidates the attempt if the lock changes, so no stale scan can authorize a
report reuse or generation entry.
The attempt also keeps complete typed before/evaluation/after identity
snapshots for Git, TASK state, policy sources, session evidence, and report
bindings; equality checks compare those phase snapshots rather than mixing
individual fields captured at different times.
Each boundary's Git status runs on its own goroutine while the boundary's
policy-source identity and TASK state, which do not depend on Git, are
captured, so a boundary waits for the slower side rather than for both. The
index is listed once per attempt and read as a stream: one listing gives its
identity and the entries of the dirty tracked paths. The post-evaluation
fingerprint reuses that listing while the index file Git reads keeps the exact
bytes and file generation (device, inode, and change time; on Windows file ID
and change time) it had before and after the listing. An index swapped and
restored during the listing changes its generation even when its bytes return,
so it and any other index are listed again.

**Large repositories.** To find untracked files Git opens every directory,
which takes most of the time of a status once a repository has some ten
thousand files. A repository can keep a record of its directories in the index:

```bash
git config core.untrackedCache true
git update-index --untracked-cache
```

Reconc uses that record when the index holds more than about 20,000 files. Git
then opens only the directories whose change time, identity, or ignore file is
another one than recorded, so the answer stays exact; every tracked file is
compared as before. Git's file system monitor stays off, because its answer
rests on another process. A new directory appears as one entry in the status of
a Stop; its files are then listed in that directory only, without a second look
at the repository. The same holds for a directory that replaced a tracked file,
whose new files Git's short listing leaves out.

**The closing observation.** `check`, `ci`, `next` and `done` observe the
repository before and after the evaluation. The second observation reads the
status, the session, the policy sources and every other bound input again, but
it reuses the index listing, content hashes and comparisons with other commits
whose inputs are proven unchanged, so it usually costs one Git status.

A stored report additionally carries the instant its own inputs stop describing
it. `require_fresh_file` can turn a clean report stale from wall-clock time
alone, so the report expires at the earliest `modification time +
max_age_hours` across the age requirements, and both the session-state and the
persistent-worker warm paths re-evaluate past that instant. A policy without
age requirements carries no expiry and never ages out on time alone.

Only the gates a Stop can actually trigger decide whether its report may be
reused: a `require_script` rule whose `when_paths` match none of the session's
write paths runs no script, so it neither contributes to the report nor blocks
its reuse. A rule with no `when_paths` is triggerable. Valid templated patterns
are matched exactly against the session write paths; only malformed patterns
fail toward triggerable.

An applicable `require_assurance` rule is never report-cacheable. Native
assurance may inspect complete globbed authority surfaces and wall-clock-aged
proof records, which cannot be represented by the fixed path identity set used
by Stop caching. It therefore evaluates on every applicable Stop. Completion
additionally hashes the bounded native evaluation's exact loaded bodies,
directory observations, applicability results, derived facts, and
time-dependent findings before and after the policy decision, so a moving
assurance authority surface cannot certify a stale candidate.

A `require_script` body is opaque to that scan, so its author declares what it
reads. `cache_inputs` lists literal repository-relative paths. A declared file
contributes its supported cache identity, including content,
modification time, and mode; a declared directory contributes its bounded
recursive content, modification-time, and mode identity, so a gate that
inspects a surface can name that surface directly. Platform file identity and
change-time metadata also bind the persistent-worker generation fast path.
Globs, template variables, escaping paths, and duplicates are refused at
compile time, because resolving a pattern would put a search on the Stop path
instead of a fixed set of reads. A declared script plan is reused only while
every declared path keeps its exact content and supported metadata identity. Oversized
files, directory-scan overflow, escaping or nested
symlinks, and special files make that identity untrusted and bypass report
reuse instead of accepting an approximation. A contained leaf symlink is
bound to the followed target it names. `cache_inputs` is an explicit
determinism assertion over those supported identities: scripts that consult
time, randomness, network state, mutable ambient environment, undeclared
repository state, access time, ownership, ACLs, extended attributes, or the
symlink object itself must omit it. A
`require_script` that declares nothing keeps its plan off the warm path
entirely, so no report is ever reused for a script whose inputs are unknown.

```yaml
rules:
  - id: schema-drift
    kind: require_script
    when_paths: ['src/**']
    script: 'scripts/check-schema-drift.sh'
    cache_inputs: ['build/schema-report.json']
    mode: block
    message: schema drift gate
```

Dirty regular files up to 64 MiB contribute exact SHA-256 content identity. A
larger dirty file receives only a bounded size/mtime diagnostic identity, makes
stop-policy report caching ineligible, and marks the completion worktree
untrusted; Reconc therefore never reuses a report or certifies a candidate
whose changed bytes were not hashed exactly. Normal-mode untracked directory
sentinels are recursively content-hashed under a 100,000-entry and 64 MiB
aggregate-content bound. Directory or file identity replacement during the
scan fails closed. Unsupported file metadata, dirty submodules, scan overflow,
malformed Git/TASK state, and interrupted report publication bypass generation
reuse. Alternate Git ref backends fall back to `git rev-parse`; the normal
path avoids that extra process. Within one Stop attempt, exact dirty-content
and policy-input hashes are reused only after platform file generations match;
phase and publication barriers still revalidate metadata. Generation-cost tree
walks preflight disqualifying submodules, then stop as soon as their byte or
entry threshold is proven. Only Reconc-owned runtime namespaces and exact
transaction, lock, audit, and bootstrap artifacts are excluded from the dirty
fingerprint so report writes cannot invalidate their own cache. Policy inputs,
compiled policy, install receipts, runtime manifests, and scripts under
`.reconc/` remain visible.
`RECONC_STOP_FINGERPRINT_UNTRACKED=all` asks Git to enumerate every untracked
path; the default `normal` mode still binds all nested content below each
directory sentinel, while `no` excludes untracked paths from cache identity
only. Terminal TASK completion uses a separate fresh
`--untracked-files=all` snapshot, so cache tuning cannot hide untracked TASK
control files from `require_committed`; that complete scan runs only when the
committed-completion gate applies (enabled lifecycle, `require_committed`, and
a completed run state). One Stop attempt observes Git status before policy
evaluation and once more after any evaluation it executed. Observations with
only reads between them share one scan: the report-reuse paths and the clean
Stop finalization reuse the latest observation instead of rescanning, while an
evaluation that ran scripts is always followed by a fresh observation. Matching `require_script` rules
that call the same `run-workflow-audit` runner are batched through
`--batch-json` in one process and then split back into per-rule pass/block
reports, so subprocess startup drops without weakening rule attribution. All
runtimes still keep git pre-commit as the repository backstop.
Candidates are grouped by their immutable runner and timeout key before scope
and template-context preparation; singleton or ineligible candidates pay only
the normal per-rule path, while genuine batches retain rule order and per-rule
attribution, so rules meant to share one runner process should share one
`timeout_sec`. A rule whose `when_paths` contains template variables is always
evaluated per match context, because its normal script input exposes those
captures. Capture-free batches receive the same complete normalized write-path
set and an explicitly empty capture map as their per-context execution. The
per-rule path runs the script once per distinct substituted-argument and
capture set: matched paths that share them reuse that run, the violation still
lists every triggering path, and a failure is attributed as
`[first-path +N more paths]`. Composite `require_script` sub-checks reuse one
run the same way across the contexts of their composite rule; caller
cancellation is never reused.
The runtime keeps a read-safe fast path as defense in depth for a host tool that
sends a read-only PreToolUse event; write tools still resolve the repo and
fail closed before policy evaluation. Payload parsing stays allocation-light by decoding
directly from bytes, and duplicate Cursor-payload suppression uses a cheap
marker prefilter before JSON decoding. `RECONC_HOOK_TIMING=1` or
`RECONC_HOOK_TIMING_THRESHOLD_MS=<ms>` emits payload/read/handler/adapt timing
to stderr for hook latency diagnosis.
Policy scripts end with the hook that started them, even when the host kills the
hook. On Unix a small watcher holds a pipe that the kernel closes when Reconc
exits, and then kills the script's process group. The test commands of
`reconc challenge` end the same way and name their group to the watcher before
they run. On Windows a job object does the same. A script that finished normally keeps its background processes.
Require-script subprocesses run in their own process group; on timeout Reconc
sends SIGTERM to the group and escalates to SIGKILL after the configured kill
grace period, so shell grandchildren such as `go build` compiler workers cannot
survive as orphans after a blocked hook. If the script leader exits during
cancellation, Reconc immediately kills the surviving group and joins the monitor
before returning. Script and MCP signaling normalize Darwin's `EPERM` to an
absent-group result only when a fresh native process-group snapshot contains
only zombies or processes marked for irreversible kernel exit (`P_WEXIT`). A
non-terminal member or inspection failure preserves the operational
error. Cleanup remains joined, and no delayed monitor can signal after the
lifecycle has closed. The evaluator admits only a consistent `pass` outcome with
exit code 0. Exit code 2 remains an attributed policy block;
timeouts, launch or process failures, every other exit, and contradictory or
unknown statuses fail closed. Timeout diagnostics use the effective configured
duration and matched path without trusting partial script output. A timed-out
batch fails each participating rule without repeating the timed-out work.
Non-timeout batch failures and malformed output retain per-rule fallback.
Workflow-audit launchers bind their
cache keys to a recursive content digest of the runner source, module files,
and generated inputs; missing or unreadable inputs fail closed. They build
cached binaries behind an atomic mkdir build lock and publish through randomized
temporary files plus rename. The launcher requires real non-symlink cache
directories and rejects linked or non-regular cached binaries and digests.
Cache-state and lock reads are bounded regular-file operations with before/after
identity checks; an unsafe cache input blocks before the audit function can
open it. Parallel agent hooks therefore wait for one rebuild instead of
stampeding the Go compiler or exposing a partially written cache binary. Direct audit Git
commands have a 15-second deadline; generated-reference build and execution
have a two-minute deadline, and every command has a two-second process/pipe
wait bound after cancellation.
TASK-claim assertion applies the same source-digest and embedded-provenance
contract through an already-open repo-local binary handle. It executes a
private verified snapshot and revalidates the canonical and snapshot identities
after process setup and before each additional claim; stale or replaced claim
authority fails before the next claim is asserted.
Independent cold workflow-audit keys execute concurrently behind per-key
singleflight locks. Only short cache read/merge/atomic-publication sections are
globally serialized, so parallel results cannot overwrite each other. Runtime
retention runs independently of audit-cache publication. The task-state cache hashes only
`docs/tasks.md`, `docs/spec.md`, schema, and open TASK bodies on its hot path. A clean completed
TASK archive is represented by its committed Git tree ID plus directory
metadata; dirty or unreadable archive state bypasses caching entirely, avoiding
full archive reads without hiding archived-file changes. Cache input tree walks
propagate traversal failures into a blocking audit result and never publish
a pass from an incomplete tree. TASK diff-aware gates likewise report staged or
working-tree Git diff failures instead of silently exempting changed completed
TASKs. Lockfile JSON readers decode directly from the byte slice they read,
avoiding one full lockfile copy per policy check and TUI summary. Normal audit
append allocation count does not scale with retained-chain length.
Reproducible Stop, audit, and concurrent-cache benchmarks live beside their
regression tests and run with
`go test ./internal/runtime/agentsession -run '^$' -bench 'RepositoryRunStopHotpath|StopPolicy' -benchmem`
and `go test ./internal/runtime/agentsession -run '^$' -bench 'VerifiedEvidencePrefix|PackedRefLookup|RecordWriteEventLargeState' -benchmem`
and `go test ./internal/audit -run '^$' -bench AuditAppendRetainedChain -benchmem`
and `go test ./harness/template/audits -run '^$' -bench RunWithCache -benchmem`.
Storage hot paths run with
`go test ./internal/runtime/agentsession ./internal/retention -run '^$' -bench 'DuplicateSessionMutation|LifecycleRetentionNotDue' -benchmem`.
Harnesses can also expose an `agent-quality` mode for objective live-diff
quality gates: newly added test skips, placeholder completion language,
untested sensitive Go edits, and stale live Reconc binaries can block without
retroactively failing untouched legacy code.
Line counting in the workflow-audit harness (`lineCount`) follows `wc -l`/editor
semantics: a trailing newline terminates the final line and does not add a
phantom extra line, so spec-line-count and spec-line-range gates (for example
the spec-code-parity audit `Spec Line Count` check) match the real file length.
Worktree-walking Git calls in the workflow-audit harness run under their own
25-second `repoScanCommandTimeout` instead of the 15-second short command
budget, because `git clean -nd` scales with worktree size rather than index
size. The scan budget stays below the `timeout_sec` the
invoking `require_script` rule grants, so the inner deadline fires first and an
expiry is reported as a classified scan timeout that states nothing was
verified rather than as an untracked-content violation. The message never
suggests rerunning the gate, because a gate that passes on a retry verifies
nothing.

## Publication Boundary

`make publication-audit` deterministically scans every Git-tracked file present
in the working tree, including release notes, tests, assets, and the complete
`harness/template/repo-root-scaffold` output. It rejects private project-name
digests, personal absolute paths, agent session/share URLs and trailers,
token/key-shaped credentials, embedded URL credentials, sensitive tracked
filenames, transcript exports, placeholder `.gitkeep` residue, unreadable or
oversized files, and non-canonical tracked paths. Forbidden private names are
stored only as one-way digests, so the scanner does not reintroduce them into
the public tree. An intended worktree deletion is excluded from the current-tree
scan, while the post-boundary history scan still examines every previously
published blob. Tests construct every negative fixture from split strings and
prove that each rule can fail. Each line runs a rule's expression only after a
cheap necessary-condition check for it; an oracle test proves the filtered scan
reports exactly what the unfiltered expressions report, Unicode case folding
included. Changed paths of all post-boundary commits come from one
`git diff-tree --stdin` process, and two workers scan historical blobs
while the next one is read. A line of a blob that had no finding is not scanned again in
another version. `make publication-audit` keeps the last commit whose history had no finding in
`.build/publication-audit.txt` and starts there the next time. That counts only for the same audit
program with the same rules and while `HEAD` still contains the commit. CI, which starts from a
fresh checkout, and `make release-check` audit the whole history.

The sole allowlist exception is history-scoped, owner-labelled, and bounded at
commit `520dd9348c1d35acb581768c8979c29fbc025c2a`. Legacy public session trailers
and pre-sanitization vocabulary at or before that commit remain untouched
because history and protected tags are not rewritten. Every descendant commit
message, changed path, and newly reachable blob is scanned for the same
private-path, private-name, session, secret, and sensitive-filename patterns as
the working tree. The audit therefore catches a leak even when a later commit
removes it. It requires full Git history; checkouts running this audit use
`fetch-depth: 0`. This is an explicit containment boundary, not a claim that old
public history was erased.

## GitHub And Release

Every published release's hook generator output is recorded in
`internal/hooks/legacy_generators.json` as SHA-256 digests per host kind:
whole artifacts and, for JSON hosts, each generated hook entry per event and
the owned top-level `reconc` value. Install and uninstall treat exactly that
output as Reconc's own, so upgrading from a recorded release reports no user
edits and uninstall removes it; an edited release entry is still reported or
left in place. `go run ./scripts/build/legacy-hook-generators` regenerates the
registry from every stable release tag in HEAD's history from 0.7.0 on, the
first release whose generators it can run: it exports each tag's source, runs
that release's own generators, and files renamed host kinds (0.7's `copilot`)
under their current name. Regenerate it before each release. `make release-check`
starts with `--check-releases`, which runs no generator and fails at once when the
registry does not name exactly those releases; the release workflow runs `--check`
and fails when the committed registry differs in any digest.

GitHub workflows:

- `.github/workflows/reconc-ci.yml`
- `.github/workflows/reconc-macos.yml` (shared macOS checks)
- `.github/workflows/reconc-action.yml` (the GitHub Action: all cases of
  `scripts/tests/github-action.sh` with the current source, then the published
  release on a small repository; a manual run adds macOS and the run time)
- `.github/workflows/codeql.yml`
- `.github/workflows/reconc-release.yml`

CI checks:

- the automatic commit gate: root-module and `harness/template` tests once on
  Ubuntu 24.04, followed by the self-hosting golden path, plus the publication
  audit, formatting, and tidy once on Linux. Complete macOS 15 tests and
  self-hosting run only when manual CI selects `macos_checks: true`, never as
  part of a Release run. The reusable workflow checks out the caller's exact
  commit; the manual input defaults to false.
  To request macOS CI, run
  `gh workflow run reconc-ci.yml --ref main -f macos_checks=true`.
  Race detection, vet, Staticcheck and Govulncheck at their newest releases, and
  release trust are release-only gates and do not run on every commit; every
  test invocation passes `-vet=off` so `go test` skips its implicit vet
  subset. The packages that record the most file accesses run their tests under a
  private temporary directory (`internal/testtemp`) and take the accesses below it
  out of the record, so the cached-result lookup, which resolves every recorded path,
  stays cheap without changing the cache key. CI runs `scripts/tests/go-test-all.sh`, the same
  split as `make test`. A push reuses the builds and test results of the last
  successful run on `main`, so it runs only the tests that its change can reach.
  `scripts/tests/ci-test-cache.sh` gives every tracked file a time that its content
  decides, because `go test` compares the size and the time of what a test read.
  `go` does not see what the programs read that a test starts. A digest of the other
  tracked files, except documentation, and of the tools of the machine is therefore a
  part of every result, and for the packages whose tests build a program of the
  repository a digest of all Go sources as well. A tag and a manual run never reuse a
  result. The race suites of a release use
  `scripts/tests/go-test-shard.sh`, which deals every package to exactly one
  shard, with the slowest packages leading their own shards. Coverage is measured
  locally with `make coverage`
- the `CI result` job requires successful boundary and Linux checks. It accepts
  a skipped macOS job only when macOS was not selected; selected macOS checks
  must succeed, including on manual dispatch. It and Go CodeQL are the required
  checks
- CodeQL analyzes Go on every push, pull request, and weekly schedule; its job
  always reports, but a push or pull request that changes only Markdown,
  `docs/`, or `.github/releases/` skips the analysis of unchanged code
- Windows 2025 checks run only with an explicit manual `windows_smoke: true`
  input; the complete optional job has a hard two-minute limit and runs focused
  filesystem checks plus native binary version/help smoke. Windows code, test
  definitions, and release artifacts remain maintained. Automatic native suites,
  installer execution, and live HTTPS installer checks are disabled; Windows
  does not gate protected-branch updates or release publication.
- SHA-pinned GitHub-owned `actions/setup-node` provisions Node.js 24.18.0 with
  implicit package-manager caching disabled. Each executable-test job packs
  exact `bun@1.3.14`, compares the tarball's npm SRI against the committed
  SHA-512 value, installs only that verified tarball, and checks the runtime
  version before executing OpenCode, Kilo Code, OMP, and Pi adapter contracts
- every CI and release job that executes Go provisions the SHA-pinned
  `actions/setup-go` action from `go.mod`, including the release gate jobs
- clean-repository self-hosting golden path on Ubuntu and macOS across all three
  bootstrap profiles, git pre-commit, and all fourteen agent runtimes
- current-tree and post-boundary-history publication audit once in candidate CI
- the Release workflow is the pre-release gate: a preflight job first
  verifies the selected tag, ref, clean tagged commit, and release notes and
  requires successful `CI result` and Go CodeQL checks for the exact tagged
  commit within seconds; only then does it run the release-only gates
  against that tag (three Linux race shards, vet and Staticcheck, release
  trust) before any artifact is built,
  and then Govulncheck and the legacy hook generator check, which depend on
  release time and tags; two dispatch inputs, both false by default, let the
  operator explicitly waive the race, Vet, Staticcheck and Govulncheck gates
  (`skip_heavy_gates`) or the green CI and CodeQL requirement
  (`skip_green_checks`) for one release run, while the release trust gate, the
  tag and source verification and the legacy hook generator check always run
- immutable action commit pins plus an explicit GitHub-owned action allowlist;
  the trust gate validates pin shape and action identity without coupling
  updates to historical commit values
- least-privilege permissions, disabled checkout credential persistence, bounded job timeouts, and stale-run cancellation per branch or pull request
- release and installer negative-path trust tests
- manual-build Go CodeQL analysis for the root and `harness/template` modules
  on every pushed candidate, pull request against `main`, weekly schedule, and
  manual dispatch, with only `contents: read` and `security-events: write`

CI runs on candidate branches, on contributor pull requests, after accepted
updates to `main`, and through explicit manual dispatch. The pull-request
trigger only tests a pull request that somebody already opened; it never
creates one. `.github/dependabot.yml` groups security-update pull requests
separately for GitHub Actions, the root Go module, `harness/template`, and the
external Python proof lock under `scripts/tests`.
Routine version-update pull requests remain disabled on all four surfaces,
and the repository does not enable auto-merge.

The public source repository protects its default branch with the active
`Protect main` ruleset. It configures branch deletion and non-fast-forward
protection plus the required `CI result` and Go CodeQL checks. A pull request is not mandatory. The configured repository-role
bypass permits an authorized maintainer push before candidate checks finish.
Product work follows the repository's main-only contract; verify completed
checks for the exact remote commit after pushing. Push success is transport
evidence, not a passing CI result. The bypass does not authorize a release.
Effective rules are read back with
`gh api repos/Christopher-Schulze/reconc/rulesets/18998289`.
Repository Actions settings allow only GitHub-owned actions and require full
commit-SHA pins. Private vulnerability reporting is enabled. The active release
tag ruleset protects `reconc-v*` tags from update and deletion.

Release:

- Create the protected `reconc-vX.Y.Z` tag and sign it on the machine that holds
  the key: `signature=$(scripts/release/sign-release.sh reconc-vX.Y.Z)`. The script
  builds the release of the tag in a temporary clone and prints the signature. The
  key is read from `RECONC_RELEASE_SIGNING_KEY`, by default from
  `config/release-signing.key`, which Git ignores. It never leaves the machine, so
  keep a copy in a safe place: without it, installed versions accept no further
  update, and `git clean -x` deletes it.
- Then explicitly start the Release workflow with that tag as both workflow ref and
  `tag` input:
  `gh workflow run reconc-release.yml --ref reconc-vX.Y.Z -f tag=reconc-vX.Y.Z -f signature="$signature"`.
  The workflow builds the tag again and fails before publication unless the
  signature fits its own bytes, so two machines agree on every published file. It
  rejects branch refs so provenance binds the release tag; tag pushes never trigger
  a release.
- A published tag is never treated as a successful no-op. Replacing one
  requires the same tag-bound dispatch plus
  `-f replace_published=true`; requesting replacement when no release exists
  also fails. Existing drafts remain resumable without expanding authority.
- Only an explicit operator decision for one release adds
  `-f skip_heavy_gates=true` (no race, Vet, Staticcheck or Govulncheck gate)
  or `-f skip_green_checks=true` (no green CI and CodeQL requirement for the
  tagged commit); the artifact job then still requires the successful release
  trust gate and every gate job that ran.
- The explicitly selected tag must use stable semantic versioning, identify clean HEAD, and have committed release notes. Source code contains no assigned release version.
- The macOS artifact job runs only after the release gate jobs (race, vet and
  Staticcheck, release trust) passed for
  the exact tag, checks out that tag, and requires successful `CI result` and
  Go CodeQL checks for that commit, so
  formatting, tidy, Linux tests, publication, and Linux self-hosting are not
  repeated. macOS tests and self-hosting run only through explicit manual CI
  selection and are never started or required by Release. The artifact job then runs the newest Govulncheck
  and the legacy hook generator registry check before building. Optional Windows smoke is independent and
  never blocks publication. The LangChain consumer proof runs locally only.
- `make release RELEASE_TAG=reconc-vX.Y.Z` builds the exact flat release inventory from the selected existing tag.
- `release-manifest.json` binds the exact repository, tag, version, prerelease
  class, asset names, sizes, SHA-256 digests, and format version consumed by
  offline update discovery.
- The flat inventory includes `install.sh` and `install.ps1`; both are
  checksummed, byte-compared with tagged source, and covered by the same
  provenance manifest as the binaries.
- Release output includes deterministic SPDX 2.3 and CycloneDX 1.6 SBOMs for
  both Go modules, selected dependencies, the Go toolchain, version, and commit.
- Release output includes the Reconc license and deterministic exact license and
  notice texts for the cross-target binary dependency graph and Go toolchain.
- Every artifact is verified against `SHA256SUMS` before upload.
- Embedded deterministic build provenance binds every binary to its target and production-source digest; GitHub build-provenance attestations bind every manifest-listed artifact to the tagged workflow run.
- GitHub publication is rerun-safe and stays draft while it removes the prior
  remote asset inventory, uploads every flat local `dist/` artifact, and
  compares each remote name, byte size, and SHA-256 digest with the local
  inventory. Missing, extra, stale, or mismatched assets fail before publish;
  the final published state and inventory are read back once more.
- Draft asset reconciliation resolves the immutable GitHub release ID from the
  bounded release listing because GitHub's tag-only release endpoint excludes
  draft releases.
- No Docker image is built or published.

Reproducibility basis: release binaries are cross-compiled with a pinned Go
toolchain, `-trimpath`, and `CGO_ENABLED=0`, so identical toolchain and
source produce identical binaries. `SOURCE_DATE_EPOCH` feeds the SBOM
generator and release man page; the Go compiler embeds no timestamps. Every
release proves this: the maintainer signs an own build, and the workflow publishes
only identical bytes. The GitHub provenance attestation over `SHA256SUMS` binds the
artifacts to the tagged workflow run, and `gh attestation verify` checks it for
everyone who wants that proof too.

## Git Ignore Policy

The standalone product repository does not bootstrap Reconc into itself.
The hook registry, generators, adapters, templates, `bin/hook`, and isolated
bootstrap fixtures are committed product assets. Repo-local hook activation
files and installed wrappers belong only in target repositories; this source
root does not activate them.

Commit:

- `.gitattributes`
- `.github/releases/**`
- `.github/workflows/**`
- `.gitignore`
- `AGENTS.md`
- `assets/**`
- `bin/hook`
- `buildprovenance/**`
- `LICENSE`
- `Makefile`
- `README.md`
- `SECURITY.md`
- `cmd/**`
- `docs/documentation.md`
- `docs/architecture.md`
- `docs/commands.md`
- `docs/rfcs/**`
- `go.mod`
- `go.sum`
- `harness/**`
- `install.sh`
- `install.ps1`
- `internal/**`
- `schemas/**`
- `scripts/audits/**`
- `scripts/release/**`
- `scripts/tests/**`
- `skills/**`

Ignore:

- `/reconc`
- `/.build/`
- `/bin/*` except `/bin/hook`
- `/dist/`
- `/tools/reconc/dist/`
- `*.test`
- `*.out`
- `coverage.out`
- `coverage.html`
- `.DS_Store`
- `.vscode/`
- `.idea/`
- `*.swp`
- `.env`
- `.env.*` except `.env.example` and `.env.template`
- `*.pem`
- `*.key`
- `*.p12`
- `*.pfx`
- `tmp/`
- `*.log`
- `*.prof`
- `*.pprof`
- `*.trace`
- `*.coverprofile`
- `/CHANGELOG.md`
- `/changelog.md`
- `/CHANGES.md`
- `/bench-baseline.txt`
- `/todo.md`
- `/todo/`
- `/docs/todo.md`
- `/docs/todo/`
- `/docs/tasks.md`
- `/docs/tasks/`
- `/docs/changelog.md`
- `/docs/changelog/`
- `/docs/security-review-*.md`
- `/docs/*audit*.md`
- `/docs/pilot-*.md`
- `/docs/parity-audit-*.md`
- `/docs/pilot-prep-*.md`
- `.reconc/policy.lock.json`
- `.reconc/.compile.lock`
- `.reconc/audit.jsonl`
- `.reconc/audit.jsonl.*`
- `.reconc/cache/`
- `.reconc/locks/`
- `.reconc/sessions/`
- `.reconc/reports/`
- `.reconc/run/`
- `.reconc/task-transaction.json`
- `.reconc/repository-sync-transaction.json`
- `.reconc/bootstrap-*.json`
- `*.reconc-candidate-*`
- `*.reconc-remove-candidate-*`
- `**/.reconc/policy.lock.json`
- `**/.reconc/.compile.lock`
- `**/.reconc/audit.jsonl`
- `**/.reconc/audit.jsonl.*`
- `**/.reconc/cache/`
- `**/.reconc/locks/`
- `**/.reconc/sessions/`
- `**/.reconc/reports/`
- `**/.reconc/run/`
- `**/.reconc/task-transaction.json`
- `**/.reconc/repository-sync-transaction.json`
- `**/.reconc/bootstrap-*.json`
- `**/*.reconc-candidate-*`
- `**/*.reconc-remove-candidate-*`

## Security

Security posture:

- Agent payloads are untrusted input.
- Action inspection is local and deterministic: selected content is bounded,
  matched raw values are never placed in evidence, output-schema references
  cannot fetch remote data, and the implementation makes no network or model
  call. Dropping Go references is prompt rather than guaranteed memory erasure.
- LangChain and other MCP clients are enforced only for tool calls launched
  through `reconc mcp gateway`. Reconc does not inspect arbitrary external
  client code or configuration; native tools and direct downstream entries are
  reported as unenforced, never inferred safe.
- Approval authority is accepted only from a private operator-owned registry
  outside the repository. Repository policy selects bounded disclosure only;
  it cannot choose authority keys. A signed receipt is exact-call, expiring,
  single-use evidence and is not an independent boundary when the signer or
  private key is under the agent's authority.
- The action ledger has a separate strict schema whose types cannot carry raw
  arguments, results, headers, credentials, environment values, stderr,
  prompts, or arbitrary metadata. Every reader verifies the retained chain,
  archive continuity, and detached head before returning data; deletion by the
  filesystem owner remains outside the local tamper-evidence claim.
- Hook runtime payloads are size and depth bounded.
- Paths use operating-system filesystem identity and are constrained to the
  discovered repository root, including Windows junction and 8.3 aliases.
- Repository path evidence preserves legal leading and trailing spaces from
  host payload through persisted session state and evaluator matching.
- Template-aware runtime triggers compile their masked glob and capture regex
  once per immutable plan; each evaluation only applies captures and performs
  the bound-semantics check.
- Payload command strings are matched as data and are not executed. Matching
  compares the literal words a shell would execute, so quote removal and
  backslash escapes cannot hide a forbidden program, and an undecodable
  construct fails closed instead of comparing unresolved text. Deny matching
  folds the program name's case and skips Git global options before a Git
  subcommand, so a rule forbidding `git clean` also matches
  `git -C dir clean -n` or `git -c key=value clean`; a dynamic or unknown
  global option is uncertain and fails closed; a quoted value is neither. The
  same holds for the options that `kubectl`, `helm`, `docker`, `npm`, `pnpm`,
  `terraform`, `gh`, `aws`, `make`, `pip`, and similar programs take in front of
  a subcommand. A prefix rule finds its own options anywhere in the command, so
  `git push --force` also matches `git push origin main --force`, and `rm -rf`
  matches `rm -r -f` and `rm -fr`. Evidence matching does neither,
  so a command run in another directory never earns credit.
- Literal `eval` arguments are joined with one space after the outer quote-
  removal pass and parsed again, matching POSIX shell behavior. Quotes are
  never invented to preserve an outer argument boundary. Dynamic eval input,
  invalid nested syntax, and exhausted recursion fail closed.
- The runtime builds one ordered command-evidence index per evaluation, storing
  normalized command/result semantics together with raw syntax, outcome, and
  freshness epoch. Normalized expected command invocations are prepared once
  and bounded observed-command parses are reused for repeated forbidden,
  required, composite, and assurance checks; incomplete or dynamic syntax
  remains fail-closed.
- Repeated evidence-file checks share a bounded cache for the current
  evaluation. It revalidates identity, mode, size, and modification time on
  every hit, reuses only stable bounded bytes, and fails closed on replacement
  or metadata drift; missing-file results are likewise invalidated if the path
  appears later in the same evaluation.
- After a stable snapshot is available, a separate bounded logical-match memo
  keys substituted file bindings, content digest, file identity, and all
  substring/line-count/optional flags through an exact immutable
  length-delimited key rather than per-assertion hashing. It preserves ordered negative reasons
  for top-level and composite checks. The same evaluation memoizes template
  match contexts with cloned capture maps, including deterministic errors, so
  repeated rules do not rebuild equivalent derived evidence. That memo has a
  4 MiB retained-byte budget in addition to its entry cap; oversized entries
  bypass storage and FIFO eviction accounts for keys, strings, captures,
  errors, slice slots, and the simultaneously retained defensive clone.
- Batch path normalization and policy evidence resolution use one
  request-local `pathidentity` prospective resolver: a hook request shares it
  between its read-path filter and every policy check. Every reused
  observation is `Lstat`-revalidated before use (within the bulk pass over
  recorded evidence once per pass and once more when the pass ends): an existing ancestor must keep
  its identity and metadata, and a missing ancestor must still be missing, so
  deeper missing components are not inspected again. On Unix and macOS an
  existing non-symlink derives its identity from its revalidated parent
  directory; macOS takes a name's stored spelling from a directory listing
  bound to the directory's metadata and opens the object for its descriptor
  path only when the requested spelling differs. Windows resolves every
  existing path through its final handle path. This preserves
  symlink/reparse, containment, case, and replacement semantics without a full
  resolution per recorded path.
- Write-epoch normalization runs through the same resolver once per write path
  and merges normalized aliases with the maximum observed epoch, preserving
  causal freshness when absolute and relative spellings collide.
- Stop report reuse binds exactly the repository paths the compiled policy
  names, including the script target and the files a `require_script` declares
  through `cache_inputs`. A script that declares nothing is never reused.
- Only policy-authored `require_script` entries execute subprocesses. The
  declared path is repo-relative, the script itself must be a real executable
  file rather than a symlink, and the directory it resolves through must stay
  inside the repository, so neither a lexical `..` nor an intermediate
  directory symlink moves execution outside the repository root. Reconc streams
  that validated identity into a private extension-preserving executable,
  binds the bytes by SHA-256, and revalidates source and snapshot immediately
  before process creation. Repository path or content replacement therefore
  cannot select the launched program. The declared
  timeout and SIGTERM-to-SIGKILL grace are both clamped before they become
  durations, so no policy value can wrap the conversion or outlive the cap.
  Top-level rules may declare `kill_timeout_sec`; composite script sub-checks
  deliberately use the same bounded five-second default because their stable
  schema exposes only `timeout_sec`.
  These scripts are trusted repository code, not sandboxed input. The filtered
  environment reduces incidental secret exposure but retains `HOME` for common
  user-level toolchain caches and configuration, which therefore remain
  visible to the script.
- Audit log is opt-in via `RECONC_AUDIT=1`.
- Non-portable current lockfile root markers are a hard stale/fail condition;
  equivalent clones and worktrees share the portable `.` identity.
- Current lockfiles carry a self-digest over the canonical payload, bind the
  complete source identities with `source_digest`, and decode into a strict
  typed runtime plan. Runtime path patterns are validated during that plan
  build and retained as bounded immutable matcher programs; patterns outside
  the compiled-memory admission budget use a validated doublestar fallback.
  Migrated legacy locks additionally prove embedded-rule and MCP parity against
  reparsed current sources.
- Runtime-plan loading coordinates only callers for the same repository root.
  Each in-flight root load is joinable until its last caller leaves; that
  transition is atomic with removing the generation from the map, then the
  worker is cancelled. A new caller never joins a draining generation.
  Lockfile reads, source walks, freshness hashing, decoding, and compilation for
  different roots proceed independently. Caller cancellation or deadline during
  freshness observation does not drop a previously validated cache. Before
  publishing a newly compiled plan, the evaluator revalidates both the
  lockfile hash and complete source freshness so an out-of-lock mutation
  cannot publish stale state. An older worker cannot invalidate or overwrite a
  newer generation's published plan.

Reconc is a deterministic repository control plane, not an operating-system
sandbox. A deliberately hostile same-user process can replace local policy,
hooks, state, or binaries, fabricate self-reported evidence, or bypass a Git
hook. Strong adversarial enforcement requires an external sandbox and
protected remote CI or branch rules outside the agent's write authority.
Repository-local hook wrappers deliberately prefer development binaries during
self-hosting and otherwise select stable or unambiguous versioned local
artifacts before PATH. Those files are not a hostile same-user trust boundary.

Security reports should be private first and include the command, policy,
lockfile shape, payload if relevant, and reproduction steps.

## License

`reconc` is distributed under the MIT License.

Copyright (c) 2026 Christopher Schulze.

## Documentation Rules

`docs/documentation.md` is the current documentation SSOT.

Allowed supporting docs:

- `docs/architecture.md` for contributor architecture and threat-model detail
- `docs/commands.md` for the complete command reference
- `docs/rfcs/**` for frozen contracts
- `.github/releases/**` for historical release notes
- `assets/reconc-visual-philosophy.md` for the visual identity contract
- `CONTRIBUTING.md` for the contributor workflow
- `README.md` as the GitHub landing page
- `SECURITY.md` as security policy

Local source-planning and release-note files such as `docs/tasks.md`,
`docs/tasks/**`, `todo.md`, `docs/todo/**`, and `CHANGELOG.md` are ignored by
default in this repository. Ignore rules do not remove already tracked files, and an explicit
publication requires reviewing the exact staged paths. These source-root
ignores do not apply to TASK control planes
that governed bootstrap creates in target repositories. When behavior changes,
update `docs/documentation.md` first. Generic Reconc behavior is ported into
this standalone repository before project-specific forks claim parity;
project-only workflow or policy behavior stays in its owning repository.
Supporting docs may link to this file, but should not become competing
current-state documentation.

## Release State

Development source has no assigned product release version.
Only the maintainer's explicit instruction assigns a release tag to a chosen
commit. Creating a tag and publishing a release require explicit authorization.
The latest published stable release is available at
[GitHub Releases](https://github.com/Christopher-Schulze/reconc/releases/latest).
Changed schemas use content-addressed identities independent of product releases;
previously published identities remain accepted inputs, and unchanged schema
contracts keep their publication identities. Schema identities, tag commit,
artifact checksums, signature, and build provenance jointly define release identity;
development version text alone does not establish publication.
Release artifacts are produced only through an explicit manual Release
workflow dispatch for an existing `reconc-vX.Y.Z` tag; tag pushes never
publish a release.
