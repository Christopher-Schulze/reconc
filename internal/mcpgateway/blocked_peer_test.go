package mcpgateway

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

// blockingInput behaves like the process's own stdin: closing it does not
// interrupt a read that already waits for the peer.
type blockingInput struct{ release chan struct{} }

func (b blockingInput) Read([]byte) (int, error) { <-b.release; return 0, io.EOF }
func (blockingInput) Close() error               { return nil }

func TestStrictFrameReaderClosesWhileAReadWaitsForThePeer(t *testing.T) {
	input := blockingInput{release: make(chan struct{})}
	reader := newStrictFrameReader(input, nil)
	readDone := make(chan error, 1)
	go func() {
		_, err := reader.Read(make([]byte, 1))
		readDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	closed := make(chan error, 1)
	go func() { closed <- reader.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(input.release)
		t.Fatal("Close() waited for a read that only the peer can end")
	}
	close(input.release)
	if err := <-readDone; err == nil {
		t.Fatal("a read of a closed reader succeeded")
	}
}

// A downstream that answers the handshake and then never reads again must not
// hold a call beyond its deadline.
func TestDownstreamCallEndsWhenTheServerStopsReading(t *testing.T) {
	childInput, stdin := io.Pipe()
	stdout, childOutput := io.Pipe()
	defer childInput.Close()
	defer childOutput.Close()
	go func() {
		decoder := json.NewDecoder(childInput)
		for {
			var request struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if decoder.Decode(&request) != nil {
				return
			}
			switch {
			case request.Method == "initialize":
				_, _ = io.WriteString(childOutput, `{"jsonrpc":"2.0","id":`+string(request.ID)+
					`,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"stuck","version":"1"}}}`+"\n")
			case request.Method == "notifications/initialized":
				return
			case len(request.ID) != 0:
				_, _ = io.WriteString(childOutput, `{"jsonrpc":"2.0","id":`+string(request.ID)+
					`,"error":{"code":-32601,"message":"Method not found"}}`+"\n")
			}
		}
	}()
	downstream, err := newSDKDownstream(
		context.Background(), &ownedProcess{stdin: stdin, stdout: stdout}, "test", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := downstream.CallTool(ctx, "echo", json.RawMessage(`{}`), nil)
		finished <- err
	}()
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("a call without an answer succeeded")
		}
	case <-time.After(CancellationGrace + 5*time.Second):
		t.Fatal("CallTool() outlived its deadline")
	}
}
