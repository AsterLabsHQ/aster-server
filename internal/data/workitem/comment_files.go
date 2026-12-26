package workitem

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
)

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
	rows, err := access.tx.QueryContext(ctx, `SELECT b.comment_id, u.id, u.original_name, u.size_bytes
		FROM record_comment_files b
		JOIN file_uploads u ON (u.tenant_id,u.project_id,u.id)=(b.tenant_id,b.project_id,b.file_id)
		WHERE (b.tenant_id,b.project_id,b.record_id)=($1,$2,$3)
			AND b.comment_id=ANY($4::uuid[]) AND u.state='committed'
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

// The record lock protects the current list. Reordering must preserve the
// original claims while avoiding transient conflicts on the same position.
func (access recordAccess) replaceCommentFiles(ctx context.Context, recordID, commentID string, current []workitembiz.RecordCommentFile, ids []string) (bool, error) {
	previous := make([]string, len(current))
	for i, file := range current {
		previous[i] = file.ID
	}
	if slices.Equal(previous, ids) {
		return false, nil
	}
	tx, tenant, project := access.tx, access.actor.TenantID(), access.projectID
	if err := files.LockQuotaTx(ctx, tx, tenant, project); err != nil {
		return false, err
	}
	if len(previous) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM record_comment_files
			WHERE (tenant_id,project_id,record_id,comment_id)=($1,$2,$3,$4)`, tenant, project, recordID, commentID); err != nil {
			return false, err
		}
	}
	changes := slices.Concat(previous, ids)
	slices.Sort(changes)
	for _, id := range slices.Compact(changes) {
		switch {
		case !slices.Contains(ids, id):
			if err := retireAttachment(ctx, tx, tenant, project, id); err != nil {
				return false, err
			}
		case !slices.Contains(previous, id):
			err := files.ConsumeVerifiedTx(ctx, tx, tenant, project, id, access.actor.MemberID(), "", "attachment")
			if errors.Is(err, files.ErrNotClaimable) {
				return false, invalid("invalid_attachment_reference", "附件不可用于此评论，请重新上传或选择可用附件")
			}
			if err != nil {
				return false, err
			}
		}
	}
	if len(ids) > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO record_comment_files
			(tenant_id,project_id,record_id,comment_id,file_id,position)
			SELECT $1,$2,$3,$4,f.id,f.ord::smallint
			FROM unnest($5::uuid[]) WITH ORDINALITY AS f(id,ord)`, tenant, project, recordID, commentID, ids); err != nil {
			return false, err
		}
	}
	return true, nil
}

// A hard purge or a delete by an older server bypasses the comment writer.
// The binding keeps the upload charged until retirement can commit.
func (s *Service) CleanupOrphanedCommentFiles(ctx context.Context) (int64, error) {
	var count int64
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `WITH due AS (
			SELECT b.tenant_id,b.project_id,b.file_id FROM record_comment_files b
			LEFT JOIN record_comments c ON (c.tenant_id,c.project_id,c.record_id,c.id)=
				(b.tenant_id,b.project_id,b.record_id,b.comment_id)
			WHERE b.comment_id IS NULL OR c.deleted_at IS NOT NULL
			ORDER BY b.tenant_id,b.project_id,b.file_id LIMIT 100 FOR UPDATE OF b SKIP LOCKED
		), removed AS (
			DELETE FROM record_comment_files b USING due
			WHERE (b.tenant_id,b.project_id,b.file_id)=(due.tenant_id,due.project_id,due.file_id)
			RETURNING b.tenant_id,b.project_id,b.file_id
		) SELECT tenant_id,project_id,file_id FROM removed ORDER BY tenant_id,project_id,file_id`)
		type upload struct{ tenant, project, id string }
		removed, err := scanRows(rows, err, func(row scanner) (upload, error) {
			var file upload
			err := row.Scan(&file.tenant, &file.project, &file.id)
			return file, err
		})
		if err != nil {
			return err
		}
		for _, file := range removed {
			if err := retireAttachment(ctx, tx, file.tenant, file.project, file.id); err != nil {
				return err
			}
		}
		count = int64(len(removed))
		return nil
	})
	return count, err
}
