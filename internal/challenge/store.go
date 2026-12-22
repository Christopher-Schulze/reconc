package challenge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/privatefs"
	"reconc.dev/reconc/internal/retention"
)

// MaxReceiptFiles bounds the entries of the receipt directory.
const MaxReceiptFiles = 4096

// ReceiptDir is the private directory of challenge receipts. repoRoot is the
// canonical repository root.
func ReceiptDir(repoRoot string) string {
	return filepath.Join(retention.ProjectDir(retention.ResolveStateRoot(), repoRoot), retention.ChallengeReceiptsName)
}

// Store seals and publishes one receipt and returns the sealed version.
func Store(receipt Receipt) (Receipt, error) {
	sealed, err := receipt.Seal()
	if err != nil {
		return Receipt{}, err
	}
	data, err := json.Marshal(sealed)
	if err != nil {
		return Receipt{}, fmt.Errorf("marshal challenge receipt: %w", err)
	}
	if len(data) > MaxReceiptSize {
		return Receipt{}, fmt.Errorf("challenge receipt exceeds %d bytes", MaxReceiptSize)
	}
	directory := ReceiptDir(receipt.RepoRoot)
	if err := privatefs.RepairDirectory(directory); err != nil {
		return Receipt{}, fmt.Errorf("secure challenge receipt directory: %w", err)
	}
	if _, err := privatefs.WritePrivateIfChanged(filepath.Join(directory, sealed.Filename()), data, 0o600); err != nil {
		return Receipt{}, fmt.Errorf("write challenge receipt: %w", err)
	}
	return sealed, nil
}

// Load returns every unexpired, untampered receipt of the repository, the
// newest first. The caller decides which content is still current.
func Load(repoRoot string, now time.Time) ([]Receipt, error) {
	directory := ReceiptDir(repoRoot)
	entries, err := boundedio.ReadDirNoSymlink(directory, MaxReceiptFiles)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read challenge receipts: %w", err)
	}
	maxAge := retention.DefaultPolicy().ChallengeReceipts.MaxAge
	var receipts []Receipt
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := boundedio.ReadRegularFile(filepath.Join(directory, entry.Name()), MaxReceiptSize)
		if err != nil {
			continue
		}
		receipt, err := DecodeReceipt(data, entry.Name(), now.UTC(), maxAge)
		if err != nil || receipt.RepoRoot != repoRoot {
			continue
		}
		receipts = append(receipts, receipt)
	}
	sort.SliceStable(receipts, func(i, j int) bool { return receipts[i].CompletedAt.After(receipts[j].CompletedAt) })
	return receipts, nil
}
