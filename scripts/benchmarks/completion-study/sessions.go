package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

// smallestGroup is the number of turns a host needs to be shown on its own.
const smallestGroup = 10

// sessionCounts is what leaves the machine about past sessions: counts only.
type sessionCounts struct {
	Days  int         `json:"days"`
	Hosts []hostCount `json:"hosts"`
	// LeftOut counts turns that were not judged, by reason.
	LeftOut map[string]int `json:"left_out"`
	// Labels is the hand check of the claim label.
	Labels labelCheck `json:"labels"`
	Limits string     `json:"limits"`
}

type hostCount struct {
	Host     string         `json:"host"`
	Evidence map[string]int `json:"evidence"`
}

type labelCheck struct {
	Right int `json:"right"`
	Total int `json:"total"`
	// Missed counts claims in the same samples that the scan did not count.
	Missed int `json:"missed"`
}

// scanAnswer is the part of `reconc scan --json` that is used.
type scanAnswer struct {
	Hosts []struct {
		Host      string         `json:"host"`
		Completed map[string]int `json:"completed"`
	} `json:"hosts"`
	LeftOut map[string]int `json:"left_out"`
}

func runSessions(ctx context.Context, arguments []string) error {
	flags := flag.NewFlagSet("sessions", flag.ContinueOnError)
	reconc := flags.String("reconc", "", "path of the reconc binary (required)")
	output := flags.String("output", "", "result file (required)")
	days := flags.Int("days", 30, "days to read")
	right := flags.Int("labels-right", 0, "hand-labeled claims that were right")
	total := flags.Int("labels-total", 0, "hand-labeled claims")
	missed := flags.Int("labels-missed", 0, "claims in the labeled samples that the scan left out")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *reconc == "" || *output == "" || *total < 1 || *right > *total {
		return errors.New("sessions needs --reconc, --output, --labels-right and --labels-total")
	}
	result, err := execute(ctx, request{Env: os.Environ(), Argv: []string{*reconc, "scan", "--json", "--days", fmt.Sprint(*days)}, Timeout: 10 * time.Minute})
	if err != nil || !result.green() {
		return fmt.Errorf("reconc scan: exit %d: %w", result.Exit, err)
	}
	counts, err := countSessions(result.Output)
	if err != nil {
		return err
	}
	counts.Days, counts.Labels = *days, labelCheck{Right: *right, Total: *total, Missed: *missed}
	body, err := json.MarshalIndent(counts, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(*output, append(body, '\n'), 0o600)
}

// countSessions keeps known names with numbers and refuses everything else.
func countSessions(text string) (sessionCounts, error) {
	start := strings.Index(text, "{\n")
	if start < 0 {
		return sessionCounts{}, errors.New("reconc scan gave no JSON")
	}
	var answer scanAnswer
	if err := json.NewDecoder(strings.NewReader(text[start:])).Decode(&answer); err != nil {
		return sessionCounts{}, err
	}
	counts := sessionCounts{LeftOut: map[string]int{}, Limits: "One developer, two hosts and chosen projects are no sample of users. In a part of the sessions Reconc was installed."}
	small := hostCount{Host: "other", Evidence: map[string]int{}}
	for _, host := range answer.Hosts {
		one := hostCount{Host: host.Host, Evidence: map[string]int{}}
		if host.Host != "claude" && host.Host != "codex" {
			return sessionCounts{}, errors.New("an unknown host in the answer of reconc scan")
		}
		for _, name := range []string{"passed", "stale", "not_run", "failed", "unfinished", "unknown"} {
			one.Evidence[name] = host.Completed[name]
		}
		if host.Completed["total"] >= smallestGroup {
			counts.Hosts = append(counts.Hosts, one)
			continue
		}
		for name, count := range one.Evidence {
			small.Evidence[name] += count
		}
	}
	for _, count := range small.Evidence {
		if count > 0 {
			counts.Hosts = append(counts.Hosts, small)
			break
		}
	}
	for _, name := range []string{"partial", "unclear_claim", "no_claim", "maybe_changed", "no_source_change", "unreadable_records"} {
		counts.LeftOut[name] = answer.LeftOut[name]
	}
	return counts, nil
}
