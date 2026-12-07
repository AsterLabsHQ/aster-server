package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type MetricBoardRecycleBinEntry struct {
	MetricBoardScope
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	Revision          int64      `json:"revision"`
	DeletedAt         *time.Time `json:"deletedAt,omitempty"`
	DeletedByMemberID string     `json:"deletedByMemberId,omitempty"`
}

type MetricBoardRecycleBinPage struct {
	Items      []MetricBoardRecycleBinEntry `json:"items"`
	NextCursor string                       `json:"nextCursor,omitempty"`
}

const metricBoardRecycleSelect = `SELECT id,space_id,COALESCE(project_id,''),name,revision,deleted_at,COALESCE(deleted_by_member_id,'')
	FROM metric_boards WHERE tenant_id=$1 AND deleted_at IS NOT NULL`

func scanMetricBoardRecycleEntry(row scanner) (MetricBoardRecycleBinEntry, error) {
	var entry MetricBoardRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.SpaceID, &entry.ProjectID, &entry.Name, &entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID)
	if entry.DeletedAt != nil {
		stamp := entry.DeletedAt.UTC()
		entry.DeletedAt = &stamp
	}
	return entry, err
}

func (s *Store) MetricBoardRecycleBin(ctx context.Context, actor Principal, scope MetricBoardScope,
	input RecordPageQuery,
) (MetricBoardRecycleBinPage, error) {
	if actor.IsApplication() {
		return MetricBoardRecycleBinPage{}, applicationOperationForbidden()
	}
	if err := validateMetricBoardScope(scope); err != nil {
		return MetricBoardRecycleBinPage{}, err
	}
	limit, position, err := recycleBinPagination(input, actor, "metric_board", scope.SpaceID+"/"+scope.ProjectID)
	if err != nil {
		return MetricBoardRecycleBinPage{}, err
	}
	if position.DeletedAt != nil && !ValidMetricBoardID(position.ID) {
		return MetricBoardRecycleBinPage{}, invalid("invalid_cursor", "回收站分页标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricBoardRecycleBinPage{}, err
	}
	defer tx.Rollback()
	scope, role, err := resolveMetricBoardScope(ctx, tx, actor, scope, false)
	if err != nil {
		return MetricBoardRecycleBinPage{}, err
	}
	if role != "admin" {
		return MetricBoardRecycleBinPage{}, scope.adminError(false)
	}
	query := metricBoardRecycleSelect + ` AND space_id=$2
		AND ($3::timestamptz IS NULL OR (deleted_at,id)<($3,NULLIF($4,'')::uuid))`
	args := []any{actor.TenantID, scope.SpaceID, position.DeletedAt, position.ID, limit + 1}
	if scope.ProjectID == "" {
		query += ` AND project_id IS NULL`
	} else {
		query += ` AND project_id=$6`
		args = append(args, scope.ProjectID)
	}
	items, err := queryRows(ctx, tx, scanMetricBoardRecycleEntry, query+` ORDER BY deleted_at DESC,id DESC LIMIT $5`, args...)
	if err != nil {
		return MetricBoardRecycleBinPage{}, err
	}
	page := MetricBoardRecycleBinPage{Items: sliceOrEmpty(items)}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, *last.DeletedAt)
		if err != nil {
			return MetricBoardRecycleBinPage{}, err
		}
	}
	return page, tx.Commit()
}

func (s *Store) DeleteMetricBoard(ctx context.Context, actor Principal, id string, revision int64) error {
	ctx = s.withSearchWriter(ctx)
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if revision < 1 {
		return invalid("invalid_metric_board", "请选择当前度量看板修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	board, err := findMetricBoard(ctx, tx, actor, id, true)
	if err != nil {
		return err
	}
	if !board.CanDelete {
		return board.adminError(false)
	}
	if board.Revision != revision {
		return staleMetricBoardRevision()
	}
	err = tx.QueryRowContext(ctx, `UPDATE metric_boards SET deleted_at=clock_timestamp(),deleted_by_member_id=$4,
		updated_by_member_id=$4,revision=revision+1
		WHERE (tenant_id,id,revision)=($1,$2,$3) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, id, revision, actor.MemberID).Scan(&board.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return staleMetricBoardRevision()
	}
	if err != nil {
		return err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, board.ProjectID, "dashboard", board.ID, ""); err != nil {
		return err
	}
	if err := s.appendMetricBoardEvent(ctx, tx, actor, board, "deleted"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RestoreMetricBoardFromRecycleBin(ctx context.Context, actor Principal, id string, revision int64) (MetricBoardRecycleBinEntry, error) {
	ctx = s.withSearchWriter(ctx)
	if actor.IsApplication() {
		return MetricBoardRecycleBinEntry{}, applicationOperationForbidden()
	}
	if !ValidMetricBoardID(id) || revision < 1 {
		return MetricBoardRecycleBinEntry{}, invalid("invalid_metric_board", "请选择有效的度量看板和当前修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MetricBoardRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return MetricBoardRecycleBinEntry{}, err
	}
	scope, err := readMetricBoardScope(ctx, tx, actor.TenantID, id, true)
	if err != nil {
		return MetricBoardRecycleBinEntry{}, err
	}
	scope, role, err := resolveMetricBoardScope(ctx, tx, actor, scope, true)
	if err != nil {
		return MetricBoardRecycleBinEntry{}, metricBoardScopeError(err)
	}
	if role != "admin" {
		return MetricBoardRecycleBinEntry{}, scope.adminError(false)
	}
	entry, err := scanMetricBoardRecycleEntry(tx.QueryRowContext(ctx, metricBoardRecycleSelect+`
		AND (id,space_id)=($2,$3) AND project_id IS NOT DISTINCT FROM NULLIF($4,'') FOR UPDATE`,
		actor.TenantID, id, scope.SpaceID, scope.ProjectID))
	if errors.Is(err, sql.ErrNoRows) {
		return MetricBoardRecycleBinEntry{}, metricBoardMissing()
	}
	if err != nil {
		return MetricBoardRecycleBinEntry{}, err
	}
	if entry.Revision != revision {
		return MetricBoardRecycleBinEntry{}, staleMetricBoardRevision()
	}
	err = tx.QueryRowContext(ctx, `UPDATE metric_boards SET deleted_at=NULL,deleted_by_member_id=NULL,updated_by_member_id=$4,revision=revision+1
		WHERE (tenant_id,id,revision)=($1,$2,$3) AND deleted_at IS NOT NULL RETURNING revision`,
		actor.TenantID, id, revision, actor.MemberID).Scan(&entry.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return MetricBoardRecycleBinEntry{}, staleMetricBoardRevision()
	}
	if err != nil {
		return MetricBoardRecycleBinEntry{}, err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, entry.ProjectID, "dashboard", entry.ID, entry.Name); err != nil {
		return MetricBoardRecycleBinEntry{}, err
	}
	board := MetricBoard{MetricBoardScope: entry.MetricBoardScope, ID: entry.ID, Revision: entry.Revision}
	if err := s.appendMetricBoardEvent(ctx, tx, actor, board, "restored"); err != nil {
		return MetricBoardRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}
