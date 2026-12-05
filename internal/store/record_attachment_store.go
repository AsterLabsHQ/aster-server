package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"ones.local/backend/internal/authzsql"
)

const MaxWorkItemAttachmentBytes = 10 << 20
const maxProjectAttachmentBytes = 250 << 20

type WorkItemAttachment struct {
	ID        string    `json:"id"`
	FileName  string    `json:"fileName"`
	SizeBytes int64     `json:"sizeBytes"`
	SHA256    string    `json:"sha256"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func (s *Store) UploadWorkItemAttachment(ctx context.Context, actor Principal, projectID, fileName string, content []byte) (WorkItemAttachment, error) {
	if !validAttachmentFilename(fileName) {
		return WorkItemAttachment{}, invalid("invalid_attachment_filename", "附件文件名无效或超过 255 个 UTF-8 字节")
	}
	if len(content) == 0 {
		return WorkItemAttachment{}, invalid("invalid_attachment_size", "附件不能为空")
	}
	if len(content) > MaxWorkItemAttachmentBytes {
		return WorkItemAttachment{}, &Error{Code: "attachment_too_large", Message: "单个附件最多 10 MiB", Status: 413}
	}
	digest := sha256.Sum256(content)
	result := WorkItemAttachment{ID: uuid.NewString(), FileName: fileName, SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(digest[:])}
	// All uploaders take the existing project write lock before checking
	// committed usage. A writer that waited for the lock needs a fresh snapshot.
	options := &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	err := s.writeProjectWithTenantGuardOptions(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, false, options, func(tx *sql.Tx, _ int64) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_attachments WHERE tenant_id = $1 AND project_id = $2
			AND record_id IS NULL AND expires_at <= statement_timestamp()`, actor.TenantID, projectID); err != nil {
			return err
		}
		var used int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(size_bytes), 0) FROM project_attachments
			WHERE tenant_id = $1 AND project_id = $2`, actor.TenantID, projectID).Scan(&used); err != nil {
			return err
		}
		if result.SizeBytes > maxProjectAttachmentBytes-used {
			return conflict("attachment_quota_exceeded", "项目附件剩余容量不足")
		}
		return tx.QueryRowContext(ctx, `INSERT INTO project_attachments
			(tenant_id, project_id, id, file_name, size_bytes, sha256, content, uploader_member_id, uploader_installation_id, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''), statement_timestamp() + interval '24 hours')
			RETURNING expires_at`, actor.TenantID, projectID, result.ID, fileName, result.SizeBytes, digest[:], content,
			actor.MemberID, actor.InstallationID).Scan(&result.ExpiresAt)
	})
	if err != nil {
		return WorkItemAttachment{}, err
	}
	result.ExpiresAt = result.ExpiresAt.UTC()
	return result, nil
}

func (s *Store) DownloadWorkItemAttachment(ctx context.Context, actor Principal, projectID, recordID, attachmentID string) (WorkItemAttachment, []byte, error) {
	if !ValidWorkItemID(recordID) || !configIdentifier.MatchString(attachmentID) {
		return WorkItemAttachment{}, nil, invalid("invalid_identifier", "工作项或附件标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return WorkItemAttachment{}, nil, err
	}
	defer tx.Rollback()
	access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_attachment.download")
	if err != nil {
		return WorkItemAttachment{}, nil, err
	}
	if revision == 0 {
		return WorkItemAttachment{}, nil, conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	var result WorkItemAttachment
	var digest, content []byte
	err = tx.QueryRowContext(ctx, `SELECT attachment.id, attachment.file_name, attachment.size_bytes,
		attachment.sha256, attachment.expires_at, attachment.content
		FROM project_attachments attachment
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = (attachment.tenant_id, attachment.project_id, attachment.record_id)
		JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id, field.id)
			= (r.tenant_id, r.project_id, r.type_id, attachment.field_id)
		WHERE (attachment.tenant_id, attachment.project_id, attachment.id) = ($1, $2, $5)
			AND r.id = $6 AND field.kind = 'attachment'
			AND jsonb_typeof(r.attributes->field.id) = 'array' AND (r.attributes->field.id) ? attachment.id
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+` AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4)),
		actor.TenantID, projectID, access.memberID(), access.admin, attachmentID, recordID).
		Scan(&result.ID, &result.FileName, &result.SizeBytes, &digest, &result.ExpiresAt, &content)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkItemAttachment{}, nil, missing("attachment_not_found", "附件不存在或无法访问")
	}
	if err != nil {
		return WorkItemAttachment{}, nil, err
	}
	if err := tx.Commit(); err != nil {
		return WorkItemAttachment{}, nil, err
	}
	result.SHA256 = hex.EncodeToString(digest)
	result.ExpiresAt = result.ExpiresAt.UTC()
	return result, content, nil
}

func validAttachmentFilename(name string) bool {
	trimmed := strings.TrimSpace(name)
	return len(name) <= 255 && utf8.ValidString(name) && trimmed != "" && trimmed != "." && trimmed != ".." &&
		!strings.ContainsAny(name, `/\`) && !strings.ContainsFunc(name, unicode.IsControl)
}
