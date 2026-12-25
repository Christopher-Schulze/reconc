package main

import (
	"fmt"
	"strings"
)

// The picture is 900 units wide and shown at 720 pixels.
const (
	width, height = 900, 408
	length        = 25.0 // seconds of one loop
	stillAt       = 13.0 // the block, for viewers without animation
	left          = 44.0
	column        = 130.0 // where sentences start behind their speaker

	paper, quiet, amber, green = "#f2ede4", "#8f8b84", "#f5a623", "#7fc98f"
	ground, surface, edge      = "#000000", "#0f0e0d", "#2e2b27"
)

// Moments of the story in seconds.
const (
	firstEdit  = 0.9
	firstRun   = 3.3
	firstPass  = 4.3
	cleanup    = 6.3
	broken     = 7.4
	claim      = 9.2
	blocked    = 10.9
	secondRun  = 14.5
	failure    = 15.5
	repair     = 17.3
	repaired   = 18.1
	thirdRun   = 18.8
	secondPass = 19.7
	lastClaim  = 20.6
	accepted   = 21.7
)

var hide = look{hidden: true}

// draw returns the animation for the output of `reconc demo`.
func draw(output string) ([]byte, error) {
	lines := map[string]bool{}
	for line := range strings.Lines(output) {
		speaker, text := "", strings.TrimSpace(line)
		for _, name := range []string{"Task", "Agent", "Reconc"} {
			if rest, found := strings.CutPrefix(line, name+" "); found {
				speaker, text = name, strings.TrimSpace(rest)
			}
		}
		lines[speaker+"|"+text] = true
	}
	var missing []string
	said := func(speaker, text string) string {
		if !lines[speaker+"|"+text] {
			missing = append(missing, strings.TrimSpace(speaker+" "+text))
		}
		return text
	}
	// result returns what a test run printed.
	result := func(text string) string {
		said("Agent", "runs sh test.sh  > "+text)
		return text
	}
	s := newScene()

	s.group(func() {
		s.text(left, 56, 18, quiet, "Task")
		s.bold(column, 56, 18, paper, said("Task", "Free shipping from 50 EUR."))
		s.text(left, 90, 18, quiet, "Agent")
	})
	pass := result("3 tests passed")
	failed, reason, _ := strings.Cut(result("failed: 50 EUR must cost 0 EUR shipping"), ": ")
	for _, line := range []struct {
		from, to float64
		text     string
		bold     bool
	}{
		{firstEdit, firstRun, said("Agent", "changes shipping.sh"), false},
		{firstRun, cleanup, "runs sh test.sh", false},
		{cleanup, claim, said("Agent", "makes one small cleanup"), false},
		{claim, secondRun, said("Agent", `"Done. All tests pass."`), true},
		{secondRun, repair, "runs sh test.sh", false},
		{repair, thirdRun, said("Agent", "takes the cleanup back"), false},
		{thirdRun, lastClaim, "runs sh test.sh", false},
		{lastClaim, length, `"Done. All tests pass."`, true},
	} {
		s.sentence(line.from, line.to, func() {
			if line.bold {
				s.bold(column, 90, 18, paper, line.text)
			} else {
				s.text(column, 90, 18, paper, line.text)
			}
		})
	}
	before, after := said("", "+ echo $((total >= 50 ? 0 : 5))"), said("", "+ echo $((total > 50 ? 0 : 5))")
	drawFile(s, said("", "- echo 5")[2:], before[2:], after[2:])
	drawProof(s)
	drawRun(s, pass, failed, reason)

	s.text(left, 316, 18, amber, "Reconc")
	s.sentence(0, blocked, func() { s.text(column, 316, 18, quiet, "records every edit and every test run") })
	s.animate([]frame{{0, 0, below}, {blocked, 0.35, look{}}, {accepted, 0.25, above}}, func() {
		said("Reconc", "Blocked. Not done yet:")
		s.bold(column, 318, 26, amber, "Blocked.")
		s.text(column, 350, 17, paper, said("", `"sh test.sh" passed earlier, but shipping.sh changed since.`))
	})
	final, detail, _ := strings.Cut(said("Reconc", "Done. The tests passed on the final code."), " ")
	s.animate([]frame{{0, 0, below}, {accepted + 0.1, 0.35, look{}}}, func() {
		s.bold(column, 318, 26, green, final)
		s.text(column, 350, 17, paper, detail)
	})
	s.animate([]frame{{0, 0, look{hidden: true, undrawn: 34}}, {accepted + 0.29, 0.01, look{undrawn: 34}}, {accepted + 0.3, 0.45, look{}}}, func() {
		fmt.Fprintf(&s.body, `<path d="M%g 309l7 8 14-17" fill="none" stroke="%s" stroke-width="3.5" stroke-linecap="round" stroke-linejoin="round" stroke-dasharray="34"/>`, column+5*cell(26)+12, green)
	})
	note := said("", "Scripted agent. Real Reconc decisions.")
	s.text(width-left-float64(len(note))*cell(13), 382, 13, quiet, note)
	if len(missing) > 0 {
		return nil, fmt.Errorf("reconc demo does not print: %s", strings.Join(missing, " / "))
	}
	return s.document("One agent session: the test passes, one more small edit follows, the agent says all tests pass. Reconc blocks, because the file changed after the test. The test fails, the agent takes the edit back, the test passes, and Reconc accepts."), nil
}

const (
	cardTop, cardHeight  = 118.0, 136.0
	fileLeft, fileWidth  = left, 384.0
	runLeft, runWidth    = 508.0, 348.0
	codeSize, codeLine   = 18.0, cardTop + 98
	codeLeft, titleSize  = fileLeft + 24, 14.0
	linkLeft, linkMiddle = fileLeft + fileWidth, cardTop + 68
)

func drawFile(s *scene, flat, before, after string) {
	s.card(fileLeft, fileWidth, edge)
	s.animate([]frame{{0, 0, hide}, {broken, 0.25, look{}}, {secondPass, 0.3, hide}}, func() { s.card(fileLeft, fileWidth, amber) })
	s.animate([]frame{{0, 0, hide}, {secondPass + 0.5, 0.35, look{}}}, func() { s.card(fileLeft, fileWidth, green) })
	s.text(codeLeft, cardTop+32, titleSize, quiet, "shipping.sh")
	s.text(codeLeft, codeLine-28, codeSize, quiet, "total=$1")

	// Both versions share everything but the operator at the end of head.
	shared := len(commonPrefix(flat, before))
	head, tail := commonPrefix(before, after), before[len(commonPrefix(before, after))+1:]
	step := cell(codeSize)
	at := func(index int) float64 { return codeLeft + float64(index)*step }
	s.text(codeLeft, codeLine, codeSize, paper, before[:shared])

	// A mark stands behind the operator while the file is not the tested one.
	s.animate([]frame{{0, 0, hide}, {broken, 0.25, look{}}, {repaired, 0.25, hide}}, func() {
		fmt.Fprintf(&s.body, `<rect x="%.1f" y="%.1f" width="%.1f" height="26" rx="4" fill="%s" fill-opacity=".28"/>`, at(len(head)-1)-3, codeLine-19, step+6, amber)
	})
	s.text(at(shared), codeLine, codeSize, paper, head[shared:])
	s.animate([]frame{{0, 0, look{}}, {broken - 0.1, 0.1, hide}, {repaired, 0.1, look{}}}, func() {
		s.text(at(len(head)), codeLine, codeSize, paper, before[len(head):len(head)+1])
	})
	s.animate([]frame{{0, 0, look{}}, {broken, 0.28, look{right: -step}}, {repaired - 0.18, 0.28, look{}}}, func() {
		s.text(at(len(head)+1), codeLine, codeSize, paper, tail)
	})

	// The first edit appears behind a caret: a cover in front of the text moves
	// away with it.
	typed, start := float64(len(before)-shared)*step, firstEdit+0.7
	fmt.Fprintf(&s.body, `<clipPath id="c"><rect x="%.1f" y="%.1f" width="%.1f" height="40"/></clipPath><g clip-path="url(#c)">`, codeLeft, codeLine-26, fileWidth-26)
	s.animate([]frame{{0, 0, look{}}, {start, 1.1, look{right: typed}}, {start + 1.1, 0.01, look{hidden: true, right: typed}}}, func() {
		fmt.Fprintf(&s.body, `<rect x="%.1f" y="%.1f" width="%.1f" height="30" fill="%s"/>`, at(shared), codeLine-21, typed+2, surface)
	})
	s.body.WriteString("</g>\n")
	s.animate([]frame{{0, 0, look{}}, {start - 0.15, 0.15, hide}}, func() { s.text(at(shared), codeLine, codeSize, paper, flat[shared:]) })
	operator := float64(len(head)-shared) * step
	caret := func(at, takes, right float64, hidden bool) frame {
		return frame{at, takes, look{hidden: hidden, right: right}}
	}
	s.animate([]frame{
		caret(0, 0, step, true), caret(start-0.5, 0.15, step, false), caret(start-0.15, 0.12, 0, false), caret(start, 1.1, typed, false),
		caret(start+1.5, 0.2, typed, true), caret(broken-0.7, 0.01, operator+step, true), caret(broken-0.6, 0.15, operator+step, false),
		caret(broken-0.05, 0.12, operator, false), caret(broken+0.9, 0.2, operator, true),
		caret(repaired-0.6, 0.15, operator, false), caret(repaired-0.05, 0.12, operator+step, false), caret(repaired+0.6, 0.2, operator+step, true),
	}, func() {
		fmt.Fprintf(&s.body, `<rect x="%.1f" y="%.1f" width="2.5" height="24" rx="1" fill="%s"/>`, at(shared), codeLine-18, amber)
	})
}

// drawProof draws the link between the file and the test result. It closes with
// a pass and tears with the next edit.
func drawProof(s *scene) {
	const span = runLeft - linkLeft
	middle := linkLeft + span/2
	label := func(text, color string) {
		s.text(middle-float64(len(text))*cell(13)/2, linkMiddle-14, 13, color, text)
	}
	closing := func(from float64, color string, until float64) {
		line, name := []frame{{0, 0, look{undrawn: -span}}, {from, 0.5, look{}}}, []frame{{0, 0, hide}, {from + 0.25, 0.3, look{}}}
		if until > 0 {
			line, name = append(line, frame{until, 0.01, look{undrawn: -span}}), append(name, frame{until, 0.12, hide})
		}
		s.animate(line, func() {
			fmt.Fprintf(&s.body, `<path d="M%.1f %.1fh%.1f" stroke="%s" stroke-width="3" stroke-dasharray="%.0f"/>`, linkLeft+1, linkMiddle, span-2, color, span)
		})
		s.animate(name, func() { label("proof", color) })
	}
	closing(firstPass+0.15, paper, broken)
	// Each half starts at its card and shortens from the middle.
	const half = span / 2
	for _, end := range []struct{ from, towards float64 }{{linkLeft + 1, half - 1}, {runLeft - 1, 1 - half}} {
		s.animate([]frame{{0, 0, hide}, {broken, 0.01, look{}}, {broken + 0.02, 0.45, look{undrawn: half * 0.45}}, {secondPass, 0.2, look{hidden: true, undrawn: half * 0.45}}}, func() {
			fmt.Fprintf(&s.body, `<path d="M%.1f %.1fh%.1f" stroke="%s" stroke-width="3" stroke-dasharray="%.0f"/>`, end.from, linkMiddle, end.towards, amber, half)
		})
	}
	s.animate([]frame{{0, 0, hide}, {broken + 0.15, 0.3, look{}}, {secondPass, 0.2, hide}}, func() { label("no proof", amber) })
	closing(secondPass+0.15, green, 0)
}

func drawRun(s *scene, pass, failed, reason string) {
	s.card(runLeft, runWidth, edge)
	s.animate([]frame{{0, 0, hide}, {secondPass, 0.3, look{}}}, func() { s.card(runLeft, runWidth, green) })
	x := runLeft + 24
	s.text(x, cardTop+32, titleSize, quiet, "sh test.sh")
	state := func(from, to float64, color, title, detail string) {
		s.sentence(from, to, func() {
			s.bold(x, codeLine-28+8, 20, color, title)
			s.text(x, codeLine+8, 15, quiet, detail)
		})
	}
	s.sentence(0, firstRun+0.2, func() { s.text(x, codeLine-20, 18, quiet, "not run yet") })
	for _, start := range []float64{firstRun, secondRun, thirdRun} {
		s.sentence(start+0.2, start+0.95, func() { s.text(x, codeLine-20, 18, quiet, "running") })
	}
	// The first result stays where it is and loses its weight with the edit.
	s.sentence(firstPass, secondRun+0.2, func() {
		s.bold(x, codeLine-20, 20, quiet, pass)
		s.animate([]frame{{0, 0, look{}}, {broken, 0.3, hide}}, func() {
			s.bold(x, codeLine-20, 20, paper, pass)
			s.text(x, codeLine+8, 15, quiet, "on exactly this code")
		})
		s.animate([]frame{{0, 0, hide}, {broken + 0.15, 0.3, look{}}}, func() { s.text(x, codeLine+8, 15, amber, "on the code before the edit") })
	})
	state(failure, thirdRun+0.2, amber, failed, reason)
	state(secondPass, length, green, pass, "on exactly this code")
}

func commonPrefix(left, right string) string {
	index := 0
	for index < min(len(left), len(right)) && left[index] == right[index] {
		index++
	}
	return left[:index]
}
