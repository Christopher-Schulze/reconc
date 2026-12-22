package agentsession

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// referenceTreeGeneration states the persisted tree identity format on its
// own: length-prefixed relative paths and metadata in walk order.
func referenceTreeGeneration(t *testing.T, root string) string {
	t.Helper()
	hasher := sha256.New()
	write := func(value string) {
		var length [8]byte
		binary.LittleEndian.PutUint64(length[:], uint64(len(value)))
		hasher.Write(length[:])
		hasher.Write([]byte(value))
	}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		platform, ok := platformFileGeneration(path, info)
		if !ok {
			return fmt.Errorf("no platform generation for %s", path)
		}
		metadata := fmt.Sprintf("mode=%s;size=%d;mtime=%d;platform=%s", info.Mode(), info.Size(), info.ModTime().UnixNano(), platform)
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			metadata += ";target=" + hashBytes([]byte(target))
		}
		write(filepath.ToSlash(relative))
		write(metadata)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return "dir-generation:" + hex.EncodeToString(hasher.Sum(nil))
}

func TestStopTreeGenerationKeepsItsPersistedFormat(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a/one.go", "a/b/two.go", "a.go", "z/three.go", "space name/x"} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("a.go", filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	want := referenceTreeGeneration(t, root)
	if got, ok := stopDirectoryGeneration(root); !ok || got != want {
		t.Fatalf("tree generation = %s ok=%t, want %s", got, ok, want)
	}
	if _, got, ok := stopDirectoryIdentityAndGeneration(root, nil); !ok || got != want {
		t.Fatalf("combined tree generation = %s ok=%t, want %s", got, ok, want)
	}
}

func TestStoredEvidenceSegmentDigestCoversTheStoredBytes(t *testing.T) {
	for _, command := range []string{"go test ./...", "a && b <in >out", "line\u2028separator", `quote " and \ slash`, "invalid \xff byte"} {
		segment := evidenceSegment{
			FormatVersion: evidenceSegmentFormatVersion, RepoRoot: "/repo", SessionID: "s", Index: 1,
			ReadPaths: []string{"a.go"}, WritePaths: []string{}, Commands: []string{command}, Claims: []string{},
			CommandResults: []CommandResult{},
		}
		var err error
		if segment.Digest, err = evidenceSegmentDigest(segment); err != nil {
			t.Fatal(err)
		}
		body, err := marshalWithoutHTMLEscape(segment)
		if err != nil {
			t.Fatal(err)
		}
		if !storedEvidenceSegmentDigestHolds(body, segment.Digest) {
			t.Errorf("%q: the stored bytes do not verify", command)
		}
		if _, err := decodeEvidenceSegment("/repo", "s", 1, body); err != nil {
			t.Errorf("%q: %v", command, err)
		}
		spaced := []byte(strings.Replace(string(body), `"read_paths":`, `"read_paths": `, 1))
		if storedEvidenceSegmentDigestHolds(spaced, segment.Digest) {
			t.Errorf("%q: other bytes verified directly", command)
		}
		if _, err := decodeEvidenceSegment("/repo", "s", 1, spaced); err != nil {
			t.Errorf("%q: equal content in another encoding was rejected: %v", command, err)
		}
		tampered := []byte(strings.Replace(string(body), `"a.go"`, `"b.go"`, 1))
		if _, err := decodeEvidenceSegment("/repo", "s", 1, tampered); err == nil {
			t.Errorf("%q: changed evidence was accepted", command)
		}
	}
}
