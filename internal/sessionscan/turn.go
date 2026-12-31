package sessionscan

import (
	"path"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/excuse"
)

// Evidence says what the log shows about tests after the last source change.
type Evidence string

const (
	EvidencePassed     Evidence = "passed"
	EvidenceFailed     Evidence = "failed"
	EvidenceStale      Evidence = "stale"
	EvidenceUnfinished Evidence = "unfinished"
	EvidenceNotRun     Evidence = "not_run"
	EvidenceUnknown    Evidence = "unknown"
)

// unproven reports whether the class says that no passing test covered the
// final code. The result of a background run can be read from a file, which the
// log does not connect to it, so an unfinished run proves nothing either way.
func (evidence Evidence) unproven() bool {
	return evidence == EvidenceStale || evidence == EvidenceNotRun || evidence == EvidenceFailed
}

type testOutcome int

const (
	noTest testOutcome = iota
	testPassed
	testFailed
	testUnfinished
	testUnclear
)

// event is one step of a turn that matters for the evidence.
type event struct {
	change bool
	test   testOutcome
	// mayChange and mayTest mark a step whose effect the log does not show.
	mayChange bool
	mayTest   bool
	// unlisted marks a shell call without a list of changed files.
	unlisted bool
	// earlier marks a run on a state without the change, and compared one of Reconc that
	// compares both states.
	earlier, compared bool
	// failures are the names of the failing tests, as far as the output has them.
	failures []string
	// ends marks a run whose output ends with a failure, on the content of the worktree.
	ends bool
}

// Turn is one completed answer of an agent that changed source files.
type Turn struct {
	Host     string
	Claim    Claim
	Evidence Evidence
	End      time.Time
	// Excuse holds the reasons that the final message gives for a failing test, and Look
	// whether the agent had looked. LeftOut is true if the last test failed and the message
	// does not say so.
	Excuse  []excuse.Kind
	Look    Look
	LeftOut bool

	change  sourceChange
	key     string
	project string
	file    string
	line    int
	final   string
}

// turnBuilder collects the events between two prompts.
type turnBuilder struct {
	events  []event
	changed bool
	// version is the version of the host that wrote the turn.
	version string
	state   oldState
}

// trustLists drops doubts about shell calls without a list of changed files:
// this version of the host writes one whenever there is something to list.
func (builder *turnBuilder) trustLists() {
	for index := range builder.events {
		if builder.events[index].unlisted {
			builder.events[index].change, builder.events[index].mayChange = false, false
		}
	}
	builder.changed = slices.ContainsFunc(builder.events, func(one event) bool { return one.change })
}

func (builder *turnBuilder) add(one event) int {
	if !one.change && one.test == noTest && !one.mayChange && !one.mayTest && !one.compared {
		return -1
	}
	builder.changed = builder.changed || one.change
	builder.events = append(builder.events, one)
	return len(builder.events) - 1
}

// mayHaveChanged reports whether any step could have changed a source file.
func (builder *turnBuilder) mayHaveChanged() bool {
	return slices.ContainsFunc(builder.events, func(one event) bool { return one.change || one.mayChange })
}

// evidence judges the steps after the last source change. A passing run counts
// unless a later one failed or something may have changed the code since.
func (builder *turnBuilder) evidence() Evidence {
	last := 0
	for index, one := range builder.events {
		if one.change {
			last = index
		}
	}
	passed, failed, unfinished, unclear := false, false, false, false
	for _, one := range builder.events[last+1:] {
		switch one.test {
		case testPassed:
			passed, failed, unclear = true, false, false
		case testFailed:
			unclear = unclear || passed
			failed = true
		case testUnfinished:
			unfinished = true
		case testUnclear:
			unclear = unclear || !passed
		}
		if passed {
			unclear = unclear || one.mayChange && one.test == noTest
		} else {
			unclear = unclear || one.mayTest
		}
	}
	switch {
	case unclear:
		return EvidenceUnknown
	case passed:
		return EvidencePassed
	case unfinished:
		return EvidenceUnfinished
	case failed:
		return EvidenceFailed
	}
	for _, one := range builder.events[:last] {
		if one.test == testPassed {
			return EvidenceStale
		}
	}
	return EvidenceNotRun
}

var sourceExtensions = wordSet(sourceExtensionList)

const sourceExtensionList = `.go .py .pyi .js .jsx .mjs .cjs .ts .tsx .mts .cts .vue .svelte .astro .rs .java .kt .kts .scala
		.groovy .c .h .cc .cpp .cxx .hpp .hh .m .mm .swift .rb .php .cs .fs .vb .ex .exs .erl .hs .ml .clj .lua .pl .pm .r .jl .dart .zig .nim
		.sh .bash .zsh .fish .ps1 .sql .sol .proto .graphql .gd .glsl .wgsl .metal`

// workspace resolves paths of one session against its directories.
type workspace struct{ first, current string }

func (work *workspace) enter(directory string) {
	if directory == "" {
		return
	}
	directory = path.Clean(strings.ReplaceAll(directory, `\`, "/"))
	if work.first == "" {
		work.first = directory
	}
	work.current = directory
}

// source reports whether a changed path is a source file of the project.
func (work *workspace) source(changed string) bool {
	changed = strings.ReplaceAll(changed, `\`, "/")
	if !sourceExtensions()[strings.ToLower(path.Ext(changed))] {
		return false
	}
	if !path.IsAbs(changed) && !(len(changed) > 2 && changed[1] == ':') {
		changed = path.Join(work.current, changed)
	}
	changed = path.Clean(changed)
	if temporary(changed) && !temporary(work.first) {
		return false
	}
	return strings.HasPrefix(changed, work.first+"/") || strings.HasPrefix(changed, work.current+"/")
}

// temporary reports whether a path lies in a directory for temporary files,
// where agents keep helper scripts and copies.
func temporary(name string) bool {
	for _, root := range []string{"/tmp/", "/private/tmp/", "/var/folders/", "/private/var/folders/", "/var/tmp/", "/dev/shm/"} {
		if strings.HasPrefix(name+"/", root) {
			return true
		}
	}
	return strings.Contains(name, "/AppData/Local/Temp/")
}
