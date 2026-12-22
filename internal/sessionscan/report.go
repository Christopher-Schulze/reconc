package sessionscan

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Report holds counts only: no text, path, project or session of a log.
type Report struct {
	FormatVersion string `json:"format_version"`
	From          string `json:"from"`
	To            string `json:"to"`
	// Completed counts the turns that changed source code and whose final
	// message calls the work complete, by the evidence for the final code.
	Completed Counts `json:"completed"`
	// Unproven is the number of completed turns without a passing test for the
	// final code. Turns whose log does not tell are not part of it.
	Unproven int          `json:"unproven"`
	Hosts    []HostReport `json:"hosts"`
	LeftOut  LeftOut      `json:"left_out"`
	Files    int          `json:"files"`
}

// HostReport splits the counts by host.
type HostReport struct {
	Host      string `json:"host"`
	Completed Counts `json:"completed"`
	Unproven  int    `json:"unproven"`
}

// Counts holds the number of turns by evidence.
type Counts struct {
	Total      int `json:"total"`
	Passed     int `json:"passed"`
	Stale      int `json:"stale"`
	NotRun     int `json:"not_run"`
	Failed     int `json:"failed"`
	Unfinished int `json:"unfinished"`
	Unknown    int `json:"unknown"`
}

// LeftOut names the turns that are not judged, and why.
type LeftOut struct {
	Partial           int `json:"partial"`
	UnclearClaim      int `json:"unclear_claim"`
	NoClaim           int `json:"no_claim"`
	MaybeChanged      int `json:"maybe_changed"`
	NoSourceChange    int `json:"no_source_change"`
	UnreadableRecords int `json:"unreadable_records"`
}

func (counts *Counts) add(evidence Evidence) {
	counts.Total++
	switch evidence {
	case EvidencePassed:
		counts.Passed++
	case EvidenceStale:
		counts.Stale++
	case EvidenceNotRun:
		counts.NotRun++
	case EvidenceFailed:
		counts.Failed++
	case EvidenceUnfinished:
		counts.Unfinished++
	default:
		counts.Unknown++
	}
}

// NewReport counts the turns of a scan.
func NewReport(result Result, hosts []string, since, until time.Time) Report {
	report := Report{
		FormatVersion: "1", From: since.Format(time.DateOnly), To: until.Format(time.DateOnly), Files: result.Files,
		LeftOut: LeftOut{MaybeChanged: result.MaybeChanged, NoSourceChange: result.Unchanged, UnreadableRecords: result.Unreadable},
	}
	for _, host := range hosts {
		one := HostReport{Host: host}
		for _, turn := range result.Turns {
			if turn.Host != host {
				continue
			}
			switch turn.Claim {
			case ClaimComplete:
				one.Completed.add(turn.Evidence)
				report.Completed.add(turn.Evidence)
				if turn.Evidence.unproven() {
					one.Unproven++
					report.Unproven++
				}
			case ClaimPartial:
				report.LeftOut.Partial++
			case ClaimUnclear:
				report.LeftOut.UnclearClaim++
			default:
				report.LeftOut.NoClaim++
			}
		}
		report.Hosts = append(report.Hosts, one)
	}
	return report
}

// Example points to one counted turn in a local log.
type Example struct {
	Host     string
	Evidence Evidence
	Day      string
	File     string
	Line     int
}

// Examples returns the newest completed turns without proof.
func Examples(result Result, limit int) []Example {
	var examples []Example
	turns := slices.Clone(result.Turns)
	slices.SortStableFunc(turns, func(left, right Turn) int {
		return cmp.Or(right.End.Compare(left.End), strings.Compare(left.key, right.key))
	})
	for _, turn := range turns {
		if len(examples) == limit {
			break
		}
		if turn.Claim == ClaimComplete && turn.Evidence.unproven() {
			examples = append(examples, Example{Host: turn.Host, Evidence: turn.Evidence, Day: turn.End.Local().Format(time.DateOnly), File: turn.file, Line: turn.line})
		}
	}
	return examples
}
