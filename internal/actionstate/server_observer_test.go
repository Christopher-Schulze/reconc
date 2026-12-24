package actionstate

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestServerObserverReusesOnlyASettledUnchangedExecutable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server")
	if err := os.WriteFile(path, []byte("first"), 0o755); err != nil {
		t.Fatal(err)
	}
	observer := &ServerObserver{}
	digest := func() string {
		t.Helper()
		got, err := observer.executableDigest(path)
		if err != nil {
			t.Fatal(err)
		}
		want, err := observeExecutable(path)
		if err != nil || got != want {
			t.Fatalf("observed digest = %s, %v; the file has %s", got, err, want)
		}
		return got
	}
	first := digest()
	if digest(); observer.settled {
		t.Fatal("a digest settled before a later write is certain to carry another change time")
	}
	observer.hashedAt = observer.hashedAt.Add(-executableSettleTime - time.Second)
	if digest(); !observer.settled {
		t.Fatal("an unchanged executable did not settle")
	}

	// A mapped write can leave the change time alone, so a settled digest is
	// computed again after a while.
	observer.digest, observer.checkedAt = "outdated", observer.checkedAt.Add(-executableRecheckTime)
	digest()
	observer.hashedAt = observer.hashedAt.Add(-executableSettleTime - time.Second)
	digest()

	// A write that restores size and modification time still changes the
	// change time.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("other"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if digest() == first || observer.settled {
		t.Fatal("a changed executable kept its settled digest")
	}

	observer.hashedAt = observer.hashedAt.Add(-executableSettleTime - time.Second)
	digest()
	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte("third"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	digest()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := observer.executableDigest(path); err == nil {
		t.Fatal("a removed executable kept its digest")
	}
}
