package challengerun

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/processgroup"
	"reconc.dev/reconc/internal/retention"
)

// go test links the program of every package again in each run without its
// result cache, also where nothing changed. That takes more than half of the
// processor time of a short suite, and the same state runs several times here.
// The name that go gives to a link is made of all inputs that go knows, so an equal
// one needs no second link. Every other tool runs as it is.
const linkScript = `#!/bin/sh
case ${1##*/} in link) ;; *) exec "$@" ;; esac
out= key= last=
for one in "$@"; do
	case $one in
	-V*) exec "$@" ;;
	-buildid=*) key=${one#-buildid=} key=${key%%/*} ;;
	-extldflags* | -linkmode*) exec "$@" ;;
	esac
	# Another linker reads libraries that go does not know, for example with cgo.
	if [ "$last" = -importcfg ] && grep -q '^packagefile runtime/cgo=' "$one"; then exec "$@"; fi
	[ "$last" != -o ] || out=$one
	last=$one
done
[ -n "$key" ] && [ -n "$out" ] || exec "$@"
kept=${0%/*}/$key
[ ! -f "$kept" ] || ! cp CLONE "$kept" "$out" 2>/dev/null || exit 0
"$@" || exit
cp CLONE "$out" "$kept.$$" 2>/dev/null && mv "$kept.$$" "$kept" || rm -f "$kept.$$"
exit 0
`

// maxLinks bounds the kept programs. They go with the private copy.
const (
	maxLinks       = 2 << 30
	maxLinkEntries = 4096
)

type linkCache struct{ directory string }

// openLinks prepares the cache below home. Without it every run links as usual.
func openLinks(home string) linkCache {
	if runtime.GOOS == "windows" {
		return linkCache{}
	}
	cache := linkCache{directory: filepath.Join(home, "links")}
	if !cache.fill() {
		return linkCache{}
	}
	return cache
}

func (cache linkCache) fill() bool {
	clone := "--reflink=auto"
	if runtime.GOOS == "darwin" {
		clone = "-c"
	}
	script := strings.Replace(strings.ReplaceAll(linkScript, "CLONE", clone), "/bin/sh", processgroup.SmallShell(), 1)
	return os.MkdirAll(cache.directory, 0o700) == nil && os.WriteFile(cache.tool(), []byte(script), 0o700) == nil
}

func (cache linkCache) tool() string { return filepath.Join(cache.directory, "tool.sh") }

// use adds the cache to an environment. The user's own tool wrapper stays.
func (cache linkCache) use(environment []string, command string) []string {
	if cache.directory == "" || strings.Contains(command, "-toolexec") {
		return environment
	}
	for _, entry := range environment {
		if strings.HasPrefix(entry, "GOFLAGS=") && strings.Contains(entry, "-toolexec") {
			return environment
		}
	}
	return extend(environment, "GOFLAGS", "'-toolexec=\""+cache.tool()+"\"'")
}

// trim starts over once the programs take too much space.
func (cache linkCache) trim() {
	if cache.directory == "" {
		return
	}
	entries, err := boundedio.ReadDir(cache.directory, maxLinkEntries)
	total := int64(0)
	if err != nil {
		total = maxLinks + 1
	}
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil {
			total += info.Size()
		}
	}
	if free, err := freeSpace(cache.directory); total > maxLinks || err != nil || free < 2*keepFree {
		_ = retention.RemoveTree(cache.directory)
		_ = cache.fill()
	}
}
