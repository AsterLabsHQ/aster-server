package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type MetricChartRecycleBinEntry struct {
	ID                string           `json:"id"`
	Name              string           `json:"name"`
	Owner             MetricChartOwner `json:"owner"`
	Revision          int64            `json:"revision"`
	DeletedAt         time.Time        `json:"deletedAt"`
	DeletedByMemberID string           `json:"deletedByMemberId,omitempty"`
}

type MetricChartRecycleBinPage struct {
	Items      []MetricChartRecycleBinEntry `json:"items"`
	NextCursor string                       `json:"nextCursor,omitempty"`
}

const panoramaMetricChartRecycleSelect = `SELECT id,name,owner_kind,panorama_view_id,revision,deleted_at,COALESCE(deleted_by_member_id,'')
	FROM metric_charts WHERE ` + panoramaMetricChartScope + ` AND deleted_at IS NOT NULL`

func (s *Store) PanoramaMetricChartRecycleBin(ctx context.Context, actor Principal, viewID string,
	input RecordPageQuery,
) (MetricChartRecycleBinPage, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinPage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) {
		return MetricChartRecycleBinPage{}, invalid("invalid_metric_chart", "请选择有效的全景视图")
	}
	limit, position, err := recycleBinPagination(input, actor, "metric_chart:"+metricChartPanoramaViewOwner, viewID)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	if position.DeletedAt != nil && !ValidMetricChartID(position.ID) {
		return MetricChartRecycleBinPage{}, invalid("invalid_cursor", "回收站分页标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	defer tx.Rollback()
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	if !view.CanEdit {
		return MetricChartRecycleBinPage{}, panoramaViewEditForbidden()
	}
	items, err := queryRows(ctx, tx, scanPanoramaMetricChartRecycleEntry, panoramaMetricChartRecycleSelect+`
		AND ($3::timestamptz IS NULL OR (deleted_at,id)<($3,NULLIF($4,'')::uuid))
		ORDER BY deleted_at DESC,id DESC LIMIT $5`,
		actor.TenantID, view.ID, position.DeletedAt, position.ID, limit+1)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	page := MetricChartRecycleBinPage{Items: sliceOrEmpty(items)}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, last.DeletedAt)
		if err != nil {
			return MetricChartRecycleBinPage{}, err
		}
	}
	return page, tx.Commit()
}

func (s *Store) RestorePanoramaMetricChartFromRecycleBin(ctx context.Context, actor Principal,
	viewID, chartID string, revision int64,
) (MetricChartRecycleBinEntry, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinEntry{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) || !ValidMetricChartID(chartID) || revision < 1 {
		return MetricChartRecycleBinEntry{}, invalid("invalid_metric_chart", "请选择有效的全景图表和当前修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	view, err := lockPanoramaMetricChartView(ctx, tx, actor, viewID, false)
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	entry, err := scanPanoramaMetricChartRecycleEntry(tx.QueryRowContext(ctx, panoramaMetricChartRecycleSelect+` AND id=$3`,
		actor.TenantID, view.ID, chartID))
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChartRecycleBinEntry{}, missing("metric_chart_not_found", "全景图表不存在或无法访问")
	}
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	if entry.Revision != revision {
		return MetricChartRecycleBinEntry{}, stalePanoramaMetricChartRevision()
	}
	if err := checkPanoramaMetricChartCapacity(ctx, tx, actor.TenantID, view.ID); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE metric_charts SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1
		WHERE `+panoramaMetricChartScope+` AND (id,revision)=($3,$4) AND deleted_at IS NOT NULL RETURNING revision`,
		actor.TenantID, view.ID, chartID, revision).Scan(&entry.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChartRecycleBinEntry{}, stalePanoramaMetricChartRevision()
	}
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	chart := MetricChart{ID: entry.ID, Owner: entry.Owner, Revision: entry.Revision}
	if err := appendPanoramaMetricChartEvent(ctx, tx, actor, view, chart, "space.metric_chart_restored"); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}

func scanPanoramaMetricChartRecycleEntry(row scanner) (MetricChartRecycleBinEntry, error) {
	var entry MetricChartRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.Name, &entry.Owner.Kind, &entry.Owner.ID, &entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID)
	entry.DeletedAt = entry.DeletedAt.UTC()
	return entry, err
}
