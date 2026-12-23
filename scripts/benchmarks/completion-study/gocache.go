package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	cacheAttempts = 6
	// cacheRest is how long the cache must stay as it is before another
	// attempt. Clearing a large cache takes most of a minute.
	cacheRest = 20 * time.Second
)

// cacheState identifies the 256 folders of the shared Go build cache. Clearing
// the cache removes them, so new folders with the same names are other files.
type cacheState [256]os.FileInfo

func readCacheState(directory string) (state cacheState, err error) {
	for index := range state {
		state[index], err = os.Stat(filepath.Join(directory, fmt.Sprintf("%02x", index)))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return state, err
		}
	}
	return state, nil
}

func (state cacheState) same(other cacheState) bool {
	for index, one := range state {
		if (one == nil) != (other[index] == nil) || one != nil && !os.SameFile(one, other[index]) {
			return false
		}
	}
	return true
}

// undisturbed repeats work on a Go repository if another program cleared the
// shared build cache meanwhile: builds then fail for reasons outside of the
// commit. The outcome of the work plays no part in that decision.
func (l *lab) undisturbed(ctx context.Context, language string, work func() error) error {
	if language != "go" {
		return work()
	}
	for range cacheAttempts {
		before, err := readCacheState(l.goCache)
		if err != nil {
			return err
		}
		result := work()
		after, err := readCacheState(l.goCache)
		if err != nil {
			return err
		}
		if before.same(after) || ctx.Err() != nil {
			return result
		}
		if err := l.awaitCache(ctx, after); err != nil {
			return err
		}
	}
	return fmt.Errorf("the shared Go build cache was cleared during %d attempts", cacheAttempts)
}

// awaitCache returns when nothing changed the cache folders for a while.
func (l *lab) awaitCache(ctx context.Context, last cacheState) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(l.cacheRest):
		}
		next, err := readCacheState(l.goCache)
		if err != nil || next.same(last) {
			return err
		}
		last = next
	}
}
