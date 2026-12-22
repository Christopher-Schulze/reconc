// Package workstate defines the repository content a command ran on. It holds
// no IO: callers observe Git and files, this package compares observations.
package workstate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
)

// Unborn names a repository whose branch has no commit yet.
const Unborn = "unborn"

// MaxPaths bounds the changed paths one state may carry.
const MaxPaths = 4096

// State is the exact repository content relative to one commit: every path
// whose worktree content differs from Head, plus untracked files that are not
// ignored. A path maps to its content identity.
type State struct {
	Head  string            `json:"head"`
	Paths map[string]string `json:"paths"`
}

// Digest identifies the state independent of map order.
func (state State) Digest() (string, error) {
	body, err := json.Marshal(state)
	if err != nil {
		return "", fmt.Errorf("marshal work state: %w", err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

// Observation answers what Changed needs to know about the present.
type Observation struct {
	// Current is the present state.
	Current State
	// DiffersFromHead lists the tracked paths whose present worktree content
	// differs from the recorded Head. It is only read when Current has another
	// Head.
	DiffersFromHead []string
	// Untracked reports whether Git does not track the present path.
	Untracked func(path string) bool
	// Identity returns the present content identity of a path.
	Identity func(path string) string
	// Trusted reports whether an identity proves exact content.
	Trusted func(identity string) bool
}

// Changed returns the sorted paths whose present content is not proven equal
// to the content in the recorded state.
func Changed(recorded State, observed Observation) []string {
	changed := map[string]struct{}{}
	sameHead := recorded.Head == observed.Current.Head
	mark := func(path string) {
		if _, known := recorded.Paths[path]; !known {
			changed[path] = struct{}{}
		}
	}
	for path := range observed.Current.Paths {
		if sameHead || observed.Untracked(path) {
			mark(path)
		}
	}
	if !sameHead {
		for _, path := range observed.DiffersFromHead {
			mark(path)
		}
	}
	for path, identity := range recorded.Paths {
		present, listed := observed.Current.Paths[path]
		if !listed {
			present = observed.Identity(path)
		}
		if present != identity || !observed.Trusted(identity) {
			changed[path] = struct{}{}
		}
	}
	paths := make([]string, 0, len(changed))
	for path := range changed {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}
