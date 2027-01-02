# reconc -- Repository Control Compiler (Go implementation)
#
# Targets:
#   make build              -- build the reconc binary for the host OS/arch
#   make test-fast          -- run cached root/template tests with bounded package parallelism
#   make test               -- commit gate: formatting, publication audit, cached root/template tests
#   make release-check      -- pre-release gate: tidy, staticcheck, unreachable code, govulncheck, every test without kept results, release trust, self-hosting
#   make test-langchain     -- run the pinned disposable LangChain proof
#   make fmt-check          -- reject unformatted non-ignored Go sources
#   make fmt                -- format all Go sources
#   make vet                -- run go vet
#   make lint               -- run the newest staticcheck
#   make coverage           -- measure root and template coverage
#   make cover              -- measure coverage and write root/template HTML reports
#   make fuzz               -- run every discovered Go fuzz target with a bounded budget
#   make clean              -- remove build artifacts + dist/
#   make run ARGS="--help"  -- build and run with args
#   make tidy               -- go mod tidy
#   make release            -- build release binaries for dist/ (darwin, linux, windows)
#   make completion         -- emit flat shell completion artifacts into dist/
#   make sbom               -- emit deterministic SPDX and CycloneDX SBOMs
#   make notices            -- emit deterministic third-party license notices
#   make skill              -- emit the embedded portable skill archive and manifest
#   make checksums          -- generate dist/SHA256SUMS over release artefacts
#   make verify-release      -- verify dist/ against the canonical release matrix
#   make self-host          -- run the clean-repository bootstrap golden path
#   make publication-audit  -- scan the public tree and post-boundary history
#   make reference-docs     -- regenerate registry-owned Markdown reference sections
#   make reference-docs-check -- fail when generated Markdown references drift
#   make benchmark-record   -- record the calibrated benchmark suite
#   make benchmark-profile  -- record bounded pprof/trace evidence for real workloads
#   make benchmark-pgo      -- compare -pgo=off and profile-guided host builds
#   make benchmark-compare  -- compare a result with the checked baseline
#   make benchmark-baseline -- intentionally refresh the checked baseline

# go takes the spelling of the directory from here. On a disk that ignores case another
# spelling would be another directory with its own builds and test results.
export PWD := $(CURDIR)
GO        ?= go
# The settings of the tests and of a release, so a package is compiled once for all of them.
GO_RUN     = CGO_ENABLED=0 $(GO) run -trimpath
PYTHON    ?= python3
BIN       := reconc
PKG       := ./...
BINDIR    := .build/bin
# The history up to the commit in this file is audited already. Empty audits all of it.
AUDIT_RECORD := .build/publication-audit.txt
DISTDIR   := dist
# Export only a selected tag: an empty exported RELEASE_TAG would give every
# make-driven go test a different test-cache key than a direct go test run.
ifdef RELEASE_TAG
export RELEASE_TAG
endif
PROVENANCE_PKG := reconc.dev/reconc/buildprovenance
# Staticcheck and Govulncheck always run at their newest release.
STATICCHECK_VERSION := latest
# Fewer tests at the same time need less processor time in total, because they
# do not wait for each other, and leave the machine to the person who works on it.
TEST_PARALLELISM ?= 2
# One package drives hundreds of real sessions and Git repositories in sequence;
# on a busy machine it needs more than the ten minutes go test allows.
TEST_TIMEOUT ?= 60m
BENCHMARK_COUNT ?= 5
BENCHMARK_BENCHTIME ?= 250ms
BENCHMARK_REPETITIONS ?= 3
BENCHMARK_RESULT ?= .build/benchmarks/current.json
BENCHMARK_RSS_DIAGNOSTICS ?= .build/benchmarks/rss-diagnostics.json
BENCHMARK_COMPARISON ?= .build/benchmarks/comparison.json
BENCHMARK_BASELINE ?= scripts/benchmarks/baseline.json
BENCHMARK_PROFILE_DIR ?= .build/profiles/current
BENCHMARK_PROFILE_GROUPS ?= hook-worker-end-to-end,runtime-lockfile-decode,runtime-source-freshness,session-evidence-workloads
BENCHMARK_PGO_PROFILE ?= $(BENCHMARK_PROFILE_DIR)/01-hook-worker-end-to-end.cpu.pprof
BENCHMARK_PGO_DIR ?= .build/benchmarks/pgo
RELEASE_COMMIT ?= $(shell git rev-parse HEAD)
SOURCE_DATE_EPOCH ?= $(shell git show -s --format=%ct $(RELEASE_COMMIT))

# Release matrix. Each entry is OS/ARCH separated by '/'. Extend here
# to ship another platform -- nothing else needs to change.
RELEASE_TARGETS := \
	darwin/amd64 \
	darwin/arm64 \
	linux/amd64 \
	linux/arm64 \
	windows/amd64

.PHONY: build test-fast test release-check test-langchain test-release-trust self-host publication-audit harness-pack-check reference-docs reference-docs-check fmt-check fmt vet lint coverage cover fuzz clean run tidy release completion manpage sbom notices skill checksums verify-release bench benchmark-record benchmark-profile benchmark-pgo benchmark-compare benchmark-baseline check-test-parallelism

build: check-build-identity
	@mkdir -p $(BINDIR)
	@version=$$(./scripts/build/resolve-version.sh) || exit $$?; \
	 goos=$$($(GO) env GOOS); \
	 goarch=$$($(GO) env GOARCH); \
	 marker=$$($(GO_RUN) ./cmd/reconc-build-provenance --root . --goos "$$goos" --goarch "$$goarch" --version "$$version") || exit $$?; \
	 CGO_ENABLED=0 $(GO) build -trimpath \
	   -ldflags "-X main.Version=$$version -X $(PROVENANCE_PKG).BuildMarker=$$marker -s -w" \
	   -o $(BINDIR)/$(BIN) ./cmd/reconc || exit $$?; \
	 $(GO_RUN) ./cmd/reconc-build-provenance --root . --goos "$$goos" --goarch "$$goarch" --version "$$version" --verify-binary $(BINDIR)/$(BIN)

.PHONY: check-build-identity
check-build-identity:
	@./scripts/build/resolve-version.sh >/dev/null

.PHONY: check-release-identity
check-release-identity: check-build-identity
	@test -n "$${RELEASE_TAG:-}" || { printf 'release artifacts require an explicitly selected RELEASE_TAG.\n' >&2; exit 64; }

check-test-parallelism:
	@case "$(TEST_PARALLELISM)" in \
	  ''|*[!0-9]*|0*) printf 'TEST_PARALLELISM must be a positive integer, got %s\n' "$(TEST_PARALLELISM)" >&2; exit 64 ;; \
	esac

test-fast: check-test-parallelism
	$(MAKE) --no-print-directory fmt-check
	$(MAKE) --no-print-directory reference-docs-check
	$(if $(filter ./...,$(PKG)),GO="$(GO)" ./scripts/tests/go-test-all.sh $(TEST_PARALLELISM) -vet=off -timeout $(TEST_TIMEOUT) -parallel=1,CGO_ENABLED=0 $(GO) test -trimpath -cpu=$(TEST_PARALLELISM) -vet=off -p=$(TEST_PARALLELISM) -timeout $(TEST_TIMEOUT) -parallel=1 $(PKG))
	(cd harness/template && CGO_ENABLED=0 GOFLAGS=-trimpath $(GO) test -cpu=$(TEST_PARALLELISM) -vet=off -p=$(TEST_PARALLELISM) -parallel=1 ./...)

# The commit gate keeps every functional test and the publication audit and
# lets Go reuse cached results of unchanged packages. Staticcheck, govulncheck,
# and release trust run only in release-check, race detection and vet only in
# the release workflow, so every test run disables go test's implicit vet subset.
test: check-test-parallelism
	$(MAKE) --no-print-directory fmt-check
	$(MAKE) --no-print-directory publication-audit
	$(if $(filter ./...,$(PKG)),GO="$(GO)" ./scripts/tests/go-test-all.sh $(TEST_PARALLELISM) -vet=off -timeout $(TEST_TIMEOUT) -parallel=1,CGO_ENABLED=0 $(GO) test -trimpath -cpu=$(TEST_PARALLELISM) -vet=off -p=$(TEST_PARALLELISM) -timeout $(TEST_TIMEOUT) -parallel=1 $(PKG))
	(cd harness/template && CGO_ENABLED=0 GOFLAGS=-trimpath $(GO) test -cpu=$(TEST_PARALLELISM) -vet=off -p=$(TEST_PARALLELISM) -parallel=1 ./...)

GOVULNCHECK_VERSION := latest

# The pre-release gate runs every test again before an explicitly authorized
# release, and nothing that the go commands of tests kept from an earlier run
# counts. Vet and the race detector run in the release workflow.
release-check: check-test-parallelism
	$(GO_RUN) ./scripts/build/legacy-hook-generators --check-releases
	$(MAKE) --no-print-directory fmt-check
	$(MAKE) --no-print-directory publication-audit AUDIT_RECORD=
	$(GO) mod tidy -diff
	(cd harness/template && $(GO) mod tidy -diff)
	$(MAKE) --no-print-directory lint
	$(GO_RUN) ./scripts/audits/unreachable-code
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) $(PKG)
	(cd harness/template && $(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...)
	GO="$(GO)" RECONC_TEST_GO_RUN="$$(date +%s)" ./scripts/tests/go-test-all.sh $(TEST_PARALLELISM) -vet=off -count=1 -timeout $(TEST_TIMEOUT) -parallel=1
	(cd harness/template && CGO_ENABLED=0 GOFLAGS=-trimpath $(GO) test -cpu=$(TEST_PARALLELISM) -vet=off -p=$(TEST_PARALLELISM) -parallel=1 -count=1 ./...)
	TEST_PARALLELISM="$(TEST_PARALLELISM)" ./scripts/tests/release-trust.sh
	$(MAKE) --no-print-directory self-host

test-release-trust: check-test-parallelism
	TEST_PARALLELISM="$(TEST_PARALLELISM)" ./scripts/tests/release-trust.sh

test-langchain:
	PYTHON="$(PYTHON)" ./scripts/tests/langchain-integration.sh

self-host: build
	RECONC_BIN="$(CURDIR)/$(BINDIR)/$(BIN)" ./scripts/tests/self-hosting.sh

publication-audit:
	$(MAKE) --no-print-directory reference-docs-check
	$(GO_RUN) ./scripts/audits/publication --root . --record "$(AUDIT_RECORD)"
	$(MAKE) --no-print-directory harness-pack-check

harness-pack-check:
	$(GO_RUN) ./scripts/build/harness-pack --check

reference-docs:
	$(GO_RUN) ./scripts/build/reference-docs --root .

reference-docs-check:
	$(GO_RUN) ./scripts/build/reference-docs --root . --check

fmt-check:
	@unformatted="$$(git ls-files -co --exclude-standard -z -- '*.go' | xargs -0 gofmt -l)"; \
	 test -z "$$unformatted" || { \
	   printf 'Go files require gofmt:\n%s\n' "$$unformatted" >&2; \
	   exit 1; \
	 }

fmt:
	$(GO) fmt $(PKG)
	(cd harness/template && $(GO) fmt ./...)

vet:
	$(GO) vet $(PKG)
	(cd harness/template && $(GO) vet ./...)

lint:
	$(GO) run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) $(PKG)
	(cd harness/template && $(GO) run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...)

coverage: check-test-parallelism
	GO="$(GO)" TEST_PARALLELISM="$(TEST_PARALLELISM)" TEST_TIMEOUT="$(TEST_TIMEOUT)" ./scripts/tests/coverage.sh

cover: check-test-parallelism
	GO="$(GO)" TEST_PARALLELISM="$(TEST_PARALLELISM)" TEST_TIMEOUT="$(TEST_TIMEOUT)" ./scripts/tests/coverage.sh --html

fuzz:
	GO="$(GO)" ./scripts/tests/run-fuzz.sh

# With -bench the go command runs one package after another, and the limit of
# parallel tests does not reach benchmarks.
bench:
	$(GO) test -run '^$$' -bench . -benchmem -benchtime=1000x $(PKG)

benchmark-record:
	$(GO) run ./scripts/benchmarks/history record --root . --count $(BENCHMARK_COUNT) --repetitions $(BENCHMARK_REPETITIONS) --benchtime $(BENCHMARK_BENCHTIME) --output $(BENCHMARK_RESULT) --rss-diagnostics $(BENCHMARK_RSS_DIAGNOSTICS)

benchmark-profile:
	$(GO) run ./scripts/benchmarks/history record --root . --count $(BENCHMARK_COUNT) --repetitions $(BENCHMARK_REPETITIONS) --benchtime $(BENCHMARK_BENCHTIME) --output $(BENCHMARK_RESULT) --rss-diagnostics $(BENCHMARK_RSS_DIAGNOSTICS) --profile-dir $(BENCHMARK_PROFILE_DIR) --profile-groups "$(BENCHMARK_PROFILE_GROUPS)"

benchmark-pgo:
	GO="$(GO)" ./scripts/benchmarks/pgo.sh --root . --profile "$(BENCHMARK_PGO_PROFILE)" --output-dir "$(BENCHMARK_PGO_DIR)"

benchmark-compare:
	$(GO) run ./scripts/benchmarks/history compare --baseline $(BENCHMARK_BASELINE) --result $(BENCHMARK_RESULT) --output $(BENCHMARK_COMPARISON)

benchmark-baseline:
	@test "$(CONFIRM_BENCHMARK_BASELINE)" = "1" || { printf 'Set CONFIRM_BENCHMARK_BASELINE=1 to refresh %s intentionally.\n' "$(BENCHMARK_BASELINE)" >&2; exit 64; }
	$(GO) run ./scripts/benchmarks/history baseline --result $(BENCHMARK_RESULT) --output $(BENCHMARK_BASELINE) --refresh

clean:
	rm -rf .build $(DISTDIR) coverage.out coverage.html harness/template/coverage.out harness/template/coverage.html

run: build
	$(BINDIR)/$(BIN) $(ARGS)

tidy:
	$(GO) mod tidy
	(cd harness/template && $(GO) mod tidy)

# Cross-compile one target from RELEASE_TARGETS. Invoked by `release`.
# Usage: make release-one TARGET=darwin/arm64
.PHONY: release-one
release-one: check-build-identity
	@mkdir -p $(DISTDIR)
	@version=$$(./scripts/build/resolve-version.sh) || exit $$?; \
	 os=$${TARGET%/*}; arch=$${TARGET##*/}; \
	 ext=$$( [ "$$os" = "windows" ] && echo ".exe" || echo "" ); \
	 out=$(DISTDIR)/$(BIN)-$$version-$$os-$$arch$$ext; \
	 marker=$$($(GO_RUN) ./cmd/reconc-build-provenance --root . --goos "$$os" --goarch "$$arch" --version "$$version") || exit $$?; \
	 echo "building $$out"; \
	 GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 \
	   $(GO) build -trimpath \
	     -ldflags "-X main.Version=$$version -X $(PROVENANCE_PKG).BuildMarker=$$marker -s -w" \
	     -o $$out ./cmd/reconc || exit $$?; \
	 $(GO_RUN) ./cmd/reconc-build-provenance --root . --goos "$$os" --goarch "$$arch" --version "$$version" --verify-binary $$out

# The publication audit runs in CI, whose success the release workflow
# requires for the release commit. Targets build concurrently.
release: check-release-identity
	@$(MAKE) --no-print-directory clean
	@mkdir -p $(DISTDIR)
	@set -eu; pids=""; for t in $(RELEASE_TARGETS); do \
	  $(MAKE) --no-print-directory release-one TARGET=$$t & pids="$$pids $$!"; \
	done; status=0; for pid in $$pids; do wait $$pid || status=1; done; exit $$status
	@$(MAKE) --no-print-directory completion
	@$(MAKE) --no-print-directory manpage
	@$(MAKE) --no-print-directory checksums
	@echo
	@version=$$(./scripts/build/resolve-version.sh) || exit $$?; printf 'Release %s ready in %s/:\n' "$$version" "$(DISTDIR)"
	@ls -1 $(DISTDIR)

completion: check-build-identity
	@mkdir -p $(DISTDIR)
	@version=$$(./scripts/build/resolve-version.sh) || exit $$?; \
	 GO="$(GO)" ./scripts/release/generated-assets.sh generate completion "$(DISTDIR)" "$$version" "$(RELEASE_COMMIT)" "$(SOURCE_DATE_EPOCH)"
	@echo "completion scripts -> $(DISTDIR)/"

manpage: check-build-identity
	@mkdir -p $(DISTDIR)
	@version=$$(./scripts/build/resolve-version.sh) || exit $$?; \
	 GO="$(GO)" ./scripts/release/generated-assets.sh generate manpage "$(DISTDIR)" "$$version" "$(RELEASE_COMMIT)" "$(SOURCE_DATE_EPOCH)"
	@echo "man page -> $(DISTDIR)/reconc.1"

sbom: check-build-identity
	@mkdir -p $(DISTDIR)
	@version=$$(./scripts/build/resolve-version.sh) || exit $$?; \
	 GO="$(GO)" ./scripts/release/generated-assets.sh generate sbom "$(DISTDIR)" "$$version" "$(RELEASE_COMMIT)" "$(SOURCE_DATE_EPOCH)"
	@echo "SBOMs -> $(DISTDIR)/"

notices: check-build-identity
	@mkdir -p $(DISTDIR)
	@version=$$(./scripts/build/resolve-version.sh) || exit $$?; \
	 GO="$(GO)" ./scripts/release/generated-assets.sh generate notices "$(DISTDIR)" "$$version" "$(RELEASE_COMMIT)" "$(SOURCE_DATE_EPOCH)" $(RELEASE_TARGETS)
	@echo "license notices -> $(DISTDIR)/"

skill:
	@mkdir -p $(DISTDIR)
	@version=$$(./scripts/build/resolve-version.sh) || exit $$?; \
	 GO="$(GO)" ./scripts/release/generated-assets.sh generate skill "$(DISTDIR)" "$$version" "$(RELEASE_COMMIT)" "$(SOURCE_DATE_EPOCH)"
	@echo "portable skill -> $(DISTDIR)/"

checksums: sbom notices skill
	@mkdir -p $(DISTDIR)
	@./scripts/release/copy-assets.sh $(DISTDIR)
	@./scripts/release/write-checksums.sh $(DISTDIR)
	@$(MAKE) --no-print-directory verify-release
	@echo "checksums -> $(DISTDIR)/SHA256SUMS"

verify-release: check-release-identity
	@version=$$(./scripts/build/resolve-version.sh) || exit $$?; \
	 GO="$(GO)" ./scripts/release/verify-artifacts.sh $(DISTDIR) $(BIN) "$$version" $(RELEASE_TARGETS)
