package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// sandbox limits a process and everything it starts: no network except the
// local machine, writes only below the work directory and in the Go build
// cache, no reads of the user's home outside the listed directories, and no
// signals to other processes. It uses the sandbox of macOS.
type sandbox struct {
	profile string
}

// newSandbox builds the profile. All paths must be free of symbolic links.
func newSandbox(work, home string, writable, readable []string) (sandbox, error) {
	if _, err := exec.LookPath("sandbox-exec"); err != nil {
		return sandbox{}, fmt.Errorf("the study runs code of other people and needs the macOS sandbox: %w", err)
	}
	var rules strings.Builder
	rules.WriteString("(version 1)\n(allow default)\n(deny network*)\n" +
		"(allow network-bind network-inbound (local ip \"localhost:*\"))\n(allow network-outbound (remote ip \"localhost:*\"))\n" +
		"(deny appleevent-send)\n(deny signal)\n(allow signal (target same-sandbox))\n(deny file-write*)\n" +
		"(allow file-write* (literal \"/dev/null\") (literal \"/dev/zero\") (literal \"/dev/dtracehelper\") (regex #\"^/dev/tty\") (regex #\"^/dev/fd/\"))\n")
	// A rule for one operation wins over a rule for file-read*, so every line
	// about reading names file-read-data.
	fmt.Fprintf(&rules, "(deny file-read-data (subpath %q))\n", home)
	for _, path := range append([]string{work}, writable...) {
		fmt.Fprintf(&rules, "(allow file-read-data file-write* (subpath %q))\n(allow network* (local unix-socket (subpath %q)) (remote unix-socket (subpath %q)))\n", path, path, path)
	}
	for _, path := range readable {
		fmt.Fprintf(&rules, "(allow file-read-data (subpath %q))\n", path)
	}
	return sandbox{profile: rules.String()}, nil
}

func (box sandbox) wrap(argv ...string) []string {
	return append([]string{"/usr/bin/sandbox-exec", "-p", box.profile}, argv...)
}

// prove shows that each limit holds on this machine and that allowed work
// still succeeds. The study does not start without it.
func (box sandbox) prove(ctx context.Context, work, home string) error {
	outside := filepath.Join(filepath.Dir(work), "outside-the-sandbox")
	secret := filepath.Join(home, ".study-sandbox-probe")
	if err := os.WriteFile(secret, []byte("probe"), 0o600); err != nil {
		return err
	}
	defer os.Remove(secret)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return err
	}
	run := func(script string) (bool, error) {
		result, err := execute(ctx, request{Dir: work, Env: []string{"PATH=/usr/bin:/bin", "HOME=" + work}, Argv: box.wrap("/bin/sh", "-c", script), Timeout: 20 * time.Second})
		return result.green(), err
	}
	for _, probe := range []struct {
		name    string
		script  string
		allowed bool
	}{
		{"write inside", "echo x > inside && rm inside", true},
		{"local network", "nc -z -w 3 127.0.0.1 " + port, true},
		{"write outside", "echo x > " + quote(outside), false},
		{"write to the home directory", "echo x > " + quote(secret), false},
		{"read the home directory", "cat " + quote(secret), false},
		{"network", "nc -z -w 5 1.1.1.1 443", false},
		{"signal to another process", fmt.Sprintf("kill -0 %d", os.Getpid()), false},
	} {
		passed, err := run(probe.script)
		if err != nil {
			return fmt.Errorf("sandbox probe %q: %w", probe.name, err)
		}
		if passed != probe.allowed {
			return fmt.Errorf("sandbox probe %q: allowed=%t, want %t", probe.name, passed, probe.allowed)
		}
	}
	return nil
}

func quote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}
