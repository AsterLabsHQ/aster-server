// Package filestore provides immutable attachment storage and short-lived object URLs.
package filestore

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"regexp"
	"strconv"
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
	ErrIntegrityMismatch = errors.New("filestore: object size, content type or checksum does not match")
	objectKeySegment     = regexp.MustCompile("^[A-Za-z0-9_-][A-Za-z0-9_.-]*$")
)

// Object describes the full payload. SHA256 is lowercase hex.
type Object struct {
	SizeBytes   int64
	ContentType string
	SHA256      string
}

// SignedRequest describes an authorized HTTP request. For a PUT, clients must
// send the given headers and body in a single request.
type SignedRequest struct {
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	ExpiresAt time.Time         `json:"expiresAt"`
}

type Store interface {
	PresignUpload(ctx context.Context, key string, want Object) (SignedRequest, error)
	PresignDownload(ctx context.Context, key string) (SignedRequest, error)
	Stat(ctx context.Context, key string) (Object, error)
	// RetainUpload releases a verified upload from the provider's pending-object lifecycle.
	RetainUpload(ctx context.Context, key string) error
	Delete(ctx context.Context, key string) error
}

// Importer transfers existing files during deployment. An identical object is
// accepted on retry and a different object is never overwritten.
type Importer interface {
	Import(ctx context.Context, key string, want Object, body io.Reader) error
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

func validateObject(object Object) error {
	if object.SizeBytes <= 0 || len(object.ContentType) > 255 {
		return ErrIntegrityMismatch
	}
	if _, _, err := mime.ParseMediaType(object.ContentType); err != nil {
		return ErrIntegrityMismatch
	}
	for _, r := range object.ContentType {
		if r < 32 || r > 126 {
			return ErrIntegrityMismatch
		}
	}
	digest, err := hex.DecodeString(object.SHA256)
	if err != nil || len(digest) != sha256.Size || object.SHA256 != strings.ToLower(object.SHA256) {
		return ErrIntegrityMismatch
	}
	return nil
}

func validateUpload(key string, want Object) error {
	if err := validateKey(key); err != nil {
		return err
	}
	return validateObject(want)
}

func uploadHeaders(want Object) map[string]string {
	digest, _ := hex.DecodeString(want.SHA256) // Validated by the caller.
	return map[string]string{
		"Content-Length":        strconv.FormatInt(want.SizeBytes, 10),
		"Content-Type":          want.ContentType,
		"If-None-Match":         "*",
		"X-Amz-Checksum-Sha256": base64.StdEncoding.EncodeToString(digest),
	}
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

func checkExisting(ctx context.Context, store Store, key string, want Object) error {
	object, err := store.Stat(ctx, key)
	if err != nil {
		return fmt.Errorf("filestore: verify existing object: %w", err)
	}
	if object != want {
		return ErrIntegrityMismatch
	}
	return nil
}
