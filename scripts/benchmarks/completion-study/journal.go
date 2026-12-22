package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"reconc.dev/reconc/internal/boundedio"
)

// journal is an append-only file with one JSON value per line. A run that was
// stopped continues after the last complete line.
type journal[T interface{ key() string }] struct {
	mutex sync.Mutex
	path  string
	all   []T
	index map[string]int
}

func openJournal[T interface{ key() string }](path string) (*journal[T], error) {
	one := &journal[T]{path: path, index: map[string]int{}}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	body, err := boundedio.ReadFile(path, 256<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return one, nil
	}
	if err != nil {
		return nil, err
	}
	end := bytes.LastIndexByte(body, '\n') + 1
	if end != len(body) {
		// The last write was cut off. Its work is done again.
		if err := os.Truncate(path, int64(end)); err != nil {
			return nil, err
		}
	}
	for number, line := range bytes.Split(bytes.TrimSuffix(body[:end], []byte("\n")), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var value T
		if err := json.Unmarshal(line, &value); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, number+1, err)
		}
		one.remember(value)
	}
	return one, nil
}

func (one *journal[T]) remember(value T) {
	one.index[value.key()] = len(one.all)
	one.all = append(one.all, value)
}

func (one *journal[T]) get(key string) (T, bool) {
	one.mutex.Lock()
	defer one.mutex.Unlock()
	index, known := one.index[key]
	if !known {
		var none T
		return none, false
	}
	return one.all[index], true
}

func (one *journal[T]) add(value T) error {
	line, err := json.Marshal(value)
	if err != nil {
		return err
	}
	one.mutex.Lock()
	defer one.mutex.Unlock()
	file, err := os.OpenFile(one.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(append(line, '\n'))
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	one.remember(value)
	return nil
}
