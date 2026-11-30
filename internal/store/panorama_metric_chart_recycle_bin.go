package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type PanoramaMetricChartRecycleBinEntry struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Revision          int64     `json:"revision"`
	DeletedAt         time.Time `json:"deletedAt"`
	DeletedByMemberID string    `json:"deletedByMemberId,omitempty"`
}

type PanoramaMetricChartRecycleBinPage struct {
	Items      []PanoramaMetricChartRecycleBinEntry `json:"items"`
	NextCursor string                               `json:"nextCursor,omitempty"`
}

const panoramaMetricChartRecycleSelect = `SELECT id,name,revision,deleted_at,COALESCE(deleted_by_member_id,'')
	FROM panorama_metric_charts WHERE (tenant_id,view_id)=($1,$2) AND deleted_at IS NOT NULL`

func (s *Store) PanoramaMetricChartRecycleBin(ctx context.Context, actor Principal, viewID string,
	input RecordPageQuery,
) (PanoramaMetricChartRecycleBinPage, error) {
	if actor.IsApplication() {
		return PanoramaMetricChartRecycleBinPage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) {
		return PanoramaMetricChartRecycleBinPage{}, invalid("invalid_panorama_metric_chart", "请选择有效的全景视图")
	}
	limit, position, err := recycleBinPagination(input, actor, "panorama_metric_chart", viewID)
	if err != nil {
		return PanoramaMetricChartRecycleBinPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaMetricChartRecycleBinPage{}, err
	}
	defer tx.Rollback()
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaMetricChartRecycleBinPage{}, err
	}
	if !view.CanEdit {
		return PanoramaMetricChartRecycleBinPage{}, panoramaViewEditForbidden()
	}
	items, err := queryRows(ctx, tx, scanPanoramaMetricChartRecycleEntry, panoramaMetricChartRecycleSelect+`
		AND ($3::timestamptz IS NULL OR (deleted_at,id)<($3,$4))
		ORDER BY deleted_at DESC,id DESC LIMIT $5`,
		actor.TenantID, view.ID, position.DeletedAt, position.ID, limit+1)
	if err != nil {
		return PanoramaMetricChartRecycleBinPage{}, err
	}
	page := PanoramaMetricChartRecycleBinPage{Items: sliceOrEmpty(items)}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, last.DeletedAt)
		if err != nil {
			return PanoramaMetricChartRecycleBinPage{}, err
		}
	}
	return page, tx.Commit()
}

func (s *Store) RestorePanoramaMetricChartFromRecycleBin(ctx context.Context, actor Principal,
	viewID, chartID string, revision int64,
) (PanoramaMetricChartRecycleBinEntry, error) {
	if actor.IsApplication() {
		return PanoramaMetricChartRecycleBinEntry{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) || !configIdentifier.MatchString(chartID) || revision < 1 {
		return PanoramaMetricChartRecycleBinEntry{}, invalid("invalid_panorama_metric_chart", "请选择有效的全景图表和当前修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PanoramaMetricChartRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	view, err := lockPanoramaMetricChartView(ctx, tx, actor, viewID, false)
	if err != nil {
		return PanoramaMetricChartRecycleBinEntry{}, err
	}
	entry, err := scanPanoramaMetricChartRecycleEntry(tx.QueryRowContext(ctx, panoramaMetricChartRecycleSelect+` AND id=$3`,
		actor.TenantID, view.ID, chartID))
	if errors.Is(err, sql.ErrNoRows) {
		return PanoramaMetricChartRecycleBinEntry{}, missing("panorama_metric_chart_not_found", "全景图表不存在或无法访问")
	}
	if err != nil {
		return PanoramaMetricChartRecycleBinEntry{}, err
	}
	if entry.Revision != revision {
		return PanoramaMetricChartRecycleBinEntry{}, stalePanoramaMetricChartRevision()
	}
	if err := checkPanoramaMetricChartCapacity(ctx, tx, actor.TenantID, view.ID); err != nil {
		return PanoramaMetricChartRecycleBinEntry{}, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE panorama_metric_charts SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1
		WHERE (tenant_id,view_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NOT NULL RETURNING revision`,
		actor.TenantID, view.ID, chartID, revision).Scan(&entry.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return PanoramaMetricChartRecycleBinEntry{}, stalePanoramaMetricChartRevision()
	}
	if err != nil {
		return PanoramaMetricChartRecycleBinEntry{}, err
	}
	chart := PanoramaMetricChart{ID: entry.ID, Revision: entry.Revision}
	if err := appendPanoramaMetricChartEvent(ctx, tx, actor, view, chart, "space.panorama_metric_chart_restored"); err != nil {
		return PanoramaMetricChartRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}

func scanPanoramaMetricChartRecycleEntry(row scanner) (PanoramaMetricChartRecycleBinEntry, error) {
	var entry PanoramaMetricChartRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.Name, &entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID)
	entry.DeletedAt = entry.DeletedAt.UTC()
	return entry, err
}
