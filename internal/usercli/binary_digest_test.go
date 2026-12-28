package usercli

import (
	"os"
	"path/filepath"
	"testing"

	"reconc.dev/reconc/internal/pathidentity"
)

func TestBinaryDigestIsReadOnceAndNeverStale(t *testing.T) {
	path := filepath.Join(t.TempDir(), "binary")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var memory digestMemory
	digest := func() (string, int64) {
		t.Helper()
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			t.Fatal(err)
		}
		digest, read, err := memory.of(file, info)
		if err != nil {
			t.Fatal(err)
		}
		return digest, read
	}
	write("one")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, known := pathidentity.ChangeTime(info); !known {
		t.Skip("the system does not tell the change time")
	}
	first, read := digest()
	if again, bytes := digest(); read != 3 || bytes != 0 || again != first {
		t.Fatalf("read %d and %d bytes", read, bytes)
	}
	// The same size and an old modification time do not hide another content.
	write("two")
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if other, bytes := digest(); other == first || bytes != 3 {
		t.Fatal("the digest of the earlier content")
	}
	for range 2 * maxKnownDigests {
		write("many")
		digest()
	}
	if len(memory.entries) > maxKnownDigests {
		t.Fatal(len(memory.entries))
	}
}
