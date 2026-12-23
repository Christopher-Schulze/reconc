package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWorkIsRepeatedWhenTheGoCacheIsCleared(t *testing.T) {
	failure := errors.New("the build failed")
	for _, test := range []struct {
		name     string
		language string
		// clears says after how many attempts the cache stays.
		clears, calls int
		result        error
		fails         bool
	}{
		{"nothing happens", "go", 0, 1, nil, false},
		{"a failure alone is no reason", "go", 0, 1, failure, true},
		{"cleared twice", "go", 2, 3, nil, false},
		{"cleared every time", "go", 100, cacheAttempts, nil, true},
		{"another language", "python", 100, 1, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cache := t.TempDir()
			folder := filepath.Join(cache, "7f")
			if err := os.Mkdir(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			calls := 0
			err := (&lab{goCache: cache, cacheRest: time.Millisecond}).undisturbed(context.Background(), test.language, func() error {
				calls++
				if calls <= test.clears {
					// The old folder stays under another name, so the new one
					// cannot get its identity.
					if err := errors.Join(os.Rename(folder, filepath.Join(t.TempDir(), "old")), os.Mkdir(folder, 0o700)); err != nil {
						t.Fatal(err)
					}
				}
				return test.result
			})
			if calls != test.calls || (err != nil) != test.fails {
				t.Fatalf("%d calls, error %v; want %d calls, an error: %t", calls, err, test.calls, test.fails)
			}
		})
	}
}

func TestTheNextAttemptWaitsForTheEndOfTheClearing(t *testing.T) {
	cache := t.TempDir()
	calls, cleared := 0, make(chan error, 1)
	err := (&lab{goCache: cache, cacheRest: 200 * time.Millisecond}).undisturbed(context.Background(), "go", func() error {
		calls++
		if calls > 1 {
			return nil
		}
		// The clearing goes on after the first attempt has failed.
		if err := os.Mkdir(filepath.Join(cache, "00"), 0o700); err != nil {
			t.Fatal(err)
		}
		go func() {
			var all error
			for index := 1; index <= 12; index++ {
				time.Sleep(50 * time.Millisecond)
				all = errors.Join(all, os.Mkdir(filepath.Join(cache, fmt.Sprintf("%02x", index)), 0o700))
			}
			cleared <- all
		}()
		return errors.New("the build failed")
	})
	if failed := <-cleared; failed != nil {
		t.Fatal(failed)
	}
	if err != nil || calls != 2 {
		t.Fatalf("%d calls, error %v; want the second call to succeed", calls, err)
	}
}
