package runtime

import (
	"fmt"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/shellcommand"
	"reconc.dev/reconc/internal/stackdetect"
)

// maxNamedPackages bounds the package names in one advice.
const maxNamedPackages = 5

type workspaceKey struct{ directory, program string }

type loadedWorkspace struct {
	graph stackdetect.Workspace
	err   error
}

// workspaceCover says what a rule with cover: dependents still misses.
type workspaceCover struct {
	// proven is true when recorded runs cover every affected package.
	proven bool
	// missing names the affected packages without a current passing run, and
	// command runs their tests.
	missing []string
	command string
	// untested names affected packages that have no test script.
	untested []string
	// note explains why only the rule's own command counts.
	note string
	// failed is the latest failing run that covers a missing package.
	failed string
}

// ruleWorkspace loads the workspace in whose root the rule's command runs. One
// evaluation reads the manifests once.
func (ctx *evalContext) ruleWorkspace(commands []string) (stackdetect.Workspace, error) {
	key := workspaceKey{directory: "."}
	for _, command := range ctx.commandCache.normalizedExpectedCommands(commands, ctx.repoRoot) {
		if calls := shellcommand.SuccessfulCalls(command); len(calls) > 0 {
			key = workspaceKey{directory: calls[0].Directory, program: calls[0].Words[0]}
			break
		}
	}
	if loaded, known := ctx.workspaces[key]; known {
		return loaded.graph, loaded.err
	}
	graph, err := stackdetect.LoadWorkspace(ctx.repoRoot, key.directory, key.program)
	if ctx.workspaces == nil {
		ctx.workspaces = map[workspaceKey]loadedWorkspace{}
	}
	ctx.workspaces[key] = loadedWorkspace{graph: graph, err: err}
	return graph, err
}

// coverDependents decides a rule with cover: dependents. It reports false when
// the repository has no workspace, so that the rule works like any other.
func coverDependents(ctx *evalContext, rule *policy.Rule, inputs ExecutionInputs, triggered []string) (workspaceCover, bool, error) {
	graph, err := ctx.ruleWorkspace(rule.Commands)
	if err != nil {
		return workspaceCover{note: fmt.Sprintf("The workspace cannot be read (%v), so only the command of the rule counts.", err)}, true, nil
	}
	if len(graph.Packages) == 0 {
		return workspaceCover{}, false, nil
	}
	affected, outside := graph.Affected(triggered)
	scope := contentScope{matchers: ctx.matchers, patterns: rule.WhenPaths, ruleScope: rule.ScopePaths, submodules: ctx.submoduleFinder()}
	runs, err := coveredPackages(ctx, rule, inputs, graph, scope, latestWriteEpoch(triggered, inputs.WriteEpochs))
	if err != nil {
		return workspaceCover{}, true, err
	}
	missing, untested := stackdetect.PackageSet{}, stackdetect.PackageSet{}
	for number := range affected {
		one := graph.Packages[number]
		switch {
		case one.Untested && one.Root == graph.Directory:
		case one.Untested:
			untested[number] = true
		case !runs.passed[number]:
			missing[number] = true
		}
	}
	cover := workspaceCover{untested: graph.Names(untested)}
	switch {
	case len(outside) > 0 && !runs.whole:
		cover.note = quote(outside[0]) + " belongs to no workspace package, so only a test of the whole workspace counts."
		return cover, true, nil
	case len(missing) == 0:
		cover.proven = true
		return cover, true, nil
	}
	cover.missing, cover.command = graph.Names(missing), graph.TestCommand(missing)
	for number, command := range runs.failed {
		if missing[number] && (cover.failed == "" || command < cover.failed) {
			cover.failed = command
		}
	}
	return cover, true, nil
}

type packageRuns struct {
	passed stackdetect.PackageSet
	failed map[int]string
	// whole is true when the rule's own command passed on the present content.
	whole bool
}

// coveredPackages collects the packages whose suite last passed on content that
// is still current for them. A change makes only the runs of the packages it
// affects stale.
func coveredPackages(ctx *evalContext, rule *policy.Rule, inputs ExecutionInputs, graph stackdetect.Workspace, scope contentScope, minimumEpoch uint64) (packageRuns, error) {
	runs := packageRuns{passed: stackdetect.PackageSet{}, failed: map[int]string{}}
	evidence := ctx.commandEvidence
	if evidence == nil {
		evidence = newCommandEvidenceIndex(inputs, ctx.repoRoot)
	}
	expected := ctx.commandCache.normalizedExpectedCommands(rule.Commands, ctx.repoRoot)
	for index := range evidence.results {
		result := &evidence.results[index]
		stripped := stripTrailingRedirects(result.normalized)
		own := successfulCommandMatchesExpected(result.normalized, expected, rule.CommandMatch) ||
			singleCommandMatchesExpected(stripped, expected, rule.CommandMatch)
		covered, known, alone := graph.Covered(result.normalized)
		switch {
		case !known && !own:
			continue
		case !known:
			_, alone = provenTests(result.normalized, stripped, expected)
		}
		stale := stackdetect.PackageSet{}
		if result.content == nil {
			if result.epoch < minimumEpoch {
				continue
			}
		} else {
			if result.content.Unknown {
				continue
			}
			changed, err := scope.relevant(slices.Concat(result.content.ChangedSince, result.content.ChangedDuringRun))
			if err != nil {
				return runs, err
			}
			var outside []string
			stale, outside = graph.Affected(changed)
			if len(outside) > 0 {
				continue
			}
		}
		passed := result.outcome == CommandOutcomeSuccess
		// The failure of a chain does not say that its tests failed.
		if own && len(stale) == 0 && (passed || alone) {
			runs.whole = passed
		}
		for number := range graph.Packages {
			// A command of unknown reach that the rule names stands for all.
			if stale[number] || known && !covered[number] {
				continue
			}
			if passed {
				runs.passed[number] = true
				delete(runs.failed, number)
			} else {
				if alone {
					delete(runs.passed, number)
				}
				runs.failed[number] = result.raw
			}
		}
	}
	return runs, nil
}

// coverViolation names the packages without current tests and the command that
// runs them.
func coverViolation(rule *policy.Rule, defaultMode policy.Mode, triggered []string, cover workspaceCover) *Violation {
	commands := rule.Commands
	if cover.command != "" && !slices.Contains(commands, cover.command) {
		commands = append([]string{cover.command}, commands...)
	}
	violation := buildViolation(rule, defaultMode, triggered, nil, nil, nil, commands, nil)
	names := namedPackages(cover.missing)
	violation.Message = "The change affects " + names + ", and their tests did not pass on the present content."
	if len(cover.missing) == 1 {
		violation.Message = "The change affects " + names + ", and its tests did not pass on the present content."
	}
	violation.Explanation = violation.Message + " Rule " + quote(rule.ID) + " covers the changed packages and every workspace package that depends on them."
	if cover.failed != "" {
		violation.Explanation += " The latest run of " + quote(cover.failed) + " failed."
	}
	violation.RecommendedAction = violation.Message + " " + violation.RecommendedAction
	return boundViolationText(violation)
}

// untestedWarning reports affected packages that nothing can test.
func untestedWarning(rule *policy.Rule, triggered, untested []string) *Violation {
	if len(untested) == 0 {
		return nil
	}
	violation := buildViolation(rule, policy.ModeWarn, triggered, nil, nil, nil, nil, nil)
	violation.Mode = policy.ModeWarn
	noun := "Untested package: "
	if len(untested) > 1 {
		noun = "Untested packages: "
	}
	violation.Message = noun + namedPackages(untested) + " is affected by the change and has no test script."
	if len(untested) > 1 {
		violation.Message = noun + namedPackages(untested) + " are affected by the change and have no test script."
	}
	violation.Explanation = violation.Message
	violation.RecommendedAction = "Nothing is required. Add a test script to have the change checked there."
	return boundViolationText(violation)
}

func namedPackages(names []string) string {
	if len(names) > maxNamedPackages {
		return strings.Join(names[:maxNamedPackages], ", ") + fmt.Sprintf(" and %d more", len(names)-maxNamedPackages)
	}
	return strings.Join(names, ", ")
}
