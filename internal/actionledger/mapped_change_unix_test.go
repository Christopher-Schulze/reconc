//go:build !windows

package actionledger

import (
	"bytes"
	"context"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// A write through a shared memory mapping can leave the change time alone, so
// the gateway that follows another one compares what it knows itself.
func TestAMappedChangeEndsTheChainForAFollowingGateway(t *testing.T) {
	a := newLedgerStoreFixture(t)
	appendTerminalBenchmarkCall(t, a, 1)
	other, err := OpenStore(a.storage)
	if err != nil {
		t.Fatal(err)
	}
	b := *a
	b.store = other
	appendTerminalBenchmarkCall(t, &b, 2)
	appendTerminalBenchmarkCall(t, a, 3)
	appendTerminalBenchmarkCall(t, &b, 4)
	f, err := os.OpenFile(a.store.livePath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, _ := f.Stat()
	m, err := unix.Mmap(int(f.Fd()), 0, int(info.Size()), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Munmap(m)
	i := bytes.Index(m, []byte("release-operator"))
	copy(m[i:], "hostile-operator")
	accepted := b.record(EventRequestAccepted)
	bindBenchmarkCall(&b, &accepted, 5)
	if _, err := b.store.Append(context.Background(), accepted); err != nil {
		t.Fatal(err)
	}
	accepted = a.record(EventRequestAccepted)
	bindBenchmarkCall(a, &accepted, 6)
	if _, err := a.store.Append(context.Background(), accepted); err == nil {
		t.Error("gateway A continued a tampered chain")
	}
}
