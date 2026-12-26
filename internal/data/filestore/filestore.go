// Package filestore provides private multipart storage and short-lived object URLs.
package filestore

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
)

const (
	UploadTTL   = 15 * time.Minute
	DownloadTTL = time.Minute

	attachmentDisposition = "attachment"
	privateNoStore        = "private, no-store"
)

type Store interface {
	Create(ctx context.Context, key string) (string, error)
	PresignPart(ctx context.Context, key, mpu string, part filestorebiz.Part, ttl time.Duration) (filestorebiz.SignedRequest, error)
	ListParts(ctx context.Context, key, mpu string) ([]filestorebiz.Part, error)
	Complete(ctx context.Context, key, mpu string, parts []filestorebiz.Part) error
	Abort(ctx context.Context, key, mpu string) error
	Exists(ctx context.Context, key string) (bool, error)
	// Verify reads the whole object and returns its digest. An empty sha256Hex
	// accepts any content of the right size.
	Verify(ctx context.Context, key string, size int64, sha256Hex string) (string, error)
	PresignDownload(ctx context.Context, key string) (filestorebiz.SignedRequest, error)
	// PresignPreview lets a browser show the object as this content type. The
	// caller must not pass a type that can run scripts.
	PresignPreview(ctx context.Context, key, contentType string) (filestorebiz.SignedRequest, error)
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
		if !filestorebiz.ObjectKeySegment.MatchString(segment) {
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
