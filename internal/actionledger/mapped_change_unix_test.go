//go:build !windows

package actionledger

import (
	"bytes"
	"context"
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"reconc.dev/reconc/internal/action"
)

// A write through a shared memory mapping can leave the change time alone, as on
// macOS. The gateway that wrote last then goes on, and the one that follows it
// compares what it knows itself. Where the change time moves, as on Linux, the
// first gateway refuses already.
func TestAMappedChangeEndsTheChainForAFollowingGateway(t *testing.T) {
	t.Run("as the system reports it", func(t *testing.T) { testMappedChange(t, false) })
	t.Run("with a moved change time", func(t *testing.T) { testMappedChange(t, true) })
}

func testMappedChange(t *testing.T, moved bool) {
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
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	m, err := unix.Mmap(int(f.Fd()), 0, int(info.Size()), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Munmap(m)
	i := bytes.Index(m, []byte("release-operator"))
	copy(m[i:], "hostile-operator")
	if moved {
		if err := os.Chtimes(a.store.livePath, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	accepted := b.record(EventRequestAccepted)
	bindBenchmarkCall(&b, &accepted, 5)
	if _, err := b.store.Append(context.Background(), accepted); err == nil && moved || err != nil && ErrorCode(err) != action.ReasonLedgerCorrupt {
		t.Fatalf("the gateway that wrote last: %v", err)
	}
	accepted = a.record(EventRequestAccepted)
	bindBenchmarkCall(a, &accepted, 6)
	if _, err := a.store.Append(context.Background(), accepted); ErrorCode(err) != action.ReasonLedgerCorrupt {
		t.Errorf("the following gateway continued a tampered chain: %v", err)
	}
}
