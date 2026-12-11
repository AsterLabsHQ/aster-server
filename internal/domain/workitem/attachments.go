package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/filestore"
	"ones.local/backend/internal/workitemkit"
)

const attachmentStorageTimeout = 5 * time.Second

const stagedRecordAttachmentClaimableSQL = `record_id IS NULL AND confirmed_at IS NOT NULL AND expires_at > clock_timestamp()
	AND (uploader_member_id = NULLIF($6, '') OR uploader_installation_id = NULLIF($7, ''))`

const claimRecordAttachmentsSQL = `WITH newly_claimed AS (
	UPDATE project_attachments SET record_id = $3, field_id = $4, recycle_at = NULL
	WHERE (tenant_id, project_id) = ($1, $2) AND id = ANY($5::text[]) AND ` + stagedRecordAttachmentClaimableSQL + `
	RETURNING id
)
SELECT (SELECT count(*) FROM newly_claimed) + (SELECT count(*) FROM project_attachments
	WHERE (tenant_id, project_id, record_id, field_id) = ($1, $2, $3, $4) AND detached_at IS NULL AND id = ANY($5::text[]))`

func lockStagedRecordAttachments(ctx context.Context, tx *sql.Tx, tenantID, projectID string, ids []string, memberID, installationID string) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM project_attachments
		WHERE (tenant_id, project_id) = ($1, $2) AND id = ANY($3::text[])
		AND record_id IS NULL AND confirmed_at IS NOT NULL AND expires_at > clock_timestamp()
		AND (uploader_member_id = NULLIF($4, '') OR uploader_installation_id = NULLIF($5, ''))
		ORDER BY id FOR UPDATE`, tenantID, projectID, ids, memberID, installationID)
	_, err = scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	return err
}

type attachmentClaimWriter struct{}

// ClaimRecordAttachmentsTx replaces the field's active bindings. It can claim
// a confirmed upload owned by the actor or retain a binding to the same field.
func ClaimRecordAttachmentsTx(ctx context.Context, tx *sql.Tx, input workitemkit.AttachmentClaimInput) error {
	if len(input.AttachmentIDs) != 0 {
		var valid int
		if err := tx.QueryRowContext(ctx, claimRecordAttachmentsSQL,
			input.TenantID, input.ProjectID, input.RecordID, input.FieldID,
			input.AttachmentIDs, input.MemberID, input.InstallationID).Scan(&valid); err != nil {
			return err
		}
		if valid != len(input.AttachmentIDs) {
			return invalidAttachmentReference()
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE project_attachments SET detached_at = statement_timestamp(),
		recycle_at = GREATEST(upload_expires_at, statement_timestamp() + make_interval(secs => $6))
		WHERE (tenant_id, project_id, record_id, field_id) = ($1, $2, $3, $4) AND detached_at IS NULL
			AND NOT (id = ANY(COALESCE($5::text[], ARRAY[]::text[])))`,
		input.TenantID, input.ProjectID, input.RecordID, input.FieldID, input.AttachmentIDs, filestore.DownloadTTL.Seconds())
	return err
}

func (attachmentClaimWriter) ClaimRecordAttachments(ctx context.Context, tx *sql.Tx, input workitemkit.AttachmentClaimInput) error {
	return ClaimRecordAttachmentsTx(ctx, tx, input)
}

// WorkItemAttachmentUploadInput describes a file before the client sends its bytes.
type WorkItemAttachmentUploadInput struct {
	FileName    string `json:"fileName"`
	ContentType string `json:"contentType"`
	SizeBytes   int64  `json:"sizeBytes"`
	SHA256      string `json:"sha256"`
}

// WorkItemAttachmentUpload contains the reservation and its direct PUT capability.
type WorkItemAttachmentUpload struct {
	Attachment WorkItemAttachment      `json:"attachment"`
	Upload     filestore.SignedRequest `json:"upload"`
}

// WorkItemAttachmentDownload contains the accessible metadata and short-lived GET capability.
type WorkItemAttachmentDownload struct {
	Attachment WorkItemAttachment      `json:"attachment"`
	Download   filestore.SignedRequest `json:"download"`
}

func validateAttachmentUpload(input WorkItemAttachmentUploadInput) (filestore.Object, []byte, error) {
	if !validAttachmentFilename(input.FileName) {
		return filestore.Object{}, nil, invalid("invalid_attachment_filename", "附件文件名无效或超过 255 个 UTF-8 字节")
	}
	if input.SizeBytes <= 0 {
		return filestore.Object{}, nil, invalid("invalid_attachment_size", "附件不能为空")
	}
	if input.SizeBytes > MaxWorkItemAttachmentBytes {
		return filestore.Object{}, nil, errs.PayloadTooLarge("attachment_too_large", "单个附件最多 10 MiB")
	}
	mediaType, params, err := mime.ParseMediaType(input.ContentType)
	if err != nil || len(input.ContentType) > 255 || !strings.Contains(mediaType, "/") ||
		strings.ContainsFunc(input.ContentType, unicode.IsControl) {
		return filestore.Object{}, nil, invalid("invalid_attachment_content_type", "附件内容类型无效")
	}
	contentType := mime.FormatMediaType(mediaType, params)
	if contentType == "" || len(contentType) > 255 {
		return filestore.Object{}, nil, invalid("invalid_attachment_content_type", "附件内容类型无效")
	}
	if len(input.SHA256) != sha256.Size*2 {
		return filestore.Object{}, nil, invalid("invalid_attachment_sha256", "附件 SHA-256 无效")
	}
	digest, err := hex.DecodeString(input.SHA256)
	if err != nil {
		return filestore.Object{}, nil, invalid("invalid_attachment_sha256", "附件 SHA-256 无效")
	}
	return filestore.Object{SizeBytes: input.SizeBytes, ContentType: contentType, SHA256: hex.EncodeToString(digest)}, digest, nil
}

// InitiateWorkItemAttachment reserves metadata before issuing a direct PUT URL.
func (s *Service) InitiateWorkItemAttachment(ctx context.Context, actor Actor, projectID string,
	input WorkItemAttachmentUploadInput,
) (WorkItemAttachmentUpload, error) {
	object, digest, err := validateAttachmentUpload(input)
	if err != nil {
		return WorkItemAttachmentUpload{}, err
	}
	if s.files == nil {
		return WorkItemAttachmentUpload{}, unavailableAttachmentStorage(nil)
	}
	id, err := newSystemID()
	if err != nil {
		return WorkItemAttachmentUpload{}, err
	}
	key := "attachments/" + id
	result := WorkItemAttachment{ID: id, FileName: input.FileName, ContentType: object.ContentType, SizeBytes: object.SizeBytes, SHA256: object.SHA256}
	memberID, installationID := attachmentUploader(actor)
	var uploadExpiresAt time.Time
	err = s.writeOrdinaryProjectRecord(ctx, actor, projectID, applicationScopeWorkItemsWrite, true, func(tx *sql.Tx, _ int64) error {
		// Keep the reservation at least as long as the signed URL even if
		// signing takes the entire storage timeout after commit.
		uploadExpiresAt = time.Now().UTC().Add(filestore.UploadTTL + 2*attachmentStorageTimeout)
		return tx.QueryRowContext(ctx, `INSERT INTO project_attachments
			(tenant_id, project_id, id, external_file_id, file_name, content_type, size_bytes, sha256,
			 uploader_member_id, uploader_installation_id, upload_expires_at, recycle_at, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''), NULLIF($10, ''), $11, $11, statement_timestamp() + interval '24 hours')
			RETURNING expires_at`, actor.TenantID(), projectID, id, key, result.FileName, result.ContentType, result.SizeBytes,
			digest, memberID, installationID, uploadExpiresAt).Scan(&result.ExpiresAt)
	})
	if err != nil {
		return WorkItemAttachmentUpload{}, err
	}
	result.ExpiresAt = result.ExpiresAt.UTC()
	signCtx, cancel := context.WithTimeout(ctx, attachmentStorageTimeout)
	defer cancel()
	signed, err := s.files.PresignUpload(signCtx, key, object)
	if err != nil {
		return WorkItemAttachmentUpload{}, unavailableAttachmentStorage(err)
	}
	if signed.ExpiresAt.After(uploadExpiresAt) {
		return WorkItemAttachmentUpload{}, unavailableAttachmentStorage(errors.New("signed upload outlives its reservation"))
	}
	return WorkItemAttachmentUpload{Attachment: result, Upload: signed}, nil
}

func attachmentUploader(actor Actor) (memberID, installationID string) {
	if actor.IsApplication() {
		return "", actor.InstallationID()
	}
	return actor.MemberID(), ""
}

func unavailableAttachmentStorage(cause error) error {
	return errs.New(http.StatusServiceUnavailable, "attachment_storage_unavailable", "附件存储暂不可用").WithCause(cause)
}

func missingWorkItemAttachment() error {
	return missing("attachment_not_found", "附件不存在或无法访问")
}

// ConfirmWorkItemAttachment verifies an immutable uploaded object and makes it
// eligible for binding. Record mutations claim the ID in their own transaction.
func (s *Service) ConfirmWorkItemAttachment(ctx context.Context, actor Actor, projectID, attachmentID string) (WorkItemAttachment, error) {
	if !configIdentifier.MatchString(attachmentID) {
		return WorkItemAttachment{}, invalid("invalid_identifier", "附件标识无效")
	}
	if s.files == nil {
		return WorkItemAttachment{}, unavailableAttachmentStorage(nil)
	}
	memberID, installationID := attachmentUploader(actor)
	var result WorkItemAttachment
	var digest []byte
	var key string
	var confirmed bool
	err := s.writeOrdinaryProjectRecord(ctx, actor, projectID, applicationScopeWorkItemsWrite, true, func(tx *sql.Tx, _ int64) error {
		return tx.QueryRowContext(ctx, `SELECT file_name, content_type, size_bytes, sha256, expires_at, external_file_id, confirmed_at IS NOT NULL
			FROM project_attachments
			WHERE (tenant_id, project_id, id) = ($1, $2, $3) AND detached_at IS NULL
				AND (uploader_member_id = NULLIF($4, '') OR uploader_installation_id = NULLIF($5, ''))
				AND (record_id IS NOT NULL OR expires_at > clock_timestamp())
				AND (confirmed_at IS NOT NULL OR upload_expires_at > clock_timestamp())`,
			actor.TenantID(), projectID, attachmentID, memberID, installationID).
			Scan(&result.FileName, &result.ContentType, &result.SizeBytes, &digest, &result.ExpiresAt, &key, &confirmed)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return WorkItemAttachment{}, missingWorkItemAttachment()
	}
	if err != nil {
		return WorkItemAttachment{}, err
	}
	result.ID, result.SHA256, result.ExpiresAt = attachmentID, hex.EncodeToString(digest), result.ExpiresAt.UTC()
	if confirmed {
		return result, nil
	}
	statCtx, cancel := context.WithTimeout(ctx, attachmentStorageTimeout)
	object, err := s.files.Stat(statCtx, key)
	cancel()
	if errors.Is(err, filestore.ErrNotFound) {
		return WorkItemAttachment{}, conflict("attachment_upload_missing", "尚未收到附件文件，请先上传")
	}
	want := filestore.Object{SizeBytes: result.SizeBytes, ContentType: result.ContentType, SHA256: result.SHA256}
	if errors.Is(err, filestore.ErrIntegrityMismatch) || (err == nil && object != want) {
		return WorkItemAttachment{}, conflict("attachment_upload_mismatch", "已上传附件与申请的大小、摘要或内容类型不符")
	}
	if err != nil {
		return WorkItemAttachment{}, unavailableAttachmentStorage(err)
	}
	err = s.writeOrdinaryProjectRecord(ctx, actor, projectID, applicationScopeWorkItemsWrite, true, func(tx *sql.Tx, _ int64) error {
		// Only an eligible reservation can be confirmed; the collector may
		// have removed it while the storage request was in flight.
		err := tx.QueryRowContext(ctx, `UPDATE project_attachments
			SET confirmed_at = COALESCE(confirmed_at, statement_timestamp()),
				recycle_at = CASE WHEN record_id IS NULL THEN expires_at ELSE NULL END
			WHERE (tenant_id, project_id, id) = ($1, $2, $3) AND detached_at IS NULL
				AND (uploader_member_id = NULLIF($4, '') OR uploader_installation_id = NULLIF($5, ''))
				AND (record_id IS NOT NULL OR expires_at > clock_timestamp())
				AND (confirmed_at IS NOT NULL OR upload_expires_at > clock_timestamp())
			RETURNING id`, actor.TenantID(), projectID, attachmentID, memberID, installationID).Scan(&result.ID)
		if err != nil {
			return err
		}
		retainCtx, cancel := context.WithTimeout(ctx, attachmentStorageTimeout)
		defer cancel()
		if err := s.files.RetainUpload(retainCtx, key); err != nil {
			return unavailableAttachmentStorage(err)
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		return WorkItemAttachment{}, missingWorkItemAttachment()
	}
	if err != nil {
		return WorkItemAttachment{}, err
	}
	return result, nil
}

// DownloadWorkItemAttachment authorizes a new signed URL against the current
// work-item lifecycle, record visibility, field permission, and binding.
func (s *Service) DownloadWorkItemAttachment(ctx context.Context, actor Actor, projectID, recordID, attachmentID string) (WorkItemAttachmentDownload, error) {
	if !ValidWorkItemID(recordID) || !configIdentifier.MatchString(attachmentID) {
		return WorkItemAttachmentDownload{}, invalid("invalid_identifier", "工作项或附件标识无效")
	}
	var result WorkItemAttachmentDownload
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_attachment.download")
		if err != nil {
			return err
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目尚未发布工作项配置")
		}
		var key string
		var digest []byte
		metadata := &result.Attachment
		err = tx.QueryRowContext(ctx, `SELECT attachment.id, attachment.file_name, attachment.content_type, attachment.size_bytes,
			attachment.sha256, attachment.expires_at, attachment.external_file_id
			FROM project_attachments attachment
			JOIN records r ON (r.tenant_id, r.project_id, r.id) = (attachment.tenant_id, attachment.project_id, attachment.record_id)
			JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id, field.id)
				= (r.tenant_id, r.project_id, r.type_id, attachment.field_id)
			WHERE (attachment.tenant_id, attachment.project_id, attachment.id) = ($1, $2, $5)
				AND r.id = $6 AND field.kind = 'attachment' AND attachment.detached_at IS NULL
				AND jsonb_typeof(r.attributes->field.id) = 'array' AND (r.attributes->field.id) ? attachment.id
				AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+` AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4)),
			actor.TenantID(), projectID, access.memberID(), access.admin, attachmentID, recordID).
			Scan(&metadata.ID, &metadata.FileName, &metadata.ContentType, &metadata.SizeBytes, &digest, &metadata.ExpiresAt, &key)
		if errors.Is(err, sql.ErrNoRows) {
			return missingWorkItemAttachment()
		}
		if err != nil {
			return err
		}
		if s.files == nil {
			return unavailableAttachmentStorage(nil)
		}
		metadata.SHA256 = hex.EncodeToString(digest)
		metadata.ExpiresAt = metadata.ExpiresAt.UTC()
		signCtx, cancel := context.WithTimeout(ctx, attachmentStorageTimeout)
		defer cancel()
		result.Download, err = s.files.PresignDownload(signCtx, key)
		if err != nil {
			return unavailableAttachmentStorage(err)
		}
		return nil
	})
	if err != nil {
		return WorkItemAttachmentDownload{}, err
	}
	return result, nil
}

func validAttachmentFilename(name string) bool {
	trimmed := strings.TrimSpace(name)
	return len(name) <= 255 && utf8.ValidString(name) && trimmed != "" && trimmed != "." && trimmed != ".." &&
		!strings.ContainsAny(name, `/\`) && !strings.ContainsFunc(name, unicode.IsControl)
}
