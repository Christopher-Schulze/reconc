// Package releaseauth signs a release and verifies its signature.
package releaseauth

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"strings"
)

// PublicKey verifies every release. The private half stays with the maintainer,
// outside the repository and outside GitHub.
const PublicKey = "6dbyHWaKffRvUROarkp2+G/CF7XsN7eKm+uSvo+3WLE="

// MaxSignatureBytes bounds a signature file.
const MaxSignatureBytes = 1024

// Sign returns the content of a signature file.
func Sign(privateKey ed25519.PrivateKey, message []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, message)) + "\n")
}

// Verify reports whether a signature file belongs to the message.
func Verify(publicKey string, message, signature []byte) error {
	key, err := base64.StdEncoding.Strict().DecodeString(publicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return errors.New("the release key is not a base64 Ed25519 public key")
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(string(signature)))
	if err != nil || len(decoded) != ed25519.SignatureSize {
		return errors.New("the release signature is not base64 Ed25519 data")
	}
	if !ed25519.Verify(key, message, decoded) {
		return errors.New("the release signature does not match the release key")
	}
	return nil
}
