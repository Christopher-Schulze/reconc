package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSandboxHoldsItsLimits(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the study sandbox exists on macOS only")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, home := filepath.Join(base, "work"), filepath.Join(base, "home")
	for _, directory := range []string{work, home} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	shared := filepath.Join(home, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	box, err := newSandbox(work, home, nil, []string{shared})
	if err != nil {
		t.Fatal(err)
	}
	if err := box.prove(t.Context(), work, home); err != nil {
		t.Fatal(err)
	}
	for script, allowed := range map[string]bool{"cat " + quote(filepath.Join(shared, "file")): true, "echo x > " + quote(filepath.Join(shared, "file")): false} {
		result, err := execute(t.Context(), request{Dir: work, Env: []string{"PATH=/usr/bin:/bin"}, Argv: box.wrap("/bin/sh", "-c", script), Timeout: time.Minute})
		if err != nil || result.green() != allowed {
			t.Errorf("%s: allowed=%t, %v", script, result.green(), err)
		}
	}
	// The proof must notice a missing limit.
	for limit, open := range map[string]string{
		"(deny file-write*)": "", "(deny network*)": "", "(deny signal)": "", "(deny file-read-data": "(allow file-read-data",
	} {
		weak := sandbox{profile: strings.Replace(box.profile, limit, open, 1)}
		if weak.profile == box.profile || weak.prove(t.Context(), work, home) == nil {
			t.Errorf("the proof passes without %s", limit)
		}
	}
}
