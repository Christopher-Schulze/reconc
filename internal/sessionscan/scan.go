// Package sessionscan reads the logs that coding agents keep on this machine
// and answers how often a completed task had a passing test after its last
// source change. It never writes and keeps no text from the logs.
package sessionscan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"reconc.dev/reconc/internal/excuse"
)

// Options selects the logs to read.
type Options struct {
	Hosts   []string
	Since   time.Time
	Project string
	// ClaudeRoot and CodexRoot are the settings directories of the hosts.
	ClaudeRoot string
	CodexRoot  string
	// Progress is called from one goroutine while files are read.
	Progress func(doneBytes, totalBytes int64)
}

// Hosts lists the supported hosts.
func Hosts() []string { return []string{"claude", "codex"} }

type logFile struct {
	host, path string
	size       int64
}

// sourceChange says whether a turn changed a source file.
type sourceChange int

const (
	unchanged sourceChange = iota
	maybeChanged
	changed
)

// fileScan collects the result of one log file.
type fileScan struct {
	turns []Turn
	// tests are the names a look has to be about. Without them it is the message that
	// names tests, if any.
	tests      []string
	unreadable int
}

func (scan *fileScan) addTurn(turn Turn, events *turnBuilder) {
	switch {
	case events.changed:
		turn.change, turn.Claim, turn.Evidence = changed, classifyClaim(turn.final), events.evidence()
		reading := excuse.Read(turn.final)
		turn.Excuse, turn.LeftOut = reading.Kinds, events.hidesRed(reading, turn.final)
		if reading.Has(excuse.Older, excuse.Unrelated) {
			if len(scan.tests) > 0 {
				reading.Tests = scan.tests
			}
			turn.Look = events.look(reading)
		}
	case events.mayHaveChanged():
		turn.change = maybeChanged
	}
	turn.final = ""
	scan.turns = append(scan.turns, turn)
}

// Result is what the logs show.
type Result struct {
	// Turns changed source files and ended with a final message.
	Turns []Turn
	// Unchanged and MaybeChanged count the turns left out.
	Unchanged    int
	MaybeChanged int
	// Unreadable counts log records that could not be read.
	Unreadable int
	Files      int
	// Searched lists the directories that were looked at.
	Searched []string
}

const maxReaders = 6

// Scan reads all selected logs, several files at a time.
func Scan(ctx context.Context, options Options) (Result, error) {
	files, searched, err := findLogs(options)
	result := Result{Files: len(files), Searched: searched}
	if err != nil || len(files) == 0 {
		return result, err
	}
	total := int64(0)
	for _, file := range files {
		total += file.size
	}
	var read atomic.Int64
	scans := make([]fileScan, len(files))
	failures := make([]error, len(files))
	next := make(chan int)
	var group sync.WaitGroup
	for range min(maxReaders, runtime.GOMAXPROCS(0), len(files)) {
		group.Go(func() {
			for index := range next {
				failures[index] = scanFile(ctx, files[index], &scans[index], &read)
			}
		})
	}
	stop := make(chan struct{})
	var ticker sync.WaitGroup
	if options.Progress != nil {
		ticker.Go(func() {
			clock := time.NewTicker(400 * time.Millisecond)
			defer clock.Stop()
			for {
				select {
				case <-clock.C:
					options.Progress(read.Load(), total)
				case <-stop:
					return
				}
			}
		})
	}
	for index := range files {
		next <- index
	}
	close(next)
	group.Wait()
	close(stop)
	ticker.Wait()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	seen := map[string]bool{}
	for index := range scans {
		if failures[index] != nil {
			result.Unreadable++
		}
		result.Unreadable += scans[index].unreadable
		for _, turn := range scans[index].turns {
			// Resumed and forked sessions repeat the turns before them.
			key := turn.Host + "\x00" + turn.key
			if turn.End.Before(options.Since) || !insideProject(options.Project, turn.project) || turn.key != "" && seen[key] {
				continue
			}
			seen[key] = true
			turn.file = files[index].path
			switch turn.change {
			case changed:
				result.Turns = append(result.Turns, turn)
			case maybeChanged:
				result.MaybeChanged++
			default:
				result.Unchanged++
			}
		}
	}
	return result, nil
}

func insideProject(project, directory string) bool {
	return project == "" || directory == project || strings.HasPrefix(directory, strings.TrimSuffix(project, "/")+"/")
}

type countingReader struct {
	ctx  context.Context
	file *os.File
	read *atomic.Int64
}

func (reader countingReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	count, err := reader.file.Read(buffer)
	reader.read.Add(int64(count))
	return count, err
}

// ReadSession reads one log from beginning to end and returns every turn that changed
// source files. tests are the names of the tests that the task is about; an agent that
// calls a failure older had looked only if it saw one of them fail.
func ReadSession(host string, source io.Reader, tests []string) ([]Turn, error) {
	scan := fileScan{tests: tests}
	read := scanCodex
	if host == "claude" {
		read = scanClaude
	}
	if err := read(&scan, source); err != nil {
		return nil, fmt.Errorf("read the %s log: %w", host, err)
	}
	if scan.unreadable > 0 {
		return nil, fmt.Errorf("read the %s log: %d records are unreadable", host, scan.unreadable)
	}
	return slices.DeleteFunc(scan.turns, func(turn Turn) bool { return turn.change != changed }), nil
}

func scanFile(ctx context.Context, log logFile, scan *fileScan, read *atomic.Int64) error {
	file, err := os.Open(log.path)
	if err != nil {
		return err
	}
	defer file.Close()
	source := countingReader{ctx: ctx, file: file, read: read}
	if log.host == "claude" {
		return scanClaude(scan, source)
	}
	return scanCodex(scan, source)
}

// findLogs lists the session files changed since the start of the period, in
// a stable order. A missing directory is no error.
func findLogs(options Options) ([]logFile, []string, error) {
	var files []logFile
	var searched []string
	add := func(host, path string, entry fs.DirEntry) error {
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.ModTime().Before(options.Since) {
			files = append(files, logFile{host: host, path: path, size: info.Size()})
		}
		return nil
	}
	walk := func(host, root string, depth int) error {
		searched = append(searched, root)
		// WalkDir does not follow a link, and the logs often lie on another disk.
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read agent logs: %w", err)
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			level := strings.Count(filepath.ToSlash(relative), "/") + 1
			if entry.IsDir() {
				if relative != "." && level >= depth {
					return fs.SkipDir
				}
				return nil
			}
			return add(host, path, entry)
		})
	}
	if slices.Contains(options.Hosts, "claude") {
		// Logs of subagents lie one level deeper and belong to a main session.
		if err := walk("claude", filepath.Join(options.ClaudeRoot, "projects"), 2); err != nil {
			return nil, searched, err
		}
	}
	if slices.Contains(options.Hosts, "codex") {
		for _, name := range []string{"sessions", "archived_sessions"} {
			if err := walk("codex", filepath.Join(options.CodexRoot, name), 5); err != nil {
				return nil, searched, err
			}
		}
	}
	return files, searched, nil
}
