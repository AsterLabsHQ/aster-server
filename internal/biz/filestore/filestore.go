package filestore

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
)

var (
	ErrNotFound          = errors.New("filestore: object not found")
	ErrIntegrityMismatch = errors.New("filestore: invalid part, size or checksum")
	ObjectKeySegment     = regexp.MustCompile("^[A-Za-z0-9_-][A-Za-z0-9_.-]*$")
)

// Part carries the lowercase hexadecimal SHA-256 and the provider's opaque ETag.
type Part struct {
	Number    int    `json:"number"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
	ETag      string `json:"etag"`
}

// SignedRequest describes an authorized HTTP request. For a PUT, clients must
// send the given headers and body in a single request.
type SignedRequest struct {
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	ExpiresAt time.Time         `json:"expiresAt"`
}

func (p Part) Checksum() (string, error) {
	if p.Number < 1 || p.Number > 10000 || p.SizeBytes <= 0 || p.SizeBytes > 5<<30 ||
		len(p.SHA256) != sha256.Size*2 || strings.ToLower(p.SHA256) != p.SHA256 {
		return "", ErrIntegrityMismatch
	}
	digest, err := hex.DecodeString(p.SHA256)
	if err != nil {
		return "", ErrIntegrityMismatch
	}
	return base64.StdEncoding.EncodeToString(digest), nil
}
