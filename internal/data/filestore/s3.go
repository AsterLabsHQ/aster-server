package filestore

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithy "github.com/aws/smithy-go"

	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
)

const (
	binaryContentType     = "application/octet-stream"
	pendingUploadTagKey   = "aster-upload"
	pendingUploadTagValue = "pending"
	pendingUploadTag      = pendingUploadTagKey + "=" + pendingUploadTagValue
)

type S3Config struct {
	Region          string
	Bucket          string
	Endpoint        string
	PublicEndpoint  string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	PathStyle       bool
}

type S3 struct {
	bucket  string
	client  *s3.Client
	presign *s3.PresignClient
}

var _ Store = (*S3)(nil)

func NewS3(ctx context.Context, settings S3Config) (*S3, error) {
	if strings.TrimSpace(settings.Bucket) == "" || strings.TrimSpace(settings.Region) == "" {
		return nil, errors.New("filestore: S3 bucket and region are required")
	}
	for _, endpoint := range []string{settings.Endpoint, settings.PublicEndpoint} {
		if endpoint != "" {
			if _, err := parseEndpoint(endpoint); err != nil {
				return nil, fmt.Errorf("filestore: S3 endpoint: %w", err)
			}
		}
	}
	options := []func(*config.LoadOptions) error{config.WithRegion(settings.Region)}
	if settings.AccessKeyID != "" || settings.SecretAccessKey != "" || settings.SessionToken != "" {
		if settings.AccessKeyID == "" || settings.SecretAccessKey == "" {
			return nil, errors.New("filestore: S3 static credentials require both access and secret keys")
		}
		options = append(options, config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			settings.AccessKeyID, settings.SecretAccessKey, settings.SessionToken,
		)))
	}
	cfg, err := config.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("filestore: load S3 configuration: %w", err)
	}
	clientFor := func(endpoint string) *s3.Client {
		return s3.NewFromConfig(cfg, func(options *s3.Options) {
			options.UsePathStyle = settings.PathStyle
			if endpoint != "" {
				options.BaseEndpoint = aws.String(endpoint)
			}
		})
	}
	client := clientFor(settings.Endpoint)
	presignClient := client
	if settings.PublicEndpoint != "" && settings.PublicEndpoint != settings.Endpoint {
		presignClient = clientFor(settings.PublicEndpoint)
	}
	return &S3{bucket: settings.Bucket, client: client, presign: s3.NewPresignClient(presignClient)}, nil
}

func (store *S3) Create(ctx context.Context, key string) (string, error) {
	if err := validateKey(key); err != nil {
		return "", err
	}
	res, err := store.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(store.bucket), Key: aws.String(key),
		Tagging: aws.String(pendingUploadTag), ContentType: aws.String(binaryContentType),
		ChecksumAlgorithm: types.ChecksumAlgorithmSha256,
	}, func(o *s3.Options) {
		// Create has no idempotency token. Reconcile by key before another try.
		o.RetryMaxAttempts = 1
	})
	if err != nil {
		return "", err
	}
	if aws.ToString(res.UploadId) == "" {
		return "", errors.New("filestore: S3 returned no multipart upload ID")
	}
	return *res.UploadId, nil
}

func (store *S3) ListUploads(ctx context.Context, key string) ([]string, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	var ids []string
	err := store.scanUploads(ctx, key, func(items []Source) error {
		for _, item := range items {
			if item.Key == key {
				ids = append(ids, item.MPU)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func (store *S3) scanUploads(ctx context.Context, prefix string, visit func([]Source) error) error {
	req := &s3.ListMultipartUploadsInput{Bucket: aws.String(store.bucket), Prefix: aws.String(prefix)}
	seen := make(map[[2]string]bool)
	for {
		page, err := store.client.ListMultipartUploads(ctx, req)
		if err != nil {
			return err
		}
		if aws.ToBool(page.IsTruncated) {
			// One key can have several simultaneous uploads across a page boundary.
			cursor := [2]string{aws.ToString(page.NextKeyMarker), aws.ToString(page.NextUploadIdMarker)}
			if cursor[0] == "" || seen[cursor] {
				return errors.New("filestore: non-advancing S3 multipart cursor")
			}
			seen[cursor] = true
		}
		items := make([]Source, 0, len(page.Uploads))
		for _, upload := range page.Uploads {
			if aws.ToString(upload.UploadId) != "" {
				items = append(items, Source{Key: aws.ToString(upload.Key), MPU: *upload.UploadId})
			}
		}
		if err := visit(items); err != nil || !aws.ToBool(page.IsTruncated) {
			return err
		}
		req.KeyMarker, req.UploadIdMarker = page.NextKeyMarker, page.NextUploadIdMarker
	}
}

// ScanSources lists completed objects and prefix-visible uploads. Some MinIO
// releases list MPUs only for an exact key. Reconcile known keys with ListUploads
// as well; an empty prefix response cannot establish the absence of an MPU.
func (store *S3) ScanSources(ctx context.Context, visit func([]Source) error) error {
	const prefix = "files/"
	sources := func(items []Source) error {
		filtered := items[:0]
		for _, item := range items {
			segments := strings.Split(item.Key, "/")
			if len(segments) == 5 && segments[0] == "files" && segments[3] == "source" && validateKey(item.Key) == nil {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) == 0 {
			return nil
		}
		return visit(filtered)
	}
	req := &s3.ListObjectsV2Input{Bucket: aws.String(store.bucket), Prefix: aws.String(prefix)}
	seen := make(map[string]bool)
	for {
		page, err := store.client.ListObjectsV2(ctx, req)
		if err != nil {
			return err
		}
		if aws.ToBool(page.IsTruncated) {
			cursor := aws.ToString(page.NextContinuationToken)
			if cursor == "" || seen[cursor] {
				return errors.New("filestore: non-advancing S3 object cursor")
			}
			seen[cursor] = true
		}
		items := make([]Source, 0, len(page.Contents))
		for _, obj := range page.Contents {
			items = append(items, Source{Key: aws.ToString(obj.Key)})
		}
		if err := sources(items); err != nil {
			return err
		}
		if !aws.ToBool(page.IsTruncated) {
			break
		}
		req.ContinuationToken = page.NextContinuationToken
	}
	return store.scanUploads(ctx, prefix, sources)
}

func (store *S3) PresignPart(ctx context.Context, key, mpu string, part filestorebiz.Part, ttl time.Duration) (filestorebiz.SignedRequest, error) {
	if err := validateUpload(key, mpu); err != nil {
		return filestorebiz.SignedRequest{}, err
	}
	if ttl < time.Second || ttl > UploadTTL {
		return filestorebiz.SignedRequest{}, errors.New("filestore: invalid part lifetime")
	}
	ttl = ttl.Truncate(time.Second)
	digest, err := part.Checksum()
	if err != nil {
		return filestorebiz.SignedRequest{}, err
	}
	request, err := store.presign.PresignUploadPart(ctx, &s3.UploadPartInput{
		Bucket: aws.String(store.bucket), Key: aws.String(key), UploadId: aws.String(mpu),
		PartNumber: aws.Int32(int32(part.Number)), ContentLength: aws.Int64(part.SizeBytes), ChecksumSHA256: aws.String(digest),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return filestorebiz.SignedRequest{}, fmt.Errorf("filestore: sign S3 part: %w", err)
	}
	return signedS3Request(request, map[string]string{
		"Content-Length": strconv.FormatInt(part.SizeBytes, 10), "X-Amz-Checksum-Sha256": digest,
	}, ttl)
}

func (store *S3) ListParts(ctx context.Context, key, mpu string) ([]filestorebiz.Part, error) {
	if err := validateUpload(key, mpu); err != nil {
		return nil, err
	}
	pages := s3.NewListPartsPaginator(store.client, &s3.ListPartsInput{
		Bucket: aws.String(store.bucket), Key: aws.String(key), UploadId: aws.String(mpu),
	})
	var parts []filestorebiz.Part
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, storageError(err)
		}
		for _, p := range page.Parts {
			sum, err := base64.StdEncoding.DecodeString(aws.ToString(p.ChecksumSHA256))
			number := int(aws.ToInt32(p.PartNumber))
			if err != nil || len(sum) != sha256.Size || aws.ToString(p.ETag) == "" ||
				aws.ToInt64(p.Size) <= 0 || number < 1 || number > 10000 ||
				(len(parts) > 0 && number <= parts[len(parts)-1].Number) {
				return nil, filestorebiz.ErrIntegrityMismatch
			}
			parts = append(parts, filestorebiz.Part{Number: number, SizeBytes: *p.Size, SHA256: hex.EncodeToString(sum), ETag: *p.ETag})
		}
		if aws.ToBool(page.IsTruncated) && (!pages.HasMorePages() || len(page.Parts) == 0) {
			return nil, errors.New("filestore: invalid S3 parts cursor")
		}
	}
	return parts, nil
}

func (store *S3) Complete(ctx context.Context, key, mpu string, parts []filestorebiz.Part) error {
	if err := validateUpload(key, mpu); err != nil {
		return err
	}
	if len(parts) == 0 || len(parts) > 10000 {
		return filestorebiz.ErrIntegrityMismatch
	}
	manifest := make([]types.CompletedPart, len(parts))
	for i, part := range parts {
		digest, err := part.Checksum()
		if err != nil || part.Number != i+1 || part.ETag == "" {
			return filestorebiz.ErrIntegrityMismatch
		}
		manifest[i] = types.CompletedPart{PartNumber: aws.Int32(int32(part.Number)), ETag: aws.String(part.ETag), ChecksumSHA256: aws.String(digest)}
	}
	_, err := store.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: aws.String(store.bucket), Key: aws.String(key), UploadId: aws.String(mpu),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: manifest},
		IfNoneMatch:     aws.String("*"),
	}, func(o *s3.Options) {
		// Leave ambiguous outcomes to Exists and the durable seal job.
		o.RetryMaxAttempts = 1
	})
	return storageError(err)
}

func (store *S3) Abort(ctx context.Context, key, mpu string) error {
	if err := validateUpload(key, mpu); err != nil {
		return err
	}
	_, err := store.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket: aws.String(store.bucket), Key: aws.String(key), UploadId: aws.String(mpu),
	})
	if s3ErrorCode(err) == "NoSuchUpload" {
		return nil
	}
	return err
}

func (store *S3) PresignDownload(ctx context.Context, key string) (filestorebiz.SignedRequest, error) {
	if err := validateKey(key); err != nil {
		return filestorebiz.SignedRequest{}, err
	}
	return store.signGet(ctx, key, binaryContentType, attachmentDisposition)
}

func (store *S3) PresignPreview(ctx context.Context, key, contentType string) (filestorebiz.SignedRequest, error) {
	if err := validateKey(key); err != nil {
		return filestorebiz.SignedRequest{}, err
	}
	return store.signGet(ctx, key, contentType, "inline")
}

func (store *S3) signGet(ctx context.Context, key, mime, disposition string) (filestorebiz.SignedRequest, error) {
	request, err := store.presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket:                     aws.String(store.bucket),
		Key:                        aws.String(key),
		ResponseCacheControl:       aws.String(privateNoStore),
		ResponseContentDisposition: aws.String(disposition),
		ResponseContentType:        aws.String(mime),
		ResponseContentEncoding:    aws.String("identity"),
	}, s3.WithPresignExpires(DownloadTTL))
	if err != nil {
		return filestorebiz.SignedRequest{}, fmt.Errorf("filestore: sign S3 download: %w", err)
	}
	return signedS3Request(request, nil, DownloadTTL)
}

func signedS3Request(request *v4.PresignedHTTPRequest, headers map[string]string, ttl time.Duration) (filestorebiz.SignedRequest, error) {
	endpoint, err := url.Parse(request.URL)
	if err != nil {
		return filestorebiz.SignedRequest{}, errors.New("filestore: S3 signer returned an invalid URL")
	}
	query := endpoint.Query()
	signedAt, err := time.Parse("20060102T150405Z", query.Get("X-Amz-Date"))
	if err != nil || query.Get("X-Amz-Expires") != strconv.FormatInt(int64(ttl/time.Second), 10) {
		return filestorebiz.SignedRequest{}, errors.New("filestore: S3 signer returned an unexpected expiration")
	}
	signedHeaders := strings.Split(query.Get("X-Amz-SignedHeaders"), ";")
	for name, value := range headers {
		found := false
		for _, signed := range signedHeaders {
			if strings.EqualFold(signed, name) && request.SignedHeader.Get(name) == value {
				found = true
				break
			}
		}
		if !found {
			return filestorebiz.SignedRequest{}, fmt.Errorf("filestore: S3 signer omitted required header %s", name)
		}
	}
	return filestorebiz.SignedRequest{URL: request.URL, Headers: headers, ExpiresAt: signedAt.Add(ttl)}, nil
}

func (store *S3) Exists(ctx context.Context, key string) (bool, error) {
	if err := validateKey(key); err != nil {
		return false, err
	}
	_, err := store.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(store.bucket), Key: aws.String(key),
	})
	if errors.Is(storageError(err), filestorebiz.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Verify hashes the exact bytes before removing the pending lifecycle tag.
// Multipart ETags and S3 composite checksums are not full-file SHA-256 digests.
func (store *S3) Verify(ctx context.Context, key string, size int64, sha256Hex string) (string, error) {
	if err := validateKey(key); err != nil {
		return "", err
	}
	if size <= 0 || (sha256Hex != "" && len(sha256Hex) != sha256.Size*2) {
		return "", filestorebiz.ErrIntegrityMismatch
	}
	res, err := store.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(store.bucket), Key: aws.String(key),
	}, func(o *s3.Options) {
		// This request checks the full digest itself, not the composite header.
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
	if err != nil {
		return "", storageError(err)
	}
	defer res.Body.Close()
	if res.ContentLength != nil && *res.ContentLength != size {
		return "", filestorebiz.ErrIntegrityMismatch
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(res.Body, size+1))
	if err != nil {
		return "", err
	}
	digest := hex.EncodeToString(sum.Sum(nil))
	if n != size || (sha256Hex != "" && digest != sha256Hex) {
		return "", filestorebiz.ErrIntegrityMismatch
	}
	_, err = store.client.DeleteObjectTagging(ctx, &s3.DeleteObjectTaggingInput{
		Bucket: aws.String(store.bucket), Key: aws.String(key),
	})
	return digest, storageError(err)
}

func storageError(err error) error {
	switch s3ErrorCode(err) {
	case "NotFound", "NoSuchKey", "NoSuchUpload":
		return filestorebiz.ErrNotFound
	case "BadDigest", "InvalidPart", "InvalidPartOrder", "EntityTooSmall":
		return filestorebiz.ErrIntegrityMismatch
	}
	return err
}

func (store *S3) Delete(ctx context.Context, key string) error {
	if err := validateKey(key); err != nil {
		return err
	}
	_, err := store.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(store.bucket), Key: aws.String(key)})
	if err != nil && s3ErrorCode(err) != "NoSuchKey" {
		return fmt.Errorf("filestore: delete S3 object: %w", err)
	}
	return nil
}

func s3ErrorCode(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "404":
			return "NotFound"
		default:
			return apiErr.ErrorCode()
		}
	}
	return ""
}
