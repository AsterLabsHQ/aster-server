// Package filestore provides private multipart storage and short-lived object URLs.
package filestore

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	UploadTTL   = 15 * time.Minute
	DownloadTTL = time.Minute

	attachmentDisposition = "attachment"
	privateNoStore        = "private, no-store"
)

var (
	ErrNotFound          = errors.New("filestore: object not found")
	ErrIntegrityMismatch = errors.New("filestore: invalid part, size or checksum")
	objectKeySegment     = regexp.MustCompile("^[A-Za-z0-9_-][A-Za-z0-9_.-]*$")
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

type Store interface {
	Create(ctx context.Context, key string) (string, error)
	PresignPart(ctx context.Context, key, mpu string, part Part, ttl time.Duration) (SignedRequest, error)
	ListParts(ctx context.Context, key, mpu string) ([]Part, error)
	Complete(ctx context.Context, key, mpu string, parts []Part) error
	Abort(ctx context.Context, key, mpu string) error
	Exists(ctx context.Context, key string) (bool, error)
	Verify(ctx context.Context, key string, size int64, sha256Hex string) error
	PresignDownload(ctx context.Context, key string) (SignedRequest, error)
	Delete(ctx context.Context, key string) error
}

// UploadFinder lets recovery reconcile an ambiguous Create against an exact key.
type UploadFinder interface {
	ListUploads(ctx context.Context, key string) ([]string, error)
}

// Source identifies an original object or a specific incomplete multipart upload.
// An empty MPU denotes an object. Both may exist concurrently at the same key.
type Source struct {
	Key, MPU string
}

// Inventory streams source pages for reconciliation; it never removes objects.
type Inventory interface {
	ScanSources(ctx context.Context, visit func([]Source) error) error
}

func validateKey(key string) error {
	if key == "" || len(key) > 1024 {
		return errors.New("filestore: invalid object key")
	}
	for segment := range strings.SplitSeq(key, "/") {
		if !objectKeySegment.MatchString(segment) {
			return errors.New("filestore: invalid object key")
		}
	}
	return nil
}

func validateUpload(key, mpu string) error {
	if err := validateKey(key); err != nil {
		return err
	}
	if mpu == "" {
		return errors.New("filestore: missing multipart upload ID")
	}
	return nil
}

func (p Part) checksum() (string, error) {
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

func parseEndpoint(raw string) (*url.URL, error) {
	endpoint, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid HTTP endpoint URL")
	}
	if (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Hostname() == "" ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" ||
		endpoint.RawPath != "" {
		return nil, errors.New("invalid HTTP endpoint URL")
	}
	return endpoint, nil
}
