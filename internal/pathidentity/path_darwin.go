//go:build darwin

package pathidentity

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

func resolveExistingOS(path string) (string, error) {
	resolved, _, err := resolveExistingOSWithParent(path)
	return resolved, err
}

// resolveExistingOSWithParent also reports whether the identity is the
// descriptor path. Only then is its directory the canonical identity of the
// parent; an evaluated fallback keeps the caller's spelling.
func resolveExistingOSWithParent(path string) (resolved string, parentProven bool, err error) {
	if isDescriptorPath(path) {
		return path, true, nil
	}
	evaluated, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false, err
	}
	// Opening a FIFO, socket or device for its descriptor path can block or
	// have side effects; only directories and regular files are opened.
	info, err := os.Stat(evaluated)
	if err != nil {
		return "", false, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return filepath.Clean(evaluated), false, nil
	}
	buffer, err := descriptorPathBuffer(evaluated, 0)
	if err != nil {
		return "", false, err
	}
	descriptorPath, descriptorOK := darwinDescriptorPath(evaluated, buffer, nil)
	if descriptorOK {
		return descriptorPath, true, nil
	}
	return filepath.Clean(evaluated), false, nil
}

// isDescriptorPath reports whether path is a directory or regular file whose
// descriptor path has exactly this spelling. A descriptor path names no
// symlink, so evaluating every component would return path unchanged.
func isDescriptorPath(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
		return false
	}
	buffer, err := descriptorPathBuffer(path, unix.O_NOFOLLOW)
	if err != nil {
		return false
	}
	length := bytes.IndexByte(buffer, 0)
	return length > 0 && string(buffer[:length]) == path
}

// composesExistingIdentity reports that a non-symlink name inside a resolved
// directory derives its identity from that directory, with the name's stored
// spelling exactly as resolveExistingOS canonicalizes it.
const composesExistingIdentity = true

const (
	maxListedDirectoryEntries = 1024
	maxListedNames            = 1 << 16
	// Reading one directory entry costs about an eighth of asking the kernel
	// for one name, and APFS and HFS+ report at least 32 bytes per entry as the
	// size of a directory.
	directoryBytesPerLookup = 8 * 32
)

// storedSpellings caches the names each resolved directory stores, bound to
// the directory metadata observed before listing it. A name stored exactly as
// requested is already its canonical spelling, so only other spellings open
// the object for its descriptor path. Any entry change alters the directory's
// modification time, which forces a fresh listing.
type storedSpellings struct {
	directories map[string]directoryListing
	names       int
	// lookups counts the names asked of each directory that is not listed yet.
	lookups map[string]int64
}

type directoryListing struct {
	info os.FileInfo
	// names maps each stored name to its entry type.
	names map[string]fs.FileMode
}

func (s *storedSpellings) compose(parentIdentity string, parentInfo os.FileInfo, name string, info os.FileInfo) (string, bool) {
	evaluated := filepath.Join(parentIdentity, name)
	if !info.IsDir() && !info.Mode().IsRegular() {
		return evaluated, true
	}
	if s.stores(parentIdentity, parentInfo, name) {
		return evaluated, true
	}
	buffer, err := descriptorPathBuffer(evaluated, unix.O_NOFOLLOW)
	if err != nil {
		return "", false
	}
	return selectDarwinIdentity(evaluated, buffer, nil), true
}

// stores reports whether directory, observed with info just before this call,
// stores name with exactly this spelling. A symlinked parent's metadata does
// not describe its target's entries, so it never answers from a listing.
func (s *storedSpellings) stores(directory string, info os.FileInfo, name string) bool {
	_, stored := s.listedType(directory, info, name)
	return stored
}

// listedType reports the type of the entry stored exactly as name in
// directory, observed with info just before this call.
func (s *storedSpellings) listedType(directory string, info os.FileInfo, name string) (fs.FileMode, bool) {
	if info == nil || !info.IsDir() {
		return 0, false
	}
	listing, ok := s.directories[directory]
	if !ok && !s.worthListing(directory, info) {
		return 0, false
	}
	if !ok || !sameProspectiveAncestor(listing.info, info) {
		listing = directoryListing{info: info, names: readDirectoryNames(directory)}
		if s.directories == nil || s.names+len(listing.names) > maxListedNames {
			s.directories = make(map[string]directoryListing)
			s.names = 0
		}
		s.directories[directory] = listing
		s.names += len(listing.names)
	}
	mode, stored := listing.names[name]
	return mode, stored
}

// worthListing reports whether directory was asked for so many names that
// reading all its entries costs less than asking for each name. A few recorded
// files in a large directory then never read it. A file system that reports no
// directory size gets the listing at once.
func (s *storedSpellings) worthListing(directory string, info os.FileInfo) bool {
	if s.lookups == nil {
		s.lookups = make(map[string]int64)
	}
	s.lookups[directory]++
	return s.lookups[directory]*directoryBytesPerLookup >= info.Size()
}

// readDirectoryNames lists at most maxListedDirectoryEntries names; a larger
// or unreadable directory yields no names, so its entries take the
// descriptor path instead.
func readDirectoryNames(directory string) map[string]fs.FileMode {
	handle, err := os.Open(directory)
	if err != nil {
		return nil
	}
	entries, readErr := handle.ReadDir(maxListedDirectoryEntries + 1)
	closeErr := handle.Close()
	if (readErr != nil && readErr != io.EOF) || closeErr != nil || len(entries) > maxListedDirectoryEntries {
		return nil
	}
	names := make(map[string]fs.FileMode, len(entries))
	for _, entry := range entries {
		names[entry.Name()] = entry.Type()
	}
	return names
}

// spellingCurrent reports whether path still has identity as its descriptor
// path. Like resolution, it opens only directories and regular files; other
// objects keep their evaluated spelling and have nothing to confirm.
func spellingCurrent(path, identity string, info os.FileInfo) bool {
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Stat(path)
		if err != nil {
			return false
		}
		info = target
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return true
	}
	buffer, err := descriptorPathBuffer(path, 0)
	if err != nil {
		return false
	}
	descriptorPath, ok := darwinDescriptorPath(identity, buffer, nil)
	return ok && descriptorPath == identity
}

// descriptorPathBuffer opens path read-only only to ask the kernel for its
// descriptor path (F_GETPATH); a failed lookup returns an empty buffer, which
// darwinDescriptorPath treats as unavailable. A raw descriptor reads no
// content and bypasses os.Open, which go test records as reading a
// directory's whole listing and would tie cached results of every caller to
// the modification times of all its entries.
func descriptorPathBuffer(path string, flags int) ([]byte, error) {
	var descriptor int
	for {
		var err error
		descriptor, err = unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|flags, 0)
		if err == nil {
			break
		}
		if err != unix.EINTR {
			return nil, &os.PathError{Op: "open", Path: path, Err: err}
		}
	}
	scratch := descriptorPathScratch.Get().(*[unix.PathMax]byte)
	defer descriptorPathScratch.Put(scratch)
	_, callErr := unix.FcntlInt(
		uintptr(descriptor),
		unix.F_GETPATH,
		int(uintptr(unsafe.Pointer(&scratch[0]))),
	)
	runtime.KeepAlive(scratch)
	if err := unix.Close(descriptor); err != nil {
		return nil, &os.PathError{Op: "close", Path: path, Err: err}
	}
	if callErr != nil {
		return nil, nil
	}
	return bytes.Clone(scratch[:bytes.IndexByte(scratch[:], 0)+1]), nil
}

// descriptorPathScratch reuses the kernel's path buffer: one evaluation asks
// for the path of many descriptors.
var descriptorPathScratch = sync.Pool{New: func() any { return new([unix.PathMax]byte) }}

func selectDarwinIdentity(evaluated string, buffer []byte, callErr error) string {
	if descriptorPath, ok := darwinDescriptorPath(evaluated, buffer, callErr); ok {
		return descriptorPath
	}
	return filepath.Clean(evaluated)
}

// darwinDescriptorPath returns the descriptor path when it names evaluated in
// a case-insensitive comparison; another hard link's name is never adopted.
func darwinDescriptorPath(evaluated string, buffer []byte, callErr error) (string, bool) {
	if callErr != nil {
		return "", false
	}
	length := bytes.IndexByte(buffer, 0)
	if length <= 0 {
		return "", false
	}
	descriptorPath := filepath.Clean(string(buffer[:length]))
	if strings.EqualFold(filepath.Clean(evaluated), descriptorPath) {
		return descriptorPath, true
	}
	return "", false
}

func existingAliasesOS(string) []string {
	return nil
}

func aliasComparisonKey(path string) string {
	return path
}
