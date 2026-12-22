package actionstate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"reconc.dev/reconc/internal/action"
)

func TestIdentityKeyCreateAndLoad(t *testing.T) {
	home := privateTestHome(t)
	now := time.Date(2026, 8, 11, 12, 0, 0, 123, time.UTC)
	key, err := createIdentityKey(home, now, strings.NewReader(strings.Repeat("x", 32)))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := readStoredIdentityKey(home)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ID() != key.ID() || loaded.Identity(action.DomainBudget, []byte("x")) != key.Identity(action.DomainBudget, []byte("x")) {
		t.Fatal("loaded key differs from created key")
	}
	if _, err := CreateIdentityKey(home, now); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate creation error = %v", err)
	}
}

func TestIdentityKeyStrictlyRejectsSymlinkAndUnknownFields(t *testing.T) {
	home := privateTestHome(t)
	other := filepath.Join(t.TempDir(), "other.json")
	if err := os.WriteFile(other, []byte(`{"format_version":"1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	actionDir, err := ensurePrivateSubdirectories(home, "action")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(actionDir, "identity-key.json")
	if err := os.Symlink(other, path); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := readStoredIdentityKey(home); err == nil || !strings.Contains(err.Error(), "non-symlink regular file") {
		t.Fatalf("symlink key error = %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	validTime := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	key := testIdentityKey(t, "z")
	if err := writeIdentityKey(path, key, validTime); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mutated := strings.Replace(string(body), "\n}", ",\n  \"unknown\": true\n}", 1)
	if err := os.WriteFile(path, []byte(mutated), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readStoredIdentityKey(home); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("unknown key field error = %v", err)
	}
}

func readStoredIdentityKey(home string) (*IdentityKey, error) {
	return readIdentityKey(filepath.Join(home, "action", "identity-key.json"))
}
