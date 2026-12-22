package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const internalPrefix = "reconc.dev/reconc/internal/"

// actionSubsystem lists the optional Action Plane packages. The compiled action
// plan in internal/action is part of the lockfile and therefore not included.
var actionSubsystem = []string{
	"actionevidence", "actionledger", "actionledgerexport", "actionstate", "mcpgateway",
}

func TestCoreDoesNotDependOnTheActionSubsystem(t *testing.T) {
	tests := []struct {
		name string
		// allowedImporter may import the subsystem directly.
		allowedImporter string
	}{
		{name: "runtime"},
		{name: "runtime/agentsession"},
		{name: "completiongate"},
		{name: "compiler"},
		{name: "hooks"},
		{name: "bootstrap"},
		// An impact report states which ledger event a phase records, so
		// impactlab uses the event type that actionledger defines and validates.
		{name: "cireport", allowedImporter: "impactlab"},
	}
	for _, goos := range []string{"darwin", "linux", "windows"} {
		imports := internalImports(t, goos)
		for _, test := range tests {
			t.Run(goos+"/"+test.name, func(t *testing.T) {
				if _, ok := imports[test.name]; !ok {
					t.Fatalf("package %s does not exist", test.name)
				}
				for _, chain := range subsystemChains(imports, test.name, test.allowedImporter) {
					t.Errorf("forbidden import: %s", strings.Join(chain, " -> "))
				}
			})
		}
	}
}

func internalImports(t *testing.T, goos string) map[string][]string {
	t.Helper()
	command := exec.Command("go", "list", "-f", `{{.ImportPath}} {{join .Imports " "}}`, internalPrefix+"...")
	command.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
	command.Stderr = os.Stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("list %s packages: %v", goos, err)
	}
	imports := map[string][]string{}
	for line := range strings.Lines(string(output)) {
		fields := strings.Fields(line)
		name := strings.TrimPrefix(fields[0], internalPrefix)
		imports[name] = []string{}
		for _, path := range fields[1:] {
			if imported, ok := strings.CutPrefix(path, internalPrefix); ok {
				imports[name] = append(imports[name], imported)
			}
		}
	}
	return imports
}

// subsystemChains returns one shortest import chain from start for every
// importer that reaches the action subsystem directly.
func subsystemChains(imports map[string][]string, start, allowedImporter string) [][]string {
	var found [][]string
	visited := map[string]bool{start: true}
	for queue := [][]string{{start}}; len(queue) > 0; queue = queue[1:] {
		chain := queue[0]
		importer := chain[len(chain)-1]
		for _, imported := range imports[importer] {
			next := append(slices.Clone(chain), imported)
			if slices.Contains(actionSubsystem, imported) {
				if importer != allowedImporter {
					found = append(found, next)
				}
				continue
			}
			if !visited[imported] {
				visited[imported] = true
				queue = append(queue, next)
			}
		}
	}
	return found
}
