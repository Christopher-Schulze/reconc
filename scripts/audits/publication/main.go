package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

func main() {
	if err := runCLI(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "publication-audit:", err)
		os.Exit(auditExitCode(err))
	}
}

func runCLI(args []string, stdout, stderr io.Writer) error {
	return runCLIWithOptions(args, stdout, stderr, defaultAuditOptions())
}

func runCLIWithOptions(args []string, stdout, stderr io.Writer, options auditOptions) error {
	flags := flag.NewFlagSet("publication-audit", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&options.Root, "root", options.Root, "repository root")
	flags.StringVar(&options.Record, "record", options.Record, "file that keeps the last audited commit, so the next audit starts there")
	coverageOnly := flags.Bool("coverage-review-only", false, "scan current project text for numeric coverage requirements")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 && !*coverageOnly {
		return fmt.Errorf("usage: publication-audit [--root PATH]")
	}
	// The audit scans every post-boundary blob. Keep a hard deadline, but leave
	// enough headroom for race-instrumented and resource-constrained CI runners.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if *coverageOnly {
		return runCoverageAudit(ctx, options.Root, flags.Args(), stdout)
	}
	report, err := auditRepository(ctx, options)
	if err != nil {
		return err
	}
	if len(report.Findings) > 0 {
		for _, finding := range report.Findings {
			location := finding.Path
			if finding.Line > 0 {
				location = fmt.Sprintf("%s:%d", location, finding.Line)
			}
			fmt.Fprintf(stderr, "%s [%s]: %s\n", location, finding.Rule, finding.Detail)
		}
		return fmt.Errorf("%d publication boundary finding(s)", len(report.Findings))
	}
	since := ""
	if report.Since != "" {
		since = " since the audited commit " + report.Since[:min(12, len(report.Since))]
	}
	fmt.Fprintf(
		stdout,
		"publication-audit: ok (%d tracked files, %d post-boundary commits, %d post-boundary blobs%s)\n",
		report.TrackedFiles,
		report.AuditedCommits,
		report.AuditedHistoricalBlobs,
		since,
	)
	return nil
}

func auditExitCode(err error) int {
	var scanError *coverageScanError
	if errors.As(err, &scanError) {
		return 2
	}
	return 1
}
