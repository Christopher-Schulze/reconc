package usercli

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/releaseauth"
)

var testReleaseKey = ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))

func init() {
	releasePublicKey = base64.StdEncoding.EncodeToString(testReleaseKey.Public().(ed25519.PublicKey))
}

// signTestRelease adds the signature to the manifest, as the release build does.
func signTestRelease(manifest *ReleaseManifest) []byte {
	signature := releaseauth.Sign(testReleaseKey, SignedReleaseText(*manifest))
	sum := sha256.Sum256(signature)
	manifest.Assets = append(manifest.Assets, ReleaseAsset{
		Name: ReleaseSignatureName(manifest.Version), SHA256: hex.EncodeToString(sum[:]), Size: int64(len(signature)),
	})
	sort.Slice(manifest.Assets, func(left, right int) bool { return manifest.Assets[left].Name < manifest.Assets[right].Name })
	return signature
}

func signLocalRelease(t *testing.T, directory string, manifest *ReleaseManifest) {
	t.Helper()
	sort.Slice(manifest.Assets, func(left, right int) bool { return manifest.Assets[left].Name < manifest.Assets[right].Name })
	signature := signTestRelease(manifest)
	if err := os.WriteFile(filepath.Join(directory, ReleaseSignatureName(manifest.Version)), signature, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Somebody who can replace the files of a release can also replace every
// checksum. Only the signature tells the difference.
func TestAReleaseWithConsistentChecksumsNeedsTheSignature(t *testing.T) {
	if !supportedDirectTarget() {
		t.Skip("unsupported direct release target")
	}
	const version = "1.1.0"
	asset, signatureName := targetArtifact(version), ReleaseSignatureName(version)
	digest := func(body []byte) string {
		sum := sha256.Sum256(body)
		return hex.EncodeToString(sum[:])
	}
	// release writes a directory whose manifest and checksums agree with it.
	release := func(t *testing.T, binary, signature []byte) string {
		t.Helper()
		directory := t.TempDir()
		manifest := ReleaseManifest{
			FormatVersion: releaseManifestFormat, Repository: releaseRepository, Tag: "reconc-v" + version, Version: version,
			Assets: []ReleaseAsset{{Name: asset, SHA256: digest(binary), Size: int64(len(binary))}},
		}
		files := map[string][]byte{asset: binary}
		if signature != nil {
			manifest.Assets = append(manifest.Assets, ReleaseAsset{Name: signatureName, SHA256: digest(signature), Size: int64(len(signature))})
			files[signatureName] = signature
		}
		body, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		files[releaseManifestName] = body
		checksums := digest(body) + "  " + releaseManifestName + "\n"
		for _, listed := range manifest.Assets {
			checksums += listed.SHA256 + "  " + listed.Name + "\n"
		}
		files[releaseChecksumsName] = []byte(checksums)
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(directory, name), content, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return directory
	}
	sign := func(key ed25519.PrivateKey, tag string, binary []byte) []byte {
		return releaseauth.Sign(key, SignedReleaseText(ReleaseManifest{Tag: tag, Version: version, Assets: []ReleaseAsset{{Name: asset, SHA256: digest(binary)}}}))
	}
	foreign := ed25519.NewKeyFromSeed([]byte(strings.Repeat("f", ed25519.SeedSize)))
	genuine, swapped := []byte("genuine"), []byte("swapped")
	for name, test := range map[string]struct {
		binary, signature []byte
		want              string
	}{
		"signed":                {genuine, sign(testReleaseKey, "reconc-v1.1.0", genuine), ""},
		"swapped binary":        {swapped, sign(testReleaseKey, "reconc-v1.1.0", genuine), "does not match the release key"},
		"foreign key":           {swapped, sign(foreign, "reconc-v1.1.0", swapped), "does not match the release key"},
		"signature of old tag":  {genuine, sign(testReleaseKey, "reconc-v1.0.0", genuine), "does not match the release key"},
		"no signature":          {genuine, nil, "carries no signature"},
		"text for a signature":  {genuine, []byte("signed, trust me\n"), "not base64 Ed25519 data"},
		"signature of any size": {genuine, []byte(strings.Repeat("A", releaseauth.MaxSignatureBytes+1)), "read the release signature"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := selectRelease(context.Background(), UpdateRequest{FromDir: release(t, test.binary, test.signature)})
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestThePinnedReleaseKeyIsAKey(t *testing.T) {
	message := []byte("message")
	err := releaseauth.Verify(releaseauth.PublicKey, message, releaseauth.Sign(testReleaseKey, message))
	if err == nil || !strings.Contains(err.Error(), "does not match the release key") {
		t.Fatalf("the pinned key is unusable or belongs to the tests: %v", err)
	}
}
