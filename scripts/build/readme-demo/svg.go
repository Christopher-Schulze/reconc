package main

import (
	"encoding/xml"
	"fmt"
	"strings"
)

// fonts are the code fonts of the systems, as GitHub itself uses them.
const fonts = `ui-monospace,SFMono-Regular,"SF Mono",Menlo,Consolas,"Liberation Mono",monospace`

// cell is the width of one character. Every text states its length, so that the
// picture keeps its layout with each font.
func cell(size float64) float64 { return size * 0.6 }

// scene collects shapes and the key frames that move them. All animations have
// the length of the loop, so they never drift apart.
type scene struct {
	body, styles strings.Builder
	count        int
}

func newScene() *scene { return &scene{} }

// look is what an animation changes. It always states everything, because a
// browser fills a value that one key frame leaves out from elsewhere.
type look struct {
	hidden      bool
	right, down float64
	undrawn     float64 // the part of a line that is not drawn yet
}

func (l look) String() string {
	opacity := 1
	if l.hidden {
		opacity = 0
	}
	return fmt.Sprintf("opacity:%d;transform:translate(%.1fpx,%.1fpx);stroke-dashoffset:%.0f", opacity, l.right, l.down, l.undrawn)
}

// frame is a look that is reached from the one before within a time.
type frame struct {
	at, takes float64
	look      look
}

func (s *scene) group(shapes func()) {
	s.body.WriteString("<g>")
	shapes()
	s.body.WriteString("</g>\n")
}

// animate moves shapes through frames in the order of time.
func (s *scene) animate(frames []frame, shapes func()) {
	s.count++
	name := fmt.Sprintf("a%d", s.count)
	still := frames[0].look
	fmt.Fprintf(&s.styles, "@keyframes %s{0%%{%s}", name, frames[0].look)
	for index, next := range frames[1:] {
		if next.at < frames[index].at+frames[index].takes-1e-9 {
			panic(fmt.Sprintf("frame at %g starts before the one before it ends", next.at))
		}
		if next.at+next.takes <= stillAt {
			still = next.look
		}
		if next.at > 0 {
			fmt.Fprintf(&s.styles, "%s{%s;animation-timing-function:cubic-bezier(.4,0,.2,1)}", percent(next.at), frames[index].look)
		}
		fmt.Fprintf(&s.styles, "%s{%s}", percent(next.at+next.takes), next.look)
	}
	last := frames[len(frames)-1]
	fmt.Fprintf(&s.styles, "100%%{%s}}\n.%s{%s;animation-name:%s}\n", last.look, name, still, name)
	fmt.Fprintf(&s.body, `<g class="m %s">`, name)
	shapes()
	s.body.WriteString("</g>\n")
}

var (
	below = look{hidden: true, down: 8}
	above = look{hidden: true, down: -8}
)

// sentence shows shapes from one moment to another. It rises in and out.
func (s *scene) sentence(from, to float64, shapes func()) {
	frames := []frame{{0, 0, below}, {from, 0.3, look{}}}
	if from == 0 {
		frames = []frame{{0, 0, look{}}}
	}
	if to < length {
		frames = append(frames, frame{to - 0.2, 0.2, above})
	}
	s.animate(frames, shapes)
}

func percent(at float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", at/length*100), "0"), ".") + "%"
}

func (s *scene) text(x, y, size float64, color, text string) { s.write(x, y, size, color, text, "") }

func (s *scene) bold(x, y, size float64, color, text string) {
	s.write(x, y, size, color, text, ` font-weight="700"`)
}

func (s *scene) write(x, y, size float64, color, text, more string) {
	// Blanks at an end may be dropped by a renderer, so they are no text.
	trimmed := strings.TrimLeft(text, " ")
	x += float64(len(text)-len(trimmed)) * cell(size)
	text = strings.TrimRight(trimmed, " ")
	fmt.Fprintf(&s.body, `<text x="%.1f" y="%.1f" font-size="%g" fill="%s" textLength="%.1f" lengthAdjust="spacingAndGlyphs"%s>`, x, y, size, color, float64(len(text))*cell(size), more)
	// Writing to a strings.Builder cannot fail.
	_ = xml.EscapeText(&s.body, []byte(text))
	s.body.WriteString("</text>")
}

func (s *scene) card(x, wide float64, stroke string) {
	fill := surface
	if stroke != edge {
		fill = "none"
	}
	fmt.Fprintf(&s.body, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="10" fill="%s" stroke="%s" stroke-width="1.5"/>`, x, cardTop, wide, cardHeight, fill, stroke)
}

// document wraps the scene. It fades between two loops, never before the first,
// so that a renderer that takes one picture shows the scene. It stands still at the
// block for people who asked their system for less motion.
func (s *scene) document(description string) []byte {
	var out strings.Builder
	fmt.Fprintf(&out, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-labelledby="d">`+"\n", width, height, width, height)
	fmt.Fprintf(&out, "<desc id=\"d\">%s</desc>\n<style>\ntext{font-family:%s}\n.m{animation-duration:%gs;animation-iteration-count:infinite;animation-timing-function:linear}\n", description, fonts, length)
	fmt.Fprintf(&out, "@keyframes loop{0%%{opacity:1}%s{opacity:0}%s{opacity:1}100%%{opacity:1}}\n.loop{animation-name:loop;animation-delay:%gs}\n", percent(0.4), percent(0.8), length-0.4)
	out.WriteString(s.styles.String())
	fmt.Fprintf(&out, "@media (prefers-reduced-motion:reduce){.m{animation-play-state:paused;animation-delay:-%gs}}\n</style>\n", stillAt)
	fmt.Fprintf(&out, `<rect x=".75" y=".75" width="%g" height="%g" rx="14" fill="%s" stroke="%s" stroke-width="1.5"/>`+"\n<g class=\"m loop\">\n", width-1.5, height-1.5, ground, edge)
	out.WriteString(s.body.String())
	out.WriteString("</g>\n</svg>\n")
	return []byte(out.String())
}
