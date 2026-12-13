package crossspace

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"time"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type CrossSpaceSyncRun = crossspacemodel.CrossSpaceSyncRun

func (s *Service) ListCrossSpaceSyncRuns(ctx context.Context, actor actor, spaceID, relationID, direction string,
	input crossspacemodel.ReceiptPageQuery) (crossspacebiz.CrossSpaceSyncRunPage, error) {
	if direction != CrossSpaceSyncSourceToTarget && direction != CrossSpaceSyncTargetToSource {
		return crossspacebiz.CrossSpaceSyncRunPage{}, invalid("invalid_cross_space_sync_direction", "请选择跨空间同步方向")
	}
	limit, err := receiptPageLimit(input.Limit)
	if err != nil {
		return crossspacebiz.CrossSpaceSyncRunPage{}, err
	}
	digest := sha256.Sum256([]byte("cross-space-sync-runs\x00" + actor.TenantID + "\x00" + actor.MemberID +
		"\x00" + spaceID + "\x00" + relationID + "\x00" + direction))
	scope := base64.RawURLEncoding.EncodeToString(digest[:])
	position, err := decodeSyncReceiptPosition(input.Cursor, scope)
	if err != nil {
		return crossspacebiz.CrossSpaceSyncRunPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return crossspacebiz.CrossSpaceSyncRunPage{}, err
	}
	defer tx.Rollback()
	relation, err := s.crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, false)
	if err != nil {
		return crossspacebiz.CrossSpaceSyncRunPage{}, err
	}
	_, receiver := crossSpaceSyncEndpoints(relation, direction)
	if receiver.SpaceID != spaceID {
		return crossspacebiz.CrossSpaceSyncRunPage{}, errs.Forbidden("cross_space_sync_side_forbidden", "请到接收空间查看联动回执")
	}
	rows, err := tx.QueryContext(ctx, `SELECT job.id, CASE WHEN job.node_sync IS NOT NULL THEN 'node_sync'
			WHEN job.target_node_attempt > 0 THEN 'node_completion'
			WHEN job.workflow_rule_id <> '' THEN 'status_transition' ELSE '' END,
		job.status, COALESCE(job.code, ''), job.attempts, job.created_at, job.finished_at
		FROM cross_space_sync_jobs job
		JOIN projects target ON (target.tenant_id,target.id) = (job.tenant_id,job.target_project_id) AND target.space_id = $4
		JOIN project_members membership ON (membership.tenant_id,membership.project_id) = (target.tenant_id,target.id)
			AND membership.member_id = $5 AND membership.role = 'admin'
		WHERE (job.tenant_id,job.relation_id,job.direction) = ($1,$2,$3)
			AND (job.created_at,job.id) < (COALESCE($6::timestamptz, 'infinity'::timestamptz),$7)
		ORDER BY job.created_at DESC,job.id DESC LIMIT $8`, actor.TenantID, relationID, direction, spaceID, actor.MemberID,
		position.At, position.ID, limit+1)
	if err != nil {
		return crossspacebiz.CrossSpaceSyncRunPage{}, err
	}
	items, err := platformdb.ScanRows(rows, func(row scanner) (CrossSpaceSyncRun, error) {
		var run CrossSpaceSyncRun
		var finished sql.NullTime
		err := row.Scan(&run.ID, &run.Kind, &run.Status, &run.Code, &run.Attempts, &run.CreatedAt, &finished)
		run.CreatedAt = run.CreatedAt.UTC()
		if finished.Valid {
			value := finished.Time.UTC()
			run.FinishedAt = &value
		}
		return run, err
	})
	if err != nil {
		return crossspacebiz.CrossSpaceSyncRunPage{}, err
	}
	page := crossspacebiz.CrossSpaceSyncRunPage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		encoded, err := json.Marshal(syncReceiptPosition{Scope: scope, At: &last.CreatedAt, ID: last.ID})
		if err != nil {
			return crossspacebiz.CrossSpaceSyncRunPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
	}
	return page, tx.Commit()
}

type syncReceiptPosition struct {
	Scope string     `json:"scope"`
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
}

func receiptPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}

func decodeSyncReceiptPosition(cursor, scope string) (syncReceiptPosition, error) {
	if cursor == "" {
		return syncReceiptPosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "跨空间联动回执分页标识无效")
	if len(cursor) > 512 {
		return syncReceiptPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return syncReceiptPosition{}, invalidCursor
	}
	var position syncReceiptPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope || position.At == nil ||
		position.At.IsZero() || !crossspacemodel.ValidIdentifier(position.ID) {
		return syncReceiptPosition{}, invalidCursor
	}
	return position, nil
}
