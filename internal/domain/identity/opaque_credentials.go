package identity

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
)

func newOpaqueCredential(prefix string) string {
	var entropy [32]byte
	rand.Read(entropy[:])
	return prefix + base64.RawURLEncoding.EncodeToString(entropy[:])
}

func validOpaqueCredential(credential, prefix string) bool {
	raw, ok := strings.CutPrefix(credential, prefix)
	if !ok || len(raw) != base64.RawURLEncoding.EncodedLen(32) {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	return err == nil && len(decoded) == 32
}
