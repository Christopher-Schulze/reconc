package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/releaseauth"
	"reconc.dev/reconc/internal/usercli"
)

const (
	// signingKeyEnv names the file of the private key: the maintainer signs.
	signingKeyEnv = "RECONC_RELEASE_SIGNING_KEY"
	// signatureEnv holds a finished signature: the release workflow publishes
	// only what the maintainer signed.
	signatureEnv = "RECONC_RELEASE_SIGNATURE"
	// publicKeyEnv replaces the pinned key in the tests of the release scripts.
	publicKeyEnv = "RECONC_RELEASE_TEST_PUBLIC_KEY"
)

func releaseKey() string {
	if key := os.Getenv(publicKeyEnv); key != "" {
		return key
	}
	return releaseauth.PublicKey
}

// writeSignature adds the signature of all other assets to a release directory.
func writeSignature(directory, version string) error {
	path := filepath.Join(directory, usercli.ReleaseSignatureName(version))
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("replace the release signature: %w", err)
	}
	unsigned, err := buildManifest(directory, version)
	if err != nil {
		return err
	}
	text := usercli.SignedReleaseText(unsigned)
	signature := []byte(os.Getenv(signatureEnv) + "\n")
	keyPath := os.Getenv(signingKeyEnv)
	switch {
	case keyPath != "":
		key, err := readSigningKey(keyPath)
		if err != nil {
			return err
		}
		defer clear(key)
		signature = releaseauth.Sign(key, text)
	case len(signature) == 1:
		return fmt.Errorf("a release needs %s or %s", signingKeyEnv, signatureEnv)
	}
	if err := releaseauth.Verify(releaseKey(), text, signature); err != nil {
		return fmt.Errorf("sign %s: %w", unsigned.Tag, err)
	}
	_, err = atomicfile.WriteIfChanged(path, signature, 0o644)
	return err
}

func verifySignature(directory string, manifest usercli.ReleaseManifest) error {
	name := usercli.ReleaseSignatureName(manifest.Version)
	signature, err := boundedio.ReadRegularFile(filepath.Join(directory, name), releaseauth.MaxSignatureBytes)
	if err != nil {
		return fmt.Errorf("read the release signature: %w", err)
	}
	if err := releaseauth.Verify(releaseKey(), usercli.SignedReleaseText(manifest), signature); err != nil {
		return fmt.Errorf("verify %s: %w", name, err)
	}
	return nil
}

// createSigningKey never replaces a file and prints only the public half.
func createSigningKey(path string, stdout io.Writer) error {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	defer clear(private)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create the signing key: %w", err)
	}
	_, writeErr := file.WriteString(base64.StdEncoding.EncodeToString(private.Seed()) + "\n")
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return errors.Join(fmt.Errorf("write the signing key: %w", err), os.Remove(path))
	}
	_, err = fmt.Fprintln(stdout, base64.StdEncoding.EncodeToString(public))
	return err
}

func readSigningKey(path string) (ed25519.PrivateKey, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("read the signing key: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("the signing key must be a regular file that only its owner can read")
	}
	body, err := boundedio.ReadRegularFile(path, 1024)
	if err != nil {
		return nil, fmt.Errorf("read the signing key: %w", err)
	}
	defer clear(body)
	seed, err := base64.StdEncoding.Strict().DecodeString(string(bytes.TrimSpace(body)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the signing key is not a base64 Ed25519 seed")
	}
	defer clear(seed)
	return ed25519.NewKeyFromSeed(seed), nil
}
