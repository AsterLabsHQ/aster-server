package workitem

import (
	"context"
	"database/sql"
	"errors"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
)

const committedCommentFiles = `FROM record_comment_files b
	JOIN file_objects o ON (o.tenant_id,o.project_id,o.id)=(b.tenant_id,b.project_id,b.file_id) AND o.use_kind='attachment'
	JOIN file_uploads u ON (u.tenant_id,u.project_id,u.id)=(b.tenant_id,b.project_id,b.file_id) AND u.state='committed'`

func (access recordAccess) loadCommentFiles(ctx context.Context, recordID string, items []workitembiz.RecordComment) error {
	ids := make([]string, 0, len(items))
	byID := make(map[string]*workitembiz.RecordComment, len(items))
	for i := range items {
		item := &items[i]
		item.Files = []workitembiz.RecordCommentFile{}
		if !item.Deleted {
			ids = append(ids, item.ID)
			byID[item.ID] = item
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT b.comment_id, u.id, u.original_name, u.size_bytes `+committedCommentFiles+`
		WHERE (b.tenant_id,b.project_id,b.record_id)=($1,$2,$3)
			AND b.comment_id=ANY($4::uuid[])
		ORDER BY b.comment_id,b.position`, access.actor.TenantID(), access.projectID, recordID, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var commentID string
		var file workitembiz.RecordCommentFile
		if err := rows.Scan(&commentID, &file.ID, &file.Name, &file.Size); err != nil {
			return err
		}
		file.ContentType = workitemmodel.AttachmentContentType(file.Name)
		item := byID[commentID]
		item.Files = append(item.Files, file)
	}
	return rows.Err()
}

// Replace positions under the item lock to avoid transient conflicts on reorder.
func (access recordAccess) replaceCommentFiles(ctx context.Context, current workitembiz.RecordComment, plan workitemmodel.CommentFilePlan) error {
	if plan.IDs == nil {
		return nil
	}
	tx, tenant, project := access.tx, access.actor.TenantID(), access.projectID
	if err := files.LockQuotaTx(ctx, tx, tenant, project); err != nil {
		return err
	}
	if len(current.Files) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM record_comment_files
			WHERE (tenant_id,project_id,record_id,comment_id)=($1,$2,$3,$4)`, tenant, project, current.RecordID, current.ID); err != nil {
			return err
		}
	}
	for _, change := range plan.Changes {
		if !change.Claim {
			if err := retireAttachment(ctx, tx, tenant, project, change.ID); err != nil {
				return err
			}
			continue
		}
		err := files.ConsumeVerifiedTx(ctx, tx, tenant, project, change.ID, access.actor.MemberID(), "", "attachment")
		if errors.Is(err, files.ErrNotClaimable) {
			return invalid("invalid_attachment_reference", "附件不可用于此评论，请重新上传或选择可用附件")
		}
		if err != nil {
			return err
		}
	}
	if len(plan.IDs) > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO record_comment_files
			(tenant_id,project_id,record_id,comment_id,file_id,position)
			SELECT $1,$2,$3,$4,f.id,f.ord::smallint
			FROM unnest($5::uuid[]) WITH ORDINALITY AS f(id,ord)`, tenant, project, current.RecordID, current.ID, plan.IDs); err != nil {
			return err
		}
	}
	return nil
}

// A hard purge or a delete by an older server bypasses the comment writer.
const orphanedCommentFiles = `SELECT b.tenant_id,b.project_id,b.file_id FROM record_comment_files b
	LEFT JOIN record_comments c ON (c.tenant_id,c.project_id,c.record_id,c.id)=
		(b.tenant_id,b.project_id,b.record_id,b.comment_id)
	WHERE (b.comment_id IS NULL OR c.deleted_at IS NOT NULL)`

func (s *Service) CleanupOrphanedCommentFiles(ctx context.Context) (int64, error) {
	var count int64
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// Recheck under the quota lock so cleanup and edits lock bindings in the same order.
		rows, err := tx.QueryContext(ctx, `SELECT tenant_id,project_id,count(*) FROM (`+orphanedCommentFiles+`
			ORDER BY b.tenant_id,b.project_id,b.file_id LIMIT 100) due
			GROUP BY tenant_id,project_id ORDER BY tenant_id COLLATE "C",project_id COLLATE "C"`)
		type batch struct {
			tenant, project string
			limit           int
		}
		batches, err := scanRows(rows, err, func(row scanner) (batch, error) {
			var b batch
			err := row.Scan(&b.tenant, &b.project, &b.limit)
			return b, err
		})
		if err != nil {
			return err
		}
		for _, b := range batches {
			if err := files.LockQuotaTx(ctx, tx, b.tenant, b.project); err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, `WITH due AS (`+orphanedCommentFiles+`
				AND (b.tenant_id,b.project_id)=($1,$2)
				ORDER BY b.file_id LIMIT $3 FOR UPDATE OF b SKIP LOCKED
			), removed AS (
				DELETE FROM record_comment_files b USING due
				WHERE (b.tenant_id,b.project_id,b.file_id)=(due.tenant_id,due.project_id,due.file_id)
				RETURNING b.file_id
			) SELECT file_id FROM removed ORDER BY file_id`, b.tenant, b.project, b.limit)
			ids, err := scanRows(rows, err, func(row scanner) (string, error) {
				var id string
				err := row.Scan(&id)
				return id, err
			})
			if err != nil {
				return err
			}
			for _, id := range ids {
				if err := retireAttachment(ctx, tx, b.tenant, b.project, id); err != nil {
					return err
				}
			}
			count += int64(len(ids))
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}
