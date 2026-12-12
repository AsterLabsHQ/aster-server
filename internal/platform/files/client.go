// Package files owns verified multipart uploads, immutable files and quota accounting.
// Callers supply a transaction boundary that checks live project authorization.
package files

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/filestore"
)

type Limits struct {
	MaxBytes, ProjectBytes, DerivedBytes int64
	UploadTTL                            time.Duration
	VerifyMinBytesPerSecond              int64
}

func (l Limits) Defaults() Limits {
	if l.MaxBytes == 0 {
		l.MaxBytes = 20 << 30
	}
	if l.ProjectBytes == 0 {
		l.ProjectBytes = 100 << 30
	}
	if l.DerivedBytes == 0 {
		l.DerivedBytes = 50 << 30
	}
	if l.UploadTTL == 0 {
		l.UploadTTL = 24 * time.Hour
	}
	if l.VerifyMinBytesPerSecond == 0 {
		l.VerifyMinBytesPerSecond = 10 << 20
	}
	return l
}

type Client struct {
	Store                                 filestore.Store
	Limits                                Limits
	Tenant, Project, Member, Installation string
	Write                                 func(context.Context, func(*sql.Tx) error) error
	Grant                                 func(context.Context, *sql.Tx) (int64, error)
}

type CreateInput struct {
	FileName  string `json:"fileName"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
}
type Upload struct {
	ID           string           `json:"id"`
	State        string           `json:"state"`
	FileName     string           `json:"fileName"`
	SizeBytes    int64            `json:"sizeBytes"`
	SHA256       string           `json:"sha256"`
	PartBytes    int64            `json:"partBytes"`
	ExpiresAt    time.Time        `json:"expiresAt"`
	Parts        []filestore.Part `json:"parts,omitempty"`
	MissingParts []int            `json:"missingParts,omitempty"`
	FailureCode  string           `json:"failureCode,omitempty"`
}
type PartInput struct {
	Number int    `json:"number"`
	SHA256 string `json:"sha256"`
}
type SignedPart struct {
	Number int                     `json:"number"`
	Upload filestore.SignedRequest `json:"upload"`
}
type CompletedPart struct {
	Number int    `json:"number"`
	ETag   string `json:"etag"`
}

type session struct {
	Upload
	key, mpu string
	hashes   map[int]string
	sealed   []filestore.Part
}

func unavailable(err error) error {
	return errs.New(503, "multipart_unavailable", "文件存储暂不可用").WithCause(err)
}
func conflict() error {
	return errs.Conflict("upload_state_conflict", "上传状态已变化或已过期")
}
func missing() error { return errs.NotFound("upload_not_found", "上传会话不存在") }
func invalidParts() error {
	return errs.Invalid("invalid_file_parts", "分片编号、校验值或清单无效")
}
func validDigest(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// Limit the manifest to the S3 part count, increasing part size for large deployments.
func (c Client) validate(input CreateInput, key string) (int64, error) {
	if strings.TrimSpace(key) == "" || len(key) > 128 || strings.ContainsFunc(key, unicode.IsControl) {
		return 0, errs.Invalid("invalid_idempotency_key", "须提供有效幂等键")
	}
	name := strings.TrimSpace(input.FileName)
	if len(input.FileName) > 255 || !utf8.ValidString(input.FileName) || name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, "/\\") || strings.ContainsFunc(name, unicode.IsControl) || name != input.FileName {
		return 0, errs.Invalid("invalid_file_name", "文件名必须为有效的单段名称")
	}
	if input.SizeBytes <= 0 {
		return 0, errs.Invalid("invalid_file_size", "文件不能为空")
	}
	if input.SizeBytes > 10000*(1<<30) {
		return 0, errs.PayloadTooLarge("file_too_large", "文件超过存储分片上限")
	}
	if !validDigest(input.SHA256) {
		return 0, errs.Invalid("invalid_file_sha256", "需要小写十六进制 SHA-256")
	}
	size := int64(16 << 20)
	for size*10000 < input.SizeBytes {
		size *= 2
	}
	return size, nil
}

func (c Client) authorized(ctx context.Context, f func(*sql.Tx, int64) error) error {
	if c.Store == nil {
		return unavailable(nil)
	}
	return c.Write(ctx, func(tx *sql.Tx) error {
		var grant int64
		if (c.Member == "") == (c.Installation == "") {
			return missing()
		}
		if c.Installation != "" {
			if c.Grant == nil {
				return missing()
			}
			n, err := c.Grant(ctx, tx)
			if errors.Is(err, sql.ErrNoRows) {
				return missing()
			}
			if err != nil {
				return err
			}
			if n <= 0 {
				return missing()
			}
			grant = n
		}
		return f(tx, grant)
	})
}

func (c Client) Create(ctx context.Context, input CreateInput, key string) (Upload, error) {
	partBytes, err := c.validate(input, key)
	if err != nil {
		return Upload{}, err
	}
	var u Upload
	err = c.authorized(ctx, func(tx *sql.Tx, grant int64) error {
		if err := LockQuotaTx(ctx, tx, c.Tenant, c.Project); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT id,state,original_name,size_bytes,encode(sha256,'hex'),part_bytes,expires_at,COALESCE(failure_code,'')
 FROM file_uploads WHERE tenant_id=$1 AND project_id=$2 AND member_id IS NOT DISTINCT FROM NULLIF($3,'')
 AND installation_id IS NOT DISTINCT FROM NULLIF($4,'') AND authorization_id IS NOT DISTINCT FROM NULLIF($5::bigint,0)
 AND idempotency_key=$6`, c.Tenant, c.Project, c.Member, c.Installation, grant, key).
			Scan(&u.ID, &u.State, &u.FileName, &u.SizeBytes, &u.SHA256, &u.PartBytes, &u.ExpiresAt, &u.FailureCode)
		if err == nil {
			if u.FileName != input.FileName || u.SizeBytes != input.SizeBytes || u.SHA256 != input.SHA256 {
				return errs.Conflict("idempotency_conflict", "幂等键已用于不同的文件")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if input.SizeBytes > c.Limits.Defaults().MaxBytes {
			return errs.PayloadTooLarge("file_too_large", "文件超过部署上限")
		}
		var active, owned, pending int
		err = tx.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE state<>'verified'),
 count(*) FILTER(WHERE state<>'verified' AND (member_id=$3 OR installation_id=$4)),count(*)
 FROM file_uploads WHERE tenant_id=$1 AND project_id=$2 AND state NOT IN ('committed','discarded','discarding')`,
			c.Tenant, c.Project, c.Member, c.Installation).Scan(&active, &owned, &pending)
		if err != nil {
			return err
		}
		if active >= 200 || owned >= 20 || pending >= 5000 {
			return errs.TooManyRequests("upload_limit", "上传会话数量已达上限")
		}
		result, err := tx.ExecContext(ctx, `UPDATE file_quotas SET reserved_bytes=reserved_bytes+$3
 WHERE tenant_id=$1 AND project_id=$2 AND $3::bigint <= $4::bigint-used_bytes-reserved_bytes`,
			c.Tenant, c.Project, input.SizeBytes, c.Limits.Defaults().ProjectBytes)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errs.Conflict("quota_exceeded", "项目存储配额不足")
		}
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		u = Upload{ID: id.String(), State: "opening", FileName: input.FileName, SizeBytes: input.SizeBytes, SHA256: input.SHA256, PartBytes: partBytes}
		encode := base64.RawURLEncoding.EncodeToString
		objectKey := "files/" + encode([]byte(c.Tenant)) + "/" + encode([]byte(c.Project)) + "/source/" + u.ID
		return tx.QueryRowContext(ctx, `INSERT INTO file_uploads
 (tenant_id,project_id,id,member_id,installation_id,authorization_id,idempotency_key,original_name,object_key,size_bytes,sha256,part_bytes,state,expires_at)
 VALUES($1,$2,$3,NULLIF($4,''),NULLIF($5,''),NULLIF($6::bigint,0),$7,$8,$9,$10,decode($11,'hex'),$12,'opening',
 now()+$13::bigint*interval '1 microsecond') RETURNING expires_at`,
			c.Tenant, c.Project, u.ID, c.Member, c.Installation, grant, key, u.FileName, objectKey, u.SizeBytes, u.SHA256, u.PartBytes,
			c.Limits.Defaults().UploadTTL.Microseconds()).Scan(&u.ExpiresAt)
	})
	return u, err
}

func (c Client) load(ctx context.Context, id string, f func(*sql.Tx, *session) error) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 7 || parsed.String() != id {
		return errs.Invalid("invalid_upload_id", "上传标识无效")
	}
	return c.authorized(ctx, func(tx *sql.Tx, grant int64) error {
		var s session
		var hashes, parts []byte
		err := tx.QueryRowContext(ctx, `SELECT id,state,original_name,size_bytes,encode(sha256,'hex'),part_bytes,expires_at,
 COALESCE(failure_code,''),object_key,COALESCE(mpu_id,''),part_hashes,COALESCE(sealed_parts,'[]')
 FROM file_uploads WHERE tenant_id=$1 AND project_id=$2 AND id=$3
 AND member_id IS NOT DISTINCT FROM NULLIF($4,'') AND installation_id IS NOT DISTINCT FROM NULLIF($5,'')
 AND authorization_id IS NOT DISTINCT FROM NULLIF($6::bigint,0) FOR UPDATE`, c.Tenant, c.Project, id, c.Member, c.Installation, grant).
			Scan(&s.ID, &s.State, &s.FileName, &s.SizeBytes, &s.SHA256, &s.PartBytes, &s.ExpiresAt, &s.FailureCode, &s.key, &s.mpu, &hashes, &parts)
		if errors.Is(err, sql.ErrNoRows) {
			return missing()
		}
		if err != nil {
			return err
		}
		if err = json.Unmarshal(hashes, &s.hashes); err != nil {
			return err
		}
		if err = json.Unmarshal(parts, &s.sealed); err != nil {
			return err
		}
		return f(tx, &s)
	})
}

func (s *session) size(n int) int64 {
	if n <= 0 || int64(n) > (s.SizeBytes-1)/s.PartBytes+1 {
		return 0
	}
	return min(s.PartBytes, s.SizeBytes-int64(n-1)*s.PartBytes)
}
func (c Client) Get(ctx context.Context, id string) (Upload, error) {
	var s session
	err := c.load(ctx, id, func(_ *sql.Tx, v *session) error { s = *v; return nil })
	if err != nil {
		return Upload{}, err
	}
	if s.State == "uploading" && time.Now().Before(s.ExpiresAt) {
		parts, err := c.list(ctx, &s)
		if err != nil {
			return Upload{}, err
		}
		if s.State != "uploading" || !time.Now().Before(s.ExpiresAt) {
			return s.Upload, nil
		}
		s.Parts = parts
		for n, i := 1, 0; s.size(n) > 0; n++ {
			if i < len(parts) && parts[i].Number == n {
				i++
			} else {
				s.MissingParts = append(s.MissingParts, n)
			}
		}
	}
	return s.Upload, nil
}

func (c Client) Sign(ctx context.Context, id string, in []PartInput) ([]SignedPart, error) {
	if len(in) == 0 || len(in) > 16 {
		return nil, invalidParts()
	}
	var s session
	var request []filestore.Part
	err := c.load(ctx, id, func(tx *sql.Tx, v *session) error {
		s = *v
		if s.State != "uploading" || !time.Now().Before(s.ExpiresAt) {
			return conflict()
		}
		seen := make(map[int]bool, len(in))
		for _, p := range in {
			size := s.size(p.Number)
			if size == 0 || seen[p.Number] || !validDigest(p.SHA256) {
				return invalidParts()
			}
			if prev, ok := s.hashes[p.Number]; ok && prev != p.SHA256 {
				return conflict()
			}
			seen[p.Number] = true
			s.hashes[p.Number] = p.SHA256
			request = append(request, filestore.Part{Number: p.Number, SizeBytes: size, SHA256: p.SHA256})
		}
		data, err := json.Marshal(s.hashes)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE file_uploads SET part_hashes=$4,revision=revision+1 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, c.Tenant, c.Project, id, data)
		return err
	})
	if err != nil {
		return nil, err
	}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out := make([]SignedPart, 0, len(in))
	for _, p := range request {
		ttl := min(filestore.UploadTTL, time.Until(s.ExpiresAt).Truncate(time.Second))
		if ttl < time.Second {
			return nil, conflict()
		}
		signed, err := c.Store.PresignPart(bounded, s.key, s.mpu, p, ttl)
		if err != nil {
			return nil, unavailable(err)
		}
		out = append(out, SignedPart{Number: p.Number, Upload: signed})
	}
	return out, nil
}

func (c Client) list(ctx context.Context, s *session) ([]filestore.Part, error) {
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	parts, err := c.Store.ListParts(bounded, s.key, s.mpu)
	// A concurrently signed part can reach storage during ListParts. Recheck
	// live access, the session state and all pinned hashes after that I/O.
	if e := c.load(ctx, s.ID, func(_ *sql.Tx, current *session) error {
		*s = *current
		return nil
	}); e != nil {
		return nil, e
	}
	if s.State != "uploading" || !time.Now().Before(s.ExpiresAt) {
		return nil, nil
	}
	if errors.Is(err, filestore.ErrNotFound) {
		return nil, conflict()
	}
	if err != nil {
		return nil, unavailable(err)
	}
	for i, p := range parts {
		if (i > 0 && parts[i-1].Number >= p.Number) || s.size(p.Number) == 0 || s.size(p.Number) != p.SizeBytes || p.ETag == "" || s.hashes[p.Number] == "" ||
			(p.SHA256 != "" && s.hashes[p.Number] != p.SHA256) {
			return nil, invalidParts()
		}
		parts[i].SHA256 = s.hashes[p.Number]
	}
	return parts, nil
}

func (c Client) Complete(ctx context.Context, id string, in []CompletedPart) (Upload, error) {
	var s session
	if len(in) == 0 || len(in) > 10000 {
		return Upload{}, invalidParts()
	}
	match := func(parts []filestore.Part) bool {
		return len(parts) == len(in) && slices.EqualFunc(in, parts, func(want CompletedPart, part filestore.Part) bool {
			return want.Number == part.Number && want.ETag == part.ETag
		})
	}
	for i, p := range in {
		if p.Number != i+1 || p.ETag == "" {
			return Upload{}, invalidParts()
		}
	}
	check := func(_ *sql.Tx, v *session) error {
		s = *v
		if len(s.sealed) > 0 && match(s.sealed) {
			return nil
		}
		if s.State != "uploading" || !time.Now().Before(s.ExpiresAt) {
			return conflict()
		}
		if int64(len(in)) != (s.SizeBytes-1)/s.PartBytes+1 {
			return invalidParts()
		}
		return nil
	}
	if err := c.load(ctx, id, check); err != nil {
		return Upload{}, err
	}
	if s.State != "uploading" {
		return s.Upload, nil
	}
	parts, err := c.list(ctx, &s)
	if err != nil {
		return Upload{}, err
	}
	if s.State != "uploading" || !time.Now().Before(s.ExpiresAt) {
		return s.Upload, check(nil, &s)
	}
	if !match(parts) {
		return Upload{}, invalidParts()
	}
	data, err := json.Marshal(parts)
	if err != nil {
		return Upload{}, err
	}
	err = c.load(ctx, id, func(tx *sql.Tx, v *session) error {
		if err := check(tx, v); err != nil {
			return err
		}
		if s.State != "uploading" {
			return nil
		}
		s.State = "sealing"
		_, err := tx.ExecContext(ctx, `UPDATE file_uploads SET sealed_parts=$4,state='sealing',stage_due_at=clock_timestamp(),revision=revision+1
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, c.Tenant, c.Project, id, data)
		return err
	})
	return s.Upload, err
}

func (c Client) Cancel(ctx context.Context, id string) error {
	return c.load(ctx, id, func(tx *sql.Tx, s *session) error {
		switch s.State {
		case "committed":
			return conflict()
		case "discarding", "discarded":
			return nil
		}
		return discardTx(ctx, tx, c.Tenant, c.Project, id, "canceled", "")
	})
}
