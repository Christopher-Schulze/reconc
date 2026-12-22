// Command unreachable-code reports functions that no main package reaches on
// any supported system. A function that only one system uses is live, so each
// system is analyzed on its own and only common results count.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"sync"
	"time"
)

const (
	analyzer        = "golang.org/x/tools/cmd/deadcode"
	analysisTimeout = 10 * time.Minute
	maxReportBytes  = 16 << 20
)

var systems = []string{"darwin", "linux", "windows"}

type deadPackage struct {
	Path  string
	Funcs []struct {
		Name     string
		Position struct {
			File string
			Line int
		}
	}
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), analysisTimeout)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "unreachable-code:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	reports := make([][]deadPackage, len(systems))
	failures := make([]error, len(systems))
	var analyses sync.WaitGroup
	for index, system := range systems {
		analyses.Go(func() {
			reports[index], failures[index] = analyze(ctx, system)
		})
	}
	analyses.Wait()
	if err := errors.Join(failures...); err != nil {
		return err
	}
	functions := unreachableEverywhere(reports)
	for _, function := range functions {
		fmt.Println(function)
	}
	if len(functions) > 0 {
		return fmt.Errorf("%d function(s) are unreachable on %v", len(functions), systems)
	}
	return nil
}

// analyze builds the analyzer for the host and points it at the target system.
func analyze(ctx context.Context, system string) ([]deadPackage, error) {
	command := exec.CommandContext(ctx, "go", "run", "-exec", "env GOOS="+system, analyzer+"@latest", "-json", "./cmd/...", "./scripts/...")
	command.Stderr = os.Stderr
	output, err := command.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("analyze %s: %w", system, err)
	}
	if err := command.Start(); err != nil {
		return nil, fmt.Errorf("analyze %s: %w", system, err)
	}
	var report []deadPackage
	decodeErr := json.NewDecoder(io.LimitReader(output, maxReportBytes)).Decode(&report)
	if decodeErr != nil {
		// Closing the pipe ends an analyzer that still writes.
		decodeErr = errors.Join(decodeErr, output.Close())
	}
	if err := command.Wait(); err != nil {
		return nil, fmt.Errorf("analyze %s: %w", system, err)
	}
	if decodeErr != nil {
		return nil, fmt.Errorf("decode %s analysis: %w", system, decodeErr)
	}
	return report, nil
}

// unreachableEverywhere matches by package and name: one function can have a
// separate implementation file for each system.
func unreachableEverywhere(reports [][]deadPackage) []string {
	seen := map[string]int{}
	position := map[string]string{}
	for _, report := range reports {
		for _, pkg := range report {
			for _, function := range pkg.Funcs {
				name := pkg.Path + "." + function.Name
				seen[name]++
				position[name] = fmt.Sprintf("%s:%d: %s", function.Position.File, function.Position.Line, name)
			}
		}
	}
	var functions []string
	for name, count := range seen {
		if count == len(reports) {
			functions = append(functions, position[name])
		}
	}
	slices.Sort(functions)
	return functions
}
