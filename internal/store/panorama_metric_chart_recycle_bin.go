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

const metricChartRecycleColumns = `SELECT id,name,` + metricChartOwnerColumns + `,revision,deleted_at,COALESCE(deleted_by_member_id,'')
	FROM metric_charts WHERE `

func (s *Store) PanoramaMetricChartRecycleBin(ctx context.Context, actor Principal, viewID string,
	input RecordPageQuery,
) (MetricChartRecycleBinPage, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinPage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) {
		return MetricChartRecycleBinPage{}, invalid("invalid_metric_chart", "请选择有效的全景视图")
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
	page, err := listDeletedMetricCharts(ctx, tx, actor, panoramaMetricChartOwner(view.ID), input)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	return page, tx.Commit()
}

func (s *Store) RestorePanoramaMetricChartFromRecycleBin(ctx context.Context, actor Principal,
	viewID, chartID string, revision int64,
) (MetricChartRecycleBinEntry, error) {
	ctx = s.withSearchWriter(ctx)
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
	entry, err := restoreMetricChart(ctx, tx, actor.TenantID, panoramaMetricChartOwner(view.ID), chartID, revision)
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	chart := MetricChart{ID: entry.ID, Owner: entry.Owner, Revision: entry.Revision}
	if err := s.appendPanoramaMetricChartEvent(ctx, tx, actor, view, chart, "restored"); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}

func listDeletedMetricCharts(ctx context.Context, tx *sql.Tx, actor Principal, owner MetricChartOwner,
	input RecordPageQuery,
) (MetricChartRecycleBinPage, error) {
	limit, position, err := recycleBinPagination(input, actor, "metric_chart:"+owner.Kind, owner.ProjectID+"/"+owner.ID)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	if position.DeletedAt != nil && !ValidMetricChartID(position.ID) {
		return MetricChartRecycleBinPage{}, invalid("invalid_cursor", "回收站分页标识无效")
	}
	items, err := queryRows(ctx, tx, scanMetricChartRecycleEntry, metricChartRecycleColumns+owner.where()+`
		AND deleted_at IS NOT NULL AND ($4::timestamptz IS NULL OR (deleted_at,id)<($4,NULLIF($5,'')::uuid))
		ORDER BY deleted_at DESC,id DESC LIMIT $6`, owner.args(actor.TenantID, position.DeletedAt, position.ID, limit+1)...)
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
	return page, nil
}

func restoreMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, owner MetricChartOwner, chartID string, revision int64) (MetricChartRecycleBinEntry, error) {
	entry, err := scanMetricChartRecycleEntry(tx.QueryRowContext(ctx, metricChartRecycleColumns+owner.where()+` AND deleted_at IS NOT NULL AND id=$4`,
		owner.args(tenantID, chartID)...))
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChartRecycleBinEntry{}, metricChartNotFound()
	}
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	if entry.Revision != revision {
		return MetricChartRecycleBinEntry{}, staleMetricChartRevision()
	}
	if err := checkMetricChartCapacity(ctx, tx, tenantID, owner); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE metric_charts SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1
		WHERE `+owner.where()+` AND (id,revision)=($4,$5) AND deleted_at IS NOT NULL RETURNING revision`,
		owner.args(tenantID, chartID, revision)...).Scan(&entry.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChartRecycleBinEntry{}, staleMetricChartRevision()
	}
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	if err := writeCatalogSearchTitle(ctx, tx, tenantID, entry.Owner.ProjectID, "chart", entry.ID, entry.Name); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	return entry, nil
}

func scanMetricChartRecycleEntry(row scanner) (MetricChartRecycleBinEntry, error) {
	var entry MetricChartRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.Name, &entry.Owner.Kind, &entry.Owner.ID, &entry.Owner.ProjectID,
		&entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID)
	entry.DeletedAt = entry.DeletedAt.UTC()
	return entry, err
}
