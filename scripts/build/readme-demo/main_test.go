package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

const repositoryRoot = "../../.."

// The animation of the README says what the program says today.
func TestTheAnimationShowsARealRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the demo runs a batch file on Windows")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("without Git the demo names no changed file")
	}
	program := filepath.Join(t.TempDir(), "reconc")
	build := exec.Command("go", "build", "-trimpath", "-o", program, "./cmd/reconc")
	build.Dir = repositoryRoot
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	demo := exec.Command(program, "demo")
	demo.Env = append(os.Environ(), "NO_COLOR=1")
	output, err := demo.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := run(bytes.NewReader(output), repositoryRoot, true); err != nil {
		t.Fatal(err)
	}
	if _, err := draw(strings.Replace(string(output), "Blocked. Not done yet:", "Fine.", 1)); err == nil || !strings.Contains(err.Error(), "Blocked. Not done yet:") {
		t.Fatalf("a sentence the demo does not print was drawn: %v", err)
	}
}

func TestTheAnimationIsCompleteAndSelfContained(t *testing.T) {
	image, err := os.ReadFile(filepath.Join(repositoryRoot, filepath.FromSlash(assetPath)))
	if err != nil {
		t.Fatal(err)
	}
	decoder := xml.NewDecoder(bytes.NewReader(image))
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("no valid XML: %v", err)
		}
		element, isElement := token.(xml.StartElement)
		if !isElement {
			continue
		}
		if name := element.Name.Local; name == "script" || name == "image" || name == "foreignObject" {
			t.Errorf("GitHub shows no <%s>", name)
		}
	}
	text := string(image)
	if strings.Count(text, "http") != 1 || strings.Contains(text, "@import") {
		t.Error("the animation loads something")
	}
	if !strings.Contains(text, "prefers-reduced-motion") || !strings.Contains(text, "<desc ") {
		t.Error("the animation has no still picture or no description")
	}
	if !strings.Contains(text, "@keyframes loop{0%{opacity:1}") || !strings.Contains(text, ".loop{animation-name:loop;animation-delay:24.6s}") {
		t.Error("the first picture is not visible")
	}
	animations := regexp.MustCompile(`@keyframes [^\n]+`).FindAllString(text, -1)
	if len(animations) < 20 {
		t.Fatalf("only %d animations", len(animations))
	}
	for _, animation := range animations {
		last := -1.0
		for _, match := range regexp.MustCompile(`([0-9.]+)%\{`).FindAllStringSubmatch(animation, -1) {
			at, err := strconv.ParseFloat(match[1], 64)
			if err != nil || at < last || at > 100 {
				t.Fatalf("key frames out of order: %s", animation)
			}
			last = at
		}
		if last != 100 {
			t.Fatalf("an animation does not end with the loop: %s", animation)
		}
	}
}
