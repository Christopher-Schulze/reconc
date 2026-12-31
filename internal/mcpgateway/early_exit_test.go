package mcpgateway

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// endedPipe gives what a program wrote and then the error of a pipe that was closed because
// the program ended.
type endedPipe struct {
	content io.Reader
	hold    <-chan struct{}
}

func (p endedPipe) Read(output []byte) (int, error) {
	n, err := p.content.Read(output)
	if errors.Is(err, io.EOF) {
		if p.hold != nil {
			<-p.hold
		}
		err = &os.PathError{Op: "read", Path: "|0", Err: os.ErrClosed}
	}
	return n, err
}

func (endedPipe) Close() error { return nil }

// A program that ends right after its output closes the pipe while the rest is read. What it
// wrote is still the reason.
func TestOutputOfAProgramThatEndedIsTheReason(t *testing.T) {
	ended := make(chan struct{})
	close(ended)
	for name, test := range map[string]struct{ output, want string }{
		"text":    {strings.Repeat("x", 100<<10), "is no MCP message"},
		"nothing": {"", "ended before it answered"},
	} {
		t.Run(name, func(t *testing.T) {
			hold := make(chan struct{})
			reader := newStrictFrameReader(endedPipe{content: strings.NewReader(test.output), hold: hold}, nil)
			go func() { _, _ = reader.Read(make([]byte, 1)) }()
			// The reader still works on the rest when the program has ended.
			go func() { time.Sleep(50 * time.Millisecond); close(hold) }()
			for reader.mu.TryLock() {
				failed := reader.failed
				reader.mu.Unlock()
				if failed != nil {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if got := startProblem(t.Context(), &ownedProcess{done: ended}, reader, io.ErrClosedPipe); !strings.Contains(got, test.want) {
				t.Errorf("%q, want %q", got, test.want)
			}
		})
	}
}
