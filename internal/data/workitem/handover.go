package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

// Pin both participants before the project so a directory change cannot race a group.
func (s *Service) writeHandover(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.MemberHandoverInput,
	fn func(*sql.Tx, int64) error,
) error {
	if s.handoverReader == nil {
		return errors.New("workitem service has no handover reader")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		if err := authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), actor.MemberID(), input.MemberID, input.SuccessorID); err != nil {
			return err
		}
		revision, err := requireConfigAdmin(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		return fn(tx, revision)
	})
}

func (s *Service) CreateMemberHandover(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.MemberHandoverInput) (workitembiz.RecordBatch, error) {
	var batch workitembiz.RecordBatch
	input, err := input.Normalize(actor, true)
	if err != nil {
		return batch, err
	}
	raw, err := json.Marshal(recordBatchChanges{Handover: &input})
	if err != nil {
		return batch, err
	}
	err = s.writeHandover(ctx, actor, projectID, input, func(tx *sql.Tx, _ int64) error {
		// A lost response can be retried even after the first group has committed.
		rows, err := tx.QueryContext(ctx, `SELECT `+recordBatchColumns+` FROM record_batches b
			WHERE (b.tenant_id,b.project_id,b.member_id)=($1,$2,$3) AND b.action='update'
			AND b.changes=$4::jsonb AND b.status IN ('queued','running','completed') AND b.expires_at>now()
			ORDER BY b.created_at DESC,b.id DESC LIMIT 1`, actor.TenantID(), projectID, actor.MemberID(), string(raw))
		previous, err := scanRows(rows, err, scanRecordBatch)
		if err != nil {
			return err
		}
		if len(previous) != 0 {
			batch = previous[0]
			return nil
		}
		plan, err := s.handoverReader(ctx, tx, actor, projectID, input, nil)
		if err != nil {
			return err
		}
		if input.PreviewHash != plan.Preview.PreviewHash {
			return conflict("invalid_handover_preview", "交接范围或工作项已变化，请重新预览")
		}
		if len(plan.Items) == 0 {
			return conflict("handover_empty", "当前范围内没有可自动交接的工作项")
		}
		batch, err = queueRecordBatch(ctx, tx, actor, projectID, workitembiz.RecordBatchUpdate, raw, plan.Items)
		return err
	})
	if err != nil {
		return workitembiz.RecordBatch{}, err
	}
	return batch, nil
}

func (s *Service) changeHandoverGroup(ctx context.Context, job *recordBatchJob, items []WorkItemBatchItem,
	settle func(*sql.Tx, []workitembiz.RecordBatchRejection) error,
) error {
	input, err := job.changes.Handover.Normalize(job.actor, true)
	if err != nil {
		return err
	}
	return s.writeHandover(ctx, job.actor, job.project, input, func(tx *sql.Tx, revision int64) error {
		ids := make([]string, len(items))
		for i, item := range items {
			ids[i] = item.ID
		}
		plan, err := s.handoverReader(ctx, tx, job.actor, job.project, input, ids)
		if err != nil {
			return err
		}
		current := indexBy(plan.Items, func(item WorkItemBatchItem) string { return item.ID })
		blocked := indexBy(plan.Preview.Rejections, func(r workitembiz.RecordBatchRejection) string { return r.ID })
		access, err := loadRecordWriteAccess(ctx, tx, job.actor, job.project)
		if err != nil {
			return err
		}
		access.projectDefinitions = make(recordProjectDefinitions)
		var rejections []workitembiz.RecordBatchRejection
		for _, item := range items {
			if rejection, found := blocked[item.ID]; found {
				rejections = append(rejections, rejection)
				continue
			}
			if row, found := current[item.ID]; !found || row.Revision != item.Revision {
				rejections = append(rejections, workitembiz.RecordBatchRejection{
					ID: item.ID, Code: "stale_revision", Message: "工作项已更新，请刷新后重试",
				})
				continue
			}
			if err := s.handoverItem(ctx, access, revision, item.ID, input); err != nil {
				return recordBatchItemError{err}
			}
		}
		return settle(tx, rejections)
	})
}

// The server chose these IDs. Disclosing one now requires current access.
func filterHandoverRejections(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, result *workitembiz.RecordBatchRejectionList) error {
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return err
	}
	if !access.admin {
		return forbidden("project_admin_required", "需要项目管理员权限")
	}
	human, err := authzread.IsHumanMemberTx(ctx, tx, actor.Subject)
	if err != nil {
		return err
	}
	if !human {
		return forbidden("agent_token_read_only", "智能体成员令牌仅可用于获准的读取操作")
	}
	if len(result.Items) == 0 {
		return nil
	}
	ids := make([]string, len(result.Items))
	for i, item := range result.Items {
		ids[i] = item.ID
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.id::text FROM records r
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted),
		actor.TenantID(), projectID, ids, actor.MemberID(), access.admin)
	visible, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return err
	}
	allowed := indexBy(visible, func(id string) string { return id })
	result.Items = slices.DeleteFunc(result.Items, func(item workitembiz.RecordBatchRejection) bool {
		_, found := allowed[item.ID]
		return !found
	})
	return nil
}
