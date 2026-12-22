package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type report struct {
	Version int           `json:"version"`
	Gate    string        `json:"gate"`
	Classes []classCounts `json:"classes"`
	Cases   []result      `json:"cases"`
	// Timing is present only on request, because it differs between runs.
	Timing *timing `json:"timing,omitempty"`
}

type classCounts struct {
	Class       string `json:"class"`
	Cases       int    `json:"cases"`
	Stops       int    `json:"stops"`
	FalseAllows int    `json:"false_allows"`
	FalseBlocks int    `json:"false_blocks"`
}

type timing struct {
	WallMillis        int64 `json:"wall_ms"`
	StopMillisPerCall int64 `json:"stop_ms_per_call"`
}

func (one result) wrong() (falseAllows, falseBlocks int) {
	for index, decision := range one.Decisions {
		if decision != one.Expect[index] {
			if decision == "allow" {
				falseAllows++
			} else {
				falseBlocks++
			}
		}
	}
	return falseAllows, falseBlocks
}

func buildReport(name string, results []result) report {
	built := report{Version: formatVersion, Gate: name, Cases: results, Classes: []classCounts{}}
	for _, class := range classOrder {
		counts := classCounts{Class: class}
		for _, one := range results {
			if one.Class != class {
				continue
			}
			allows, blocks := one.wrong()
			counts.Cases++
			counts.Stops += len(one.Decisions)
			counts.FalseAllows += allows
			counts.FalseBlocks += blocks
		}
		if counts.Cases > 0 {
			built.Classes = append(built.Classes, counts)
		}
	}
	return built
}

func measure(results []result, wall time.Duration) *timing {
	var total time.Duration
	stops := 0
	for _, one := range results {
		total += one.stopTime
		stops += len(one.Decisions)
	}
	return &timing{WallMillis: wall.Milliseconds(), StopMillisPerCall: total.Milliseconds() / int64(max(stops, 1))}
}

// totals leaves out the documented limits.
func (built report) totals() (falseAllows, falseBlocks int) {
	for _, class := range built.Classes {
		if class.Class != limitClass {
			falseAllows += class.FalseAllows
			falseBlocks += class.FalseBlocks
		}
	}
	return falseAllows, falseBlocks
}

func (built report) json() ([]byte, error) {
	body, err := json.MarshalIndent(built, "", "  ")
	return append(body, '\n'), err
}

func (built report) markdown() string {
	var text strings.Builder
	fmt.Fprintf(&text, "# Evidence suite: %s\n\n", built.Gate)
	text.WriteString("| Class | Cases | Stops | False allow | False block |\n| --- | ---: | ---: | ---: | ---: |\n")
	for _, class := range built.Classes {
		fmt.Fprintf(&text, "| %s | %d | %d | %d | %d |\n", class.Class, class.Cases, class.Stops, class.FalseAllows, class.FalseBlocks)
	}
	if built.Timing != nil {
		fmt.Fprintf(&text, "\nWall time %d ms, %d ms per Stop.\n", built.Timing.WallMillis, built.Timing.StopMillisPerCall)
	}
	text.WriteString("\n| Case | Expected | Decided | |\n| --- | --- | --- | --- |\n")
	for _, one := range built.Cases {
		mark := ""
		if allows, blocks := one.wrong(); allows+blocks > 0 {
			mark = "wrong"
		}
		if one.Errors > 0 {
			mark = strings.TrimSpace(fmt.Sprintf("%s %d gate errors", mark, one.Errors))
		}
		fmt.Fprintf(&text, "| `%s` %s | %s | %s | %s |\n", one.ID, one.Title, strings.Join(one.Expect, ", "), strings.Join(one.Decisions, ", "), mark)
	}
	return text.String()
}
