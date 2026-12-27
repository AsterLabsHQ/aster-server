package validate

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
)

// DecodeCursor accepts only the exact JSON and base64 representation emitted by
// the writer. Round-tripping rejects unknown or duplicate fields and nulls in
// place of omitted values. Each reader checks its own scope and ordering keys.
func DecodeCursor[T any](value string, limit int, position *T) bool {
	if value == "" || len(value) > limit {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || json.Unmarshal(raw, position) != nil {
		return false
	}
	canonical, err := json.Marshal(position)
	return err == nil && base64.RawURLEncoding.EncodeToString(canonical) == value
}

// ValidCursorDigest checks a raw URL-encoded SHA-256 fingerprint.
func ValidCursorDigest(value string) bool {
	if len(value) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return false
	}
	digest, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return err == nil && len(digest) == sha256.Size
}
