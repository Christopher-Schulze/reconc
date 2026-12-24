// Package jsonhash digests the JSON form of a value without holding its text.
package jsonhash

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
)

// SHA256 returns the hexadecimal digest of exactly the bytes that json.Marshal
// writes for value. The encoder feeds the hash in small pieces.
func SHA256(value any) (string, error) {
	hash := sha256.New()
	if err := jsonv2.MarshalWrite(hash, value, json.DefaultOptionsV1()); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
