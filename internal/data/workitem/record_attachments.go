package workitem

import (
	"context"
	"database/sql"
	"slices"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const maxRecordAttachmentItems = 100

// RecordAttachments describes the files in the readable fields of the given
// work items, so that a page can name them without signing a download for each.
// Items that the caller cannot see, or without readable files, are left out.
func (s *Service) RecordAttachments(ctx context.Context, actor workitembiz.Actor, projectID string, recordIDs []string) ([]workitembiz.RecordAttachments, error) {
	if actor.IsApplication() {
		return nil, applicationOperationForbidden()
	}
	if len(recordIDs) == 0 || len(recordIDs) > maxRecordAttachmentItems || slices.ContainsFunc(recordIDs, func(id string) bool { return !workitembiz.ValidWorkItemID(id) }) {
		return nil, invalid("invalid_record_attachments", "请选择 1 至 100 条工作项")
	}
	found := make(map[string][]workitembiz.RecordAttachment)
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_attachment.download")
		if err != nil {
			return err
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目尚未发布工作项配置")
		}
		return access.readAttachments(ctx, recordIDs, authzsql.NotDeleted, found)
	})
	if err != nil {
		return nil, err
	}
	result := make([]workitembiz.RecordAttachments, 0, len(found))
	for _, id := range recordIDs {
		if files := found[id]; files != nil {
			result = append(result, workitembiz.RecordAttachments{RecordID: id, Attachments: files})
		}
	}
	return result, nil
}

func (access recordAccess) readAttachments(ctx context.Context, ids []string, lifecycle authzsql.Lifecycle, found map[string][]workitembiz.RecordAttachment) error {
	rows, err := access.tx.QueryContext(ctx, `SELECT r.id, b.field_id, u.id, u.original_name, u.size_bytes, u.created_at
		FROM record_file_bindings b
		JOIN file_uploads u ON (u.tenant_id,u.project_id,u.id)=(b.tenant_id,b.project_id,b.file_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(b.tenant_id,b.project_id,b.record_id)
		JOIN field_defs field ON (field.tenant_id,field.project_id,field.type_id,field.id)=(r.tenant_id,r.project_id,r.type_id,b.field_id)
		WHERE (b.tenant_id,b.project_id)=($1,$2) AND b.record_id=ANY($5::uuid[])
			AND u.state='committed' AND field.kind='attachment'
			AND jsonb_typeof(r.attributes->field.id)='array' AND (r.attributes->field.id) ? b.file_id::text
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), lifecycle)+` AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4))+`
		ORDER BY u.created_at, u.id`,
		access.actor.TenantID(), access.projectID, access.memberID(), access.admin, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var record string
		var file workitembiz.RecordAttachment
		if err := rows.Scan(&record, &file.FieldID, &file.ID, &file.FileName, &file.SizeBytes, &file.UploadedAt); err != nil {
			return err
		}
		file.ContentType = workitemmodel.AttachmentContentType(file.FileName)
		found[record] = append(found[record], file)
	}
	return rows.Err()
}
