package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"time"
)

type CrossSpaceSyncRun struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind,omitempty"`
	Status     string     `json:"status"`
	Code       string     `json:"code,omitempty"`
	Attempts   int        `json:"attempts"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

type CrossSpaceSyncRunPage struct {
	Items      []CrossSpaceSyncRun `json:"items"`
	NextCursor string              `json:"nextCursor,omitempty"`
}

func (s *Store) ListCrossSpaceSyncRuns(ctx context.Context, actor Principal, spaceID, relationID, direction string,
	input RecordPageQuery) (CrossSpaceSyncRunPage, error) {
	if direction != CrossSpaceSyncSourceToTarget && direction != CrossSpaceSyncTargetToSource {
		return CrossSpaceSyncRunPage{}, invalid("invalid_cross_space_sync_direction", "请选择跨空间同步方向")
	}
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return CrossSpaceSyncRunPage{}, err
	}
	digest := sha256.Sum256([]byte("cross-space-sync-runs\x00" + actor.TenantID + "\x00" + actor.MemberID +
		"\x00" + spaceID + "\x00" + relationID + "\x00" + direction))
	scope := base64.RawURLEncoding.EncodeToString(digest[:])
	position, err := decodeRecordHistoryPosition(input.Cursor, scope)
	if err != nil {
		return CrossSpaceSyncRunPage{}, invalid("invalid_cursor", "跨空间联动回执分页标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CrossSpaceSyncRunPage{}, err
	}
	defer tx.Rollback()
	relation, err := crossSpaceSyncRelation(ctx, tx, actor, spaceID, relationID, false)
	if err != nil {
		return CrossSpaceSyncRunPage{}, err
	}
	_, receiver := crossSpaceSyncEndpoints(relation, direction)
	if receiver.SpaceID != spaceID {
		return CrossSpaceSyncRunPage{}, &Error{Code: "cross_space_sync_side_forbidden", Message: "请到接收空间查看联动回执", Status: 403}
	}
	items, err := queryRows(ctx, tx, func(row scanner) (CrossSpaceSyncRun, error) {
		var run CrossSpaceSyncRun
		var finished sql.NullTime
		err := row.Scan(&run.ID, &run.Kind, &run.Status, &run.Code, &run.Attempts, &run.CreatedAt, &finished)
		run.CreatedAt = run.CreatedAt.UTC()
		if finished.Valid {
			value := finished.Time.UTC()
			run.FinishedAt = &value
		}
		return run, err
	}, `SELECT job.id, CASE WHEN job.node_sync IS NOT NULL THEN 'node_sync'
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
		return CrossSpaceSyncRunPage{}, err
	}
	page := CrossSpaceSyncRunPage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		encoded, err := json.Marshal(recordHistoryPosition{Scope: scope, At: &last.CreatedAt, ID: last.ID})
		if err != nil {
			return CrossSpaceSyncRunPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(encoded)
	}
	return page, tx.Commit()
}
