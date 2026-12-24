package filestore

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
)

type DerivedCleaner interface {
	DeleteDerived(context.Context, string) error
}

type MediaStore interface {
	DerivedCleaner
	OpenSource(context.Context, string) (io.ReadCloser, error)
	PutDerived(context.Context, string, io.Reader, int64, string) error
	OpenDerived(context.Context, string, int64, int64) (io.ReadCloser, error)
	SignDerived(context.Context, string, string) (filestorebiz.SignedRequest, error)
}

var _ MediaStore = (*S3)(nil)

const (
	fileScope   = "^files/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+/"
	fileID      = "[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}"
	derivedRoot = fileScope + "derived/" + fileID + "/"
	attemptPath = "[a-z][a-z0-9-]{0,62}/[1-9][0-9]*/[a-f0-9]{32}/"
)

var (
	sourceKey     = regexp.MustCompile(fileScope + "source/" + fileID + "$")
	derivedKey    = regexp.MustCompile(derivedRoot + attemptPath + "[A-Za-z0-9][A-Za-z0-9._-]{0,95}$")
	derivedPrefix = regexp.MustCompile(derivedRoot + "(" + attemptPath + ")?$")
	errMediaKey   = errors.New("filestore: invalid media key or prefix")
)

// Previews open in the page. Export files are downloads.
var derivedTypes = map[string]struct {
	mime     string
	download bool
}{
	".png":  {mime: "image/png"},
	".mp4":  {mime: "video/mp4"},
	".m4a":  {mime: "audio/mp4"},
	".csv":  {mime: "text/csv; charset=utf-8", download: true},
	".xlsx": {mime: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", download: true},
}

// DerivedPrefix is the place of every file derived from one source.
func DerivedPrefix(tenant, project, id string) string {
	encode := base64.RawURLEncoding.EncodeToString
	return "files/" + encode([]byte(tenant)) + "/" + encode([]byte(project)) + "/derived/" + id + "/"
}

func (s *S3) OpenSource(ctx context.Context, key string) (io.ReadCloser, error) {
	if len(key) > 1024 || !sourceKey.MatchString(key) {
		return nil, errMediaKey
	}
	res, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key}, func(o *s3.Options) {
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
	if err != nil {
		return nil, storageError(err)
	}
	return res.Body, nil
}

// Refuse a backend that ignores Range or truncates the requested frame window.
func (s *S3) OpenDerived(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	if len(key) > 1024 || !derivedKey.MatchString(key) {
		return nil, errMediaKey
	}
	if offset < 0 || length <= 0 || offset > math.MaxInt64-length {
		return nil, filestorebiz.ErrIntegrityMismatch
	}
	span := fmt.Sprintf("%d-%d", offset, offset+length-1)
	res, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key, Range: aws.String("bytes=" + span)})
	if err != nil {
		return nil, storageError(err)
	}
	total, ok := strings.CutPrefix(aws.ToString(res.ContentRange), "bytes "+span+"/")
	size, e := strconv.ParseInt(total, 10, 64)
	if !ok || e != nil || size < offset+length || aws.ToInt64(res.ContentLength) != length {
		res.Body.Close()
		return nil, filestorebiz.ErrIntegrityMismatch
	}
	return res.Body, nil
}

// Retain the final chunk until both the exact length and digest are known.
// Neither an untrusted oversized stream nor a short body can finalize a PUT.
type checkedStream struct {
	src  io.Reader
	left int64
	sum  hash.Hash
	sha  string
}

func (b *checkedStream) Read(p []byte) (int, error) {
	if b.left == 0 {
		return 0, io.EOF
	}
	n, err := b.src.Read(p[:min(int64(len(p)), b.left)])
	if err != nil && err != io.EOF {
		return 0, err
	}
	b.left -= int64(n)
	b.sum.Write(p[:n])
	if b.left == 0 {
		if err == nil {
			var extra [1]byte
			_, err = io.ReadFull(b.src, extra[:])
		}
		if err != io.EOF || hex.EncodeToString(b.sum.Sum(nil)) != b.sha {
			return 0, filestorebiz.ErrIntegrityMismatch
		}
	} else if err == io.EOF {
		return 0, filestorebiz.ErrIntegrityMismatch
	}
	return n, err
}

func (s *S3) PutDerived(ctx context.Context, key string, src io.Reader, size int64, sha string) error {
	if len(key) > 1024 || !derivedKey.MatchString(key) {
		return errMediaKey
	}
	digest, err := (filestorebiz.Part{Number: 1, SizeBytes: size, SHA256: sha}).Checksum()
	if err != nil || src == nil {
		return filestorebiz.ErrIntegrityMismatch
	}
	body := &checkedStream{src, size, sha256.New(), sha}
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &s.bucket, Key: &key, Body: body, ContentLength: &size, ChecksumSHA256: &digest,
		IfNoneMatch: aws.String("*"), ContentType: aws.String(binaryContentType),
	}, func(o *s3.Options) {
		o.RetryMaxAttempts = 1
		o.APIOptions = append(o.APIOptions, v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware)
	})
	if s3ErrorCode(err) != "PreconditionFailed" {
		return storageError(err)
	}
	// A replay may acknowledge the same immutable content, never replace it.
	info, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key, ChecksumMode: types.ChecksumModeEnabled})
	if err != nil {
		return storageError(err)
	}
	if aws.ToInt64(info.ContentLength) != size || aws.ToString(info.ChecksumSHA256) != digest {
		return filestorebiz.ErrIntegrityMismatch
	}
	return nil
}

func (s *S3) SignDerived(ctx context.Context, key, mime string) (filestorebiz.SignedRequest, error) {
	if len(key) > 1024 || !derivedKey.MatchString(key) {
		return filestorebiz.SignedRequest{}, errMediaKey
	}
	want := derivedTypes[path.Ext(key)]
	if mime == "" || want.mime != mime {
		return filestorebiz.SignedRequest{}, errMediaKey
	}
	disposition := "inline"
	if want.download {
		disposition = `attachment; filename="` + path.Base(key) + `"`
	}
	return s.signGet(ctx, key, mime, disposition)
}

// Always re-list the first page after deletion. A stale page is a failure,
// not evidence that a refund can be issued.
func (s *S3) DeleteDerived(ctx context.Context, prefix string) error {
	if len(prefix) > 1024 || !derivedPrefix.MatchString(prefix) {
		return errMediaKey
	}
	var previous string
	for {
		page, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: &prefix})
		if err != nil {
			return err
		}
		if len(page.Contents) == 0 {
			if aws.ToBool(page.IsTruncated) {
				return errors.New("filestore: incomplete derived inventory")
			}
			return nil
		}
		first := aws.ToString(page.Contents[0].Key)
		if first == previous {
			return errors.New("filestore: derived deletion not yet visible")
		}
		previous = first
		for _, entry := range page.Contents {
			key := aws.ToString(entry.Key)
			if !strings.HasPrefix(key, prefix) || !derivedKey.MatchString(key) {
				return errMediaKey
			}
			if err := s.Delete(ctx, key); err != nil {
				return err
			}
		}
	}
}
