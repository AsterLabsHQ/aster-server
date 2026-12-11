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
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

const (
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

var (
	_ Store    = (*S3)(nil)
	_ Importer = (*S3)(nil)
)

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

func (store *S3) putInput(key string, want Object, headers map[string]string) *s3.PutObjectInput {
	return &s3.PutObjectInput{
		Bucket:         aws.String(store.bucket),
		Key:            aws.String(key),
		ContentLength:  aws.Int64(want.SizeBytes),
		ContentType:    aws.String(headers["Content-Type"]),
		ChecksumSHA256: aws.String(headers["X-Amz-Checksum-Sha256"]),
		IfNoneMatch:    aws.String(headers["If-None-Match"]),
	}
}

func (store *S3) PresignUpload(ctx context.Context, key string, want Object) (SignedRequest, error) {
	if err := validateUpload(key, want); err != nil {
		return SignedRequest{}, err
	}
	headers := uploadHeaders(want)
	// A PUT admitted just before expiry can finish after both database sweeps.
	// The bucket's tag-filtered lifecycle rule will still remove that object.
	headers["X-Amz-Tagging"] = pendingUploadTag
	input := store.putInput(key, want, headers)
	input.Tagging = aws.String(pendingUploadTag)
	request, err := store.presign.PresignPutObject(ctx, input, s3.WithPresignExpires(UploadTTL))
	if err != nil {
		return SignedRequest{}, fmt.Errorf("filestore: sign S3 upload: %w", err)
	}
	return signedS3Request(request, headers, UploadTTL)
}

func (store *S3) PresignDownload(ctx context.Context, key string) (SignedRequest, error) {
	if err := validateKey(key); err != nil {
		return SignedRequest{}, err
	}
	request, err := store.presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket:                     aws.String(store.bucket),
		Key:                        aws.String(key),
		ResponseCacheControl:       aws.String(privateNoStore),
		ResponseContentDisposition: aws.String(attachmentDisposition),
		ResponseContentEncoding:    aws.String("identity"),
	}, s3.WithPresignExpires(DownloadTTL))
	if err != nil {
		return SignedRequest{}, fmt.Errorf("filestore: sign S3 download: %w", err)
	}
	return signedS3Request(request, nil, DownloadTTL)
}

func signedS3Request(request *v4.PresignedHTTPRequest, headers map[string]string, ttl time.Duration) (SignedRequest, error) {
	endpoint, err := url.Parse(request.URL)
	if err != nil {
		return SignedRequest{}, errors.New("filestore: S3 signer returned an invalid URL")
	}
	query := endpoint.Query()
	signedAt, err := time.Parse("20060102T150405Z", query.Get("X-Amz-Date"))
	if err != nil || query.Get("X-Amz-Expires") != strconv.FormatInt(int64(ttl/time.Second), 10) {
		return SignedRequest{}, errors.New("filestore: S3 signer returned an unexpected expiration")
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
			return SignedRequest{}, fmt.Errorf("filestore: S3 signer omitted required header %s", name)
		}
	}
	return SignedRequest{URL: request.URL, Headers: headers, ExpiresAt: signedAt.Add(ttl)}, nil
}

func (store *S3) Stat(ctx context.Context, key string) (Object, error) {
	if err := validateKey(key); err != nil {
		return Object{}, err
	}
	result, err := store.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket:       aws.String(store.bucket),
		Key:          aws.String(key),
		ChecksumMode: types.ChecksumModeEnabled,
	})
	if err != nil {
		switch s3ErrorCode(err) {
		case "NotFound", "NoSuchKey":
			return Object{}, ErrNotFound
		}
		return Object{}, fmt.Errorf("filestore: inspect S3 object: %w", err)
	}
	// This is the provider-verified checksum, never user-defined x-amz-meta-*
	// headers or ETag. Multipart composite checksums cannot validate this payload.
	if result.ChecksumType == types.ChecksumTypeComposite {
		return Object{}, ErrIntegrityMismatch
	}
	digest, err := base64.StdEncoding.DecodeString(aws.ToString(result.ChecksumSHA256))
	if err != nil || len(digest) != sha256.Size {
		return Object{}, ErrIntegrityMismatch
	}
	object := Object{
		SizeBytes:   aws.ToInt64(result.ContentLength),
		ContentType: aws.ToString(result.ContentType),
		SHA256:      hex.EncodeToString(digest),
	}
	if err := validateObject(object); err != nil {
		return Object{}, err
	}
	return object, nil
}

func (store *S3) RetainUpload(ctx context.Context, key string) error {
	if err := validateKey(key); err != nil {
		return err
	}
	_, err := store.client.DeleteObjectTagging(ctx, &s3.DeleteObjectTaggingInput{
		Bucket: aws.String(store.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("filestore: retain S3 upload: %w", err)
	}
	return nil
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

func (store *S3) Import(ctx context.Context, key string, want Object, body io.Reader) error {
	if err := validateUpload(key, want); err != nil {
		return err
	}
	input := store.putInput(key, want, uploadHeaders(want))
	input.Body = body
	// The explicit SHA-256 header still verifies the streamed body. Unsigned
	// payload mode avoids seeking solely to build the separate SigV4 hash.
	if _, err := store.client.PutObject(ctx, input, s3.WithAPIOptions(v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware)); err != nil {
		switch s3ErrorCode(err) {
		case "PreconditionFailed":
			return checkExisting(ctx, store, key, want)
		case "ConditionalRequestConflict":
			// A concurrent conditional write can report 409 instead of 412.
			// Accept an exact match; otherwise let the caller retry the import.
			if verifyErr := checkExisting(ctx, store, key, want); !errors.Is(verifyErr, ErrNotFound) {
				return verifyErr
			}
		case "BadDigest", "InvalidDigest", "IncompleteBody":
			return ErrIntegrityMismatch
		}
		return fmt.Errorf("filestore: import S3 object: %w", err)
	}
	return checkExisting(ctx, store, key, want)
}

func s3ErrorCode(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "404":
			return "NotFound"
		case "412":
			return "PreconditionFailed"
		default:
			return apiErr.ErrorCode()
		}
	}
	return ""
}
