package workitem

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/media"
)

type attachmentClaimWriter struct{}

// File sessions are tied to a grant generation, so reinstating a revoked
// installation cannot authorize consumption of an earlier upload.
func fileGrantID(ctx context.Context, tx *sql.Tx, tenant, project, installation string) (int64, error) {
	if installation == "" {
		return 0, nil
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT authorization_id FROM application_project_grants
		WHERE (tenant_id, project_id, installation_id)=($1,$2,$3) AND role='editor' FOR SHARE`,
		tenant, project, installation).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, forbidden("project_read_only", "当前应用没有项目写权限")
	}
	return id, err
}

func (attachmentClaimWriter) ClaimRecordAttachments(ctx context.Context, tx *sql.Tx, input workitemmodel.AttachmentClaimInput) error {
	return ClaimRecordAttachmentsTx(ctx, tx, input)
}

// ClaimRecordAttachmentsTx replaces one field in the caller's record transaction.
func ClaimRecordAttachmentsTx(ctx context.Context, tx *sql.Tx, input workitemmodel.AttachmentClaimInput) error {
	return replaceRecordAttachments(ctx, tx, input.TenantID, input.ProjectID, input.RecordID,
		input.MemberID, input.InstallationID, map[string][]string{input.FieldID: input.AttachmentIDs}, nil)
}

func parseAttachmentFieldMap(fields map[string][]string) (map[string]string, error) {
	next := make(map[string]string)
	for field, ids := range fields {
		if field == "" || len(ids) > maxRecordAttachments {
			return nil, invalidAttachmentReference()
		}
		for _, id := range ids {
			if !platformid.IsValidUUIDv7(id) || next[id] != "" {
				return nil, invalidAttachmentReference()
			}
			next[id] = field
		}
	}
	return next, nil
}

func retireRecordAttachmentBinding(ctx context.Context, tx *sql.Tx, tenant, project, record, field, id string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM record_file_bindings
		WHERE (tenant_id,project_id,record_id,field_id,file_id)=($1,$2,$3,$4,$5)`, tenant, project, record, field, id); err != nil {
		return err
	}
	return retireAttachment(ctx, tx, tenant, project, id)
}

func retireAttachment(ctx context.Context, tx *sql.Tx, tenant, project, id string) error {
	if err := media.RetireTx(ctx, tx, media.File{Tenant: tenant, Project: project, ID: id}); err != nil {
		return err
	}
	return files.RetireTx(ctx, tx, tenant, project, id)
}

func claimRecordAttachmentBinding(ctx context.Context, tx *sql.Tx, tenant, project, record, member, installation string, grant int64, field, id string) error {
	err := files.ConsumeVerifiedTx(ctx, tx, tenant, project, id, member, installation, "attachment", grant)
	if errors.Is(err, files.ErrNotClaimable) {
		return invalidAttachmentReference()
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO record_file_bindings
		(tenant_id,project_id,record_id,field_id,file_id) VALUES ($1,$2,$3,$4,$5)`, tenant, project, record, field, id)
	return err
}

// The work-item writer owns the record lock. Serialize with file GC and other
// claims on the project quota, then visit additions and removals in file order.
// A retained binding belongs to the field, regardless of who is editing it.
type recordAttachmentBindings struct {
	grant    int64
	byRecord map[string]map[string]string
}

// Read only the exact record/field pairs being replaced, under one quota
// lock. All claims still pass through the file store's ownership checks.
func loadRecordAttachmentBindings(ctx context.Context, tx *sql.Tx, tenant, project, installation string, records, fields []string) (*recordAttachmentBindings, error) {
	grant, err := fileGrantID(ctx, tx, tenant, project, installation)
	if err != nil {
		return nil, err
	}
	if err := files.LockQuotaTx(ctx, tx, tenant, project); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.record_id,b.file_id,b.field_id FROM record_file_bindings b
		JOIN unnest($3::uuid[],$4::text[]) AS edited(record_id,field_id) USING(record_id,field_id)
		WHERE (b.tenant_id,b.project_id)=($1,$2)`, tenant, project, records, fields)
	b := &recordAttachmentBindings{grant: grant, byRecord: make(map[string]map[string]string)}
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var record, id, field string
		if err := row.Scan(&record, &id, &field); err != nil {
			return struct{}{}, err
		}
		if b.byRecord[record] == nil {
			b.byRecord[record] = make(map[string]string)
		}
		b.byRecord[record][id] = field
		return struct{}{}, nil
	})
	return b, err
}

func replaceRecordAttachments(ctx context.Context, tx *sql.Tx, tenant, project, record, member, installation string, fields map[string][]string, b *recordAttachmentBindings) error {
	next, err := parseAttachmentFieldMap(fields)
	if err != nil {
		return err
	}
	if b == nil {
		var records, ids []string
		for field := range fields {
			records = append(records, record)
			ids = append(ids, field)
		}
		b, err = loadRecordAttachmentBindings(ctx, tx, tenant, project, installation, records, ids)
		if err != nil {
			return err
		}
	}
	previous := make(map[string]string)
	for id, field := range b.byRecord[record] {
		if requested, kept := next[id]; kept {
			if requested != field {
				return invalidAttachmentReference()
			}
			delete(next, id)
		} else {
			previous[id] = field
		}
	}
	ids := slices.AppendSeq(slices.Collect(maps.Keys(previous)), maps.Keys(next))
	slices.Sort(ids)
	for _, id := range ids {
		if field, removed := previous[id]; removed {
			if err := retireRecordAttachmentBinding(ctx, tx, tenant, project, record, field, id); err != nil {
				return err
			}
			continue
		}
		if err := claimRecordAttachmentBinding(ctx, tx, tenant, project, record, member, installation, b.grant, next[id], id); err != nil {
			return err
		}
	}
	return nil
}

// A committed upload is usable only at its existing record and field.
// A verified upload belongs to a principal and contributes an expiry.
type attachmentUpload struct {
	record, field string
	expires       sql.NullTime
}

func loadAttachmentUploads(ctx context.Context, tx *sql.Tx, tenant, project, member, installation string, ids []string) (map[string]attachmentUpload, error) {
	rows, err := tx.QueryContext(ctx, `SELECT u.id, COALESCE(b.record_id::text,''), COALESCE(b.field_id,''),
		CASE WHEN u.state='verified' THEN u.expires_at END
		FROM file_uploads u
		LEFT JOIN record_file_bindings b ON (b.tenant_id,b.project_id,b.file_id)=(u.tenant_id,u.project_id,u.id)
		WHERE (u.tenant_id,u.project_id)=($1,$2) AND u.id=ANY($3::uuid[])
		AND ((u.state='committed' AND b.record_id IS NOT NULL) OR
			(u.state='verified' AND u.expires_at>clock_timestamp() AND
				(u.member_id=NULLIF($4,'') OR (u.installation_id=NULLIF($5,'') AND EXISTS (
					SELECT 1 FROM application_project_grants g
					WHERE (g.tenant_id,g.project_id,g.installation_id,g.authorization_id)=
						(u.tenant_id,u.project_id,u.installation_id,u.authorization_id) AND g.role='editor'
				)))))`, tenant, project, ids, member, installation)
	uploads := make(map[string]attachmentUpload, len(ids))
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id string
		var upload attachmentUpload
		if err := row.Scan(&id, &upload.record, &upload.field, &upload.expires); err != nil {
			return struct{}{}, err
		}
		uploads[id] = upload
		return struct{}{}, nil
	})
	return uploads, err
}

func (facts *recordFacts) previewAttachments(ctx context.Context, tx *sql.Tx, tenant, project, member, installation, record string,
	fields map[string][]string, reserved map[string]string,
) (sql.NullTime, error) {
	var expiry sql.NullTime
	claims, err := parseAttachmentFieldMap(fields)
	if err != nil || len(claims) == 0 {
		return expiry, err
	}
	var uploads map[string]attachmentUpload
	if facts != nil {
		uploads = facts.uploads
	} else {
		uploads, err = loadAttachmentUploads(ctx, tx, tenant, project, member, installation, slices.Collect(maps.Keys(claims)))
		if err != nil {
			return expiry, err
		}
	}
	for id, field := range claims {
		upload, ok := uploads[id]
		if !ok || upload.record != "" && (upload.record != record || upload.field != field) ||
			upload.record == "" && (member == "" && installation == "" || !upload.expires.Valid) {
			return sql.NullTime{}, invalidAttachmentReference()
		}
		if prior := reserved[id]; prior != "" && prior != record+"\x00"+field {
			return sql.NullTime{}, invalidAttachmentReference()
		}
		if upload.expires.Valid && (!expiry.Valid || upload.expires.Time.Before(expiry.Time)) {
			expiry = upload.expires
		}
	}
	if reserved != nil {
		for id, field := range claims {
			reserved[id] = record + "\x00" + field
		}
	}
	return expiry, nil
}

// A type change may rebind kept attachments onto another field ID of the same
// work item, claim new verified uploads, and retire bindings of dropped fields.
func rebindRecordAttachmentsOnTypeChange(ctx context.Context, tx *sql.Tx, tenant, project, record, member, installation string, fields map[string][]string) error {
	next, err := parseAttachmentFieldMap(fields)
	if err != nil {
		return err
	}
	grant, err := fileGrantID(ctx, tx, tenant, project, installation)
	if err != nil {
		return err
	}
	if err := files.LockQuotaTx(ctx, tx, tenant, project); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT file_id, field_id FROM record_file_bindings
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, tenant, project, record)
	if err != nil {
		return err
	}
	defer rows.Close()
	existing := make(map[string]string)
	for rows.Next() {
		var id, field string
		if err := rows.Scan(&id, &field); err != nil {
			return err
		}
		existing[id] = field
	}
	if err := rows.Err(); err != nil {
		return err
	}
	allIDs := make(map[string]struct{}, len(existing)+len(next))
	for id := range existing {
		allIDs[id] = struct{}{}
	}
	for id := range next {
		allIDs[id] = struct{}{}
	}
	for _, id := range slices.Sorted(maps.Keys(allIDs)) {
		oldField, hadOld := existing[id]
		newField, hasNew := next[id]
		switch {
		case hadOld && hasNew:
			if oldField != newField {
				if _, err := tx.ExecContext(ctx, `UPDATE record_file_bindings SET field_id=$5
					WHERE (tenant_id,project_id,record_id,file_id)=($1,$2,$3,$4)`,
					tenant, project, record, id, newField); err != nil {
					return err
				}
			}
		case hadOld && !hasNew:
			if err := retireRecordAttachmentBinding(ctx, tx, tenant, project, record, oldField, id); err != nil {
				return err
			}
		default:
			if err := claimRecordAttachmentBinding(ctx, tx, tenant, project, record, member, installation, grant, newField, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func previewRecordTypeChangeAttachments(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, project string, retained map[string]bool, ids []string) error {
	fresh := make([]string, 0, len(ids))
	for _, id := range ids {
		if !retained[id] {
			fresh = append(fresh, id)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM file_uploads u
		WHERE (u.tenant_id,u.project_id)=($1,$2) AND u.id=ANY($3::uuid[])
		  AND u.state='verified' AND u.expires_at>clock_timestamp()
		  AND u.member_id=NULLIF($4,'')`,
		actor.TenantID(), project, fresh, actor.MemberID()).Scan(&count)
	if err == nil && count != len(fresh) {
		return invalidAttachmentReference()
	}
	return err
}

func unavailableAttachmentStorage(cause error) error {
	return errs.New(http.StatusServiceUnavailable, "attachment_storage_unavailable", "附件存储暂不可用").WithCause(cause)
}

// Comment files follow comment visibility even on archived items.
func (s *Service) DownloadWorkItemAttachment(ctx context.Context, actor workitembiz.Actor, projectID, recordID, attachmentID string) (workitembiz.WorkItemAttachmentDownload, error) {
	if !workitembiz.ValidWorkItemID(recordID) || !platformid.IsValidUUIDv7(attachmentID) {
		return workitembiz.WorkItemAttachmentDownload{}, invalid("invalid_identifier", "工作项或附件标识无效")
	}
	var result workitembiz.WorkItemAttachmentDownload
	var key string
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_attachment.download")
		if err != nil {
			return err
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目尚未发布工作项配置")
		}
		metadata := &result.Attachment
		err = tx.QueryRowContext(ctx, `SELECT u.id, u.original_name, u.size_bytes, encode(u.sha256,'hex'), u.object_key
			FROM record_file_bindings b
			JOIN file_uploads u ON (u.tenant_id,u.project_id,u.id)=(b.tenant_id,b.project_id,b.file_id)
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(b.tenant_id,b.project_id,b.record_id)
			JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id,field.id)=(r.tenant_id,r.project_id,r.type_id,b.field_id)
			WHERE (b.tenant_id,b.project_id,b.file_id,b.record_id)=($1,$2,$5,$6)
				AND u.state='committed' AND field.kind='attachment'
				AND jsonb_typeof(r.attributes->field.id)='array' AND (r.attributes->field.id) ? b.file_id::text
				AND (`+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), recordReadLifecycle(actor.IsApplication()))+`)
				AND (`+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4))+`)
			UNION ALL
			SELECT u.id, u.original_name, u.size_bytes, encode(u.sha256,'hex'), u.object_key `+committedCommentFiles+`
			JOIN record_comments c ON (c.tenant_id,c.project_id,c.record_id,c.id)=(b.tenant_id,b.project_id,b.record_id,b.comment_id)
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(b.tenant_id,b.project_id,b.record_id)
			WHERE $7::boolean AND (b.tenant_id,b.project_id,b.file_id,b.record_id)=($1,$2,$5,$6)
				AND c.deleted_at IS NULL
				AND (`+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`)`,
			actor.TenantID(), projectID, access.memberID(), access.admin, attachmentID, recordID, !actor.IsApplication()).
			Scan(&metadata.ID, &metadata.FileName, &metadata.SizeBytes, &metadata.SHA256, &key)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("attachment_not_found", "附件不存在或无法访问")
		}
		return err
	})
	if err != nil {
		return workitembiz.WorkItemAttachmentDownload{}, err
	}
	if s.files == nil {
		return workitembiz.WorkItemAttachmentDownload{}, unavailableAttachmentStorage(nil)
	}
	signCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result.Download, err = s.files.PresignDownload(signCtx, key)
	if err != nil {
		return workitembiz.WorkItemAttachmentDownload{}, unavailableAttachmentStorage(err)
	}
	if contentType, ok := workitemmodel.AttachmentPreviewType(result.Attachment.FileName); ok {
		preview, err := s.files.PresignPreview(signCtx, key, contentType)
		if err != nil {
			return workitembiz.WorkItemAttachmentDownload{}, unavailableAttachmentStorage(err)
		}
		result.Preview = &preview
	}
	return result, nil
}
