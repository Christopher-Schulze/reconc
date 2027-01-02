package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const maxRecordBytes = 1 << 10

// auditRecord is the file that auditOptions.Record names.
type auditRecord struct {
	path, rules, head, since string
}

// openAuditRecord reads the last audited commit. It counts only for the same program, which
// holds all rules and exceptions, for the same boundary, and while HEAD still contains it.
func openAuditRecord(ctx context.Context, root string, options auditOptions) (auditRecord, error) {
	if options.Record == "" {
		return auditRecord{}, nil
	}
	head, err := gitOutput(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return auditRecord{}, err
	}
	program, err := programDigest()
	if err != nil {
		return auditRecord{}, err
	}
	record := auditRecord{path: options.Record, head: strings.TrimSpace(string(head))}
	record.rules = fmt.Sprintf("%s %s %d", program, options.HistoryBoundary, options.MaxFileBytes)
	body, err := readBoundedAuditFile(options.Record, maxRecordBytes)
	if err != nil {
		// Without a readable record everything is audited.
		return record, nil
	}
	since, same := strings.CutPrefix(strings.TrimSpace(string(body)), record.rules+" ")
	if !same {
		return record, nil
	}
	if _, err := gitOutput(ctx, root, "merge-base", "--is-ancestor", since, record.head); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return record, nil
		}
		return auditRecord{}, err
	}
	record.since = since
	return record, nil
}

func (record auditRecord) save() error {
	if record.path == "" || record.since == record.head {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(record.path), 0o755); err != nil {
		return fmt.Errorf("keep the audited commit: %w", err)
	}
	if err := os.WriteFile(record.path, []byte(record.rules+" "+record.head+"\n"), 0o600); err != nil {
		return fmt.Errorf("keep the audited commit: %w", err)
	}
	return nil
}

func programDigest() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find the audit program: %w", err)
	}
	program, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read the audit program: %w", err)
	}
	defer program.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, program); err != nil {
		return "", fmt.Errorf("read the audit program: %w", err)
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}
