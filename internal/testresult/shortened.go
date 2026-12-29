package testresult

import (
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
)

// The runners print a value only down to some depth and up to some length. Two
// different values then have one text, which says nothing about equal failures.
var (
	// What Node, Jest, Vitest and Bun write in place of the rest of a value.
	leftOut = lazyregexp.New(`\.\.\. ?\d+ more\b|\(\d+ bytes truncated\)|\[(?:[\w$]+ )?\.\.\.\]|\{ ?(?:[\w$]+ )?\.\.\. ?\}|\[ ?Array\(\d+\) ?\]|\{ ?Object \(|` +
		`…\(\d+\)|…\s*[\]})]|[\[{(,]\s*…|(?m:^\s*[-+]?\s*…$)|Diff result is truncated`)
	// A name alone in brackets is a value below the last printed level.
	belowDepth = lazyregexp.New(`(?m)(?:^|[\s(\[{])\[([A-Z][\w$]*)(?:: null prototype)?\]\s*(?:[,)\]}]|$)`)
	// Bun prints an empty difference for values that look alike.
	emptyDifference = lazyregexp.New(`(?m)^\s*- Expected  - 0\n\s*\+ Received  \+ 0$`)
	// Testing Library ends a long document after a number of characters.
	documentCut = lazyregexp.New(`(?s)Ignored nodes: .*?\.\.\.\n\s*(?:\n|$)|Ignored nodes: .*?\.\.\.$`)
	// Jest lists at most three calls of a mock.
	callCount = lazyregexp.New(`(?m)^\s*(?:Received n|N)umber of (?:calls|returns): (\d+)$`)
	listedOne = lazyregexp.New(`(?m)^\s*(?:->)?\s*\d+(?:: |$)`)
	// An assertion of Node repeats its values below the message, always shortened.
	// The message is complete if Node wrote it, or if it holds the difference.
	nodeValues = lazyregexp.New(`(?ms)^\s*generatedMessage: (true|false),$.*?^\s*operator: '([^']*)'`)
	nodeCut    = lazyregexp.New(`(?m)^.*\.\.\.\}?$`)
	nodeString = lazyregexp.New("\\.\\.\\.['\"`]")
	nodePhrase = lazyregexp.New(`(?:strictly|loosely) deep-equal|reference-equal`)
)

const nodeDifference = "+ actual - expected"

// shortened reports whether a part of a value is missing in the text of a
// failure. The first line can be short if the whole difference follows.
func shortened(text string) bool {
	message, rest, _ := strings.Cut(text, "\n")
	difference := strings.Contains(rest, "- Expected") || strings.Contains(rest, "Expected:") || strings.Contains(rest, nodeDifference)
	if message == "error" {
		// Bun does not show a thrown value that is no error.
		return true
	}
	if !difference && (strings.Contains(message, "…") || valueMissing(message)) {
		return true
	}
	generated := nodePhrase.MatchString(message)
	rest = nodeValues.ReplaceAllStringFunc(rest, func(values string) string {
		match := nodeValues.FindStringSubmatch(values)
		complete := match[1] == "true" || strings.Contains(rest, nodeDifference)
		switch match[2] {
		case "ifError", "doesNotThrow", "doesNotReject", "fail":
			// These say only what the error says.
			complete = false
		}
		generated = generated || match[1] == "true"
		if complete {
			return ""
		}
		return nodeString.ReplaceAllString(values, "[...]")
	})
	if generated {
		for _, line := range nodeCut.FindAllString(rest, -1) {
			// Equal lines around a difference are left out on both sides.
			equal := strings.TrimSpace(line) == "..." && strings.Contains(rest, "... Skipped lines")
			if !equal && !strings.Contains(line, "lines matching cause stack trace") {
				return true
			}
		}
	}
	return valueMissing(rest) || emptyDifference.MatchString(rest) || documentCut.MatchString(rest) || callsMissing(rest)
}

func valueMissing(text string) bool {
	if leftOut.MatchString(text) {
		return true
	}
	for _, match := range belowDepth.FindAllStringSubmatch(text, -1) {
		switch match[1] {
		case "Circular", "NaN", "Infinity":
		default:
			return true
		}
	}
	return false
}

func callsMissing(text string) bool {
	match := callCount.FindStringSubmatch(text)
	if match == nil {
		return false
	}
	count, err := strconv.Atoi(match[1])
	listed := len(listedOne.FindAllString(text, -1))
	return err != nil || listed > 0 && listed < count
}
