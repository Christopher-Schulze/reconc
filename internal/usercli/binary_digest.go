package usercli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sync"

	"reconc.dev/reconc/internal/pathidentity"
)

// digestMemory keeps the digests of the last binaries of this process. One
// command inspects the running binary and the installed one several times, and
// each has tens of megabytes. An entry counts only for the same file with the
// same size, times and mode, and no program can set the change time back.
type digestMemory struct {
	mutex   sync.Mutex
	entries []knownDigest
}

type knownDigest struct {
	info   os.FileInfo
	digest string
}

const maxKnownDigests = 8

var binaryDigests digestMemory

// of returns the digest of an open file and how many bytes it read for it.
func (memory *digestMemory) of(file *os.File, info os.FileInfo) (digest string, read int64, err error) {
	if digest, known := memory.find(info); known {
		return digest, 0, nil
	}
	hash := sha256.New()
	read, err = io.CopyBuffer(hash, file, make([]byte, binaryCopyBufferBytes))
	if err != nil {
		return "", read, err
	}
	if read != info.Size() {
		return "", read, fmt.Errorf("hashed %d of %d bytes", read, info.Size())
	}
	digest = hex.EncodeToString(hash.Sum(nil))
	// The file may have changed while it was read. Then the caller rejects it,
	// and the state after it must not get this digest.
	if after, err := file.Stat(); err == nil && unchangedFile(info, after) {
		memory.keep(info, digest)
	}
	return digest, read, nil
}

func (memory *digestMemory) find(info os.FileInfo) (string, bool) {
	memory.mutex.Lock()
	defer memory.mutex.Unlock()
	for _, one := range memory.entries {
		if unchangedFile(one.info, info) {
			return one.digest, true
		}
	}
	return "", false
}

func (memory *digestMemory) keep(info os.FileInfo, digest string) {
	memory.mutex.Lock()
	defer memory.mutex.Unlock()
	if len(memory.entries) == maxKnownDigests {
		memory.entries = memory.entries[1:]
	}
	memory.entries = append(memory.entries[:len(memory.entries):len(memory.entries)], knownDigest{info: info, digest: digest})
}

func unchangedFile(before, after os.FileInfo) bool {
	old, known := pathidentity.ChangeTime(before)
	now, still := pathidentity.ChangeTime(after)
	return known && still && old == now && os.SameFile(before, after) && before.Size() == after.Size() &&
		before.ModTime().Equal(after.ModTime()) && before.Mode() == after.Mode()
}
