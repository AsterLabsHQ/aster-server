package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

type MetricChartSnapshotRefreshInput struct {
	Chart         MetricChartRef `json:"chart"`
	ChartRevision int64          `json:"chartRevision"`
}

func (s *Store) RefreshMetricChartSnapshot(ctx context.Context, actor Principal, input MetricChartSnapshotRefreshInput) (MetricChartSnapshot, error) {
	if actor.IsApplication() {
		return MetricChartSnapshot{}, applicationOperationForbidden()
	}
	if err := validateMetricChartRef(input.Chart); err != nil {
		return MetricChartSnapshot{}, err
	}
	if input.ChartRevision < 1 {
		return MetricChartSnapshot{}, invalid("invalid_revision", "请提供当前图表修订号")
	}
	for range 3 {
		snapshot, err := s.refreshMetricChartSnapshot(ctx, actor, input)
		var postgresError interface{ SQLState() string }
		if !errors.As(err, &postgresError) || postgresError.SQLState() != "40001" {
			return snapshot, err
		}
	}
	return MetricChartSnapshot{}, conflict("metric_chart_snapshot_refresh_conflict", "图表正在刷新，请重新尝试")
}

func (s *Store) refreshMetricChartSnapshot(ctx context.Context, actor Principal, input MetricChartSnapshotRefreshInput) (MetricChartSnapshot, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	defer tx.Rollback()
	chart, err := resolveMetricSnapshotChart(ctx, tx, s.regionalHolidays, actor, input.Chart, true)
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	if chart.chart.Revision != input.ChartRevision {
		return MetricChartSnapshot{}, staleMetricChartRevision()
	}
	if chart.chart.UpdateMode != metricChartSnapshotMode {
		return MetricChartSnapshot{}, conflict("metric_chart_snapshot_mode_required", "请先将图表设置为快照模式")
	}
	if chart.sourceError != nil {
		return MetricChartSnapshot{}, chart.sourceError
	}
	plan, err := preparePublicMetricPlan(ctx, tx, chart.plan, true)
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	metrics, proof, err := capturePublicMetricResult(ctx, tx, plan)
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	display, err := normalizeMetricChartDisplay(*chart.chart.Display, plan.input)
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	if err := applyMetricChartDisplay(display, &metrics); err != nil {
		return MetricChartSnapshot{}, err
	}
	capture := metricSnapshotCapture{ChartRevision: chart.chart.Revision, SourceScope: chart.sourceScope, QueryScope: chart.queryScope, Proof: proof,
		Result: MetricChartSnapshotResult{Buckets: metrics.Buckets, Pivot: metrics.Pivot, Display: display}}
	stored, err := persistMetricSnapshot(ctx, tx, actor.TenantID, chart.scope, actor.MemberID, capture)
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	if err := tx.Commit(); err != nil {
		return MetricChartSnapshot{}, err
	}
	return metricSnapshotProjection(stored, true, true), nil
}

func (s *Store) MetricChartSnapshotHistory(ctx context.Context, actor Principal, ref MetricChartRef) ([]MetricChartSnapshot, error) {
	if err := validateMetricChartRef(ref); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	chart, err := resolveMetricSnapshotChart(ctx, tx, s.regionalHolidays, actor, ref, false)
	if err != nil {
		return nil, err
	}
	snapshots, err := listMetricSnapshots(ctx, tx, actor.TenantID, chart.scope)
	if err != nil {
		return nil, err
	}
	result := make([]MetricChartSnapshot, 0, len(snapshots))
	for _, snapshot := range snapshots {
		available, err := chart.verifyPublicSnapshot(ctx, tx, actor.TenantID, snapshot)
		if err != nil {
			return nil, err
		}
		result = append(result, metricSnapshotProjection(snapshot, available, false))
	}
	return result, tx.Commit()
}

func (s *Store) MetricChartSnapshot(ctx context.Context, actor Principal, snapshotID string) (MetricChartSnapshot, error) {
	if !ValidMetricChartSnapshotID(snapshotID) {
		return MetricChartSnapshot{}, invalid("invalid_metric_chart_snapshot", "请选择有效的图表快照")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	defer tx.Rollback()
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
			return MetricChartSnapshot{}, err
		}
	}
	snapshot, err := loadMetricSnapshot(ctx, tx, actor.TenantID, snapshotID)
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChartSnapshot{}, metricChartSnapshotNotFound()
	}
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	chart, err := resolveMetricSnapshotChart(ctx, tx, s.regionalHolidays, actor, snapshot.Scope.Ref, false)
	if err != nil {
		var domain *Error
		if errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404) {
			return MetricChartSnapshot{}, metricChartSnapshotNotFound()
		}
		return MetricChartSnapshot{}, err
	}
	available, err := chart.verifyPublicSnapshot(ctx, tx, actor.TenantID, snapshot)
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	return metricSnapshotProjection(snapshot, available, true), tx.Commit()
}

func queryLatestMetricSnapshot(ctx context.Context, tx *sql.Tx, actor Principal, ref MetricChartRef) (MetricChartSnapshot, error) {
	chart, err := resolveMetricSnapshotChart(ctx, tx, nil, actor, ref, false)
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	return readLatestMetricSnapshot(ctx, tx, actor.TenantID, chart)
}

func readLatestMetricSnapshot(ctx context.Context, tx *sql.Tx, tenantID string, chart metricSnapshotChart) (MetricChartSnapshot, error) {
	if chart.sourceError != nil {
		return MetricChartSnapshot{}, chart.sourceError
	}
	snapshot, err := latestMetricSnapshot(ctx, tx, tenantID, chart.scope)
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChartSnapshot{}, metricChartSnapshotMissing()
	}
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	if snapshot.QueryScope != chart.queryScope {
		return MetricChartSnapshot{}, metricChartSnapshotMissing()
	}
	available, err := chart.verifyPublicSnapshot(ctx, tx, tenantID, snapshot)
	if err != nil {
		return MetricChartSnapshot{}, err
	}
	if !available {
		return MetricChartSnapshot{}, conflict("metric_chart_snapshot_unavailable", "快照中的公开数据范围已变更，请重新刷新")
	}
	return metricSnapshotProjection(snapshot, true, true), nil
}

func snapshotMetricResult[V metricViewRevision](snapshot MetricChartSnapshot, viewRevision V, chartRevision int64) metricResult[V] {
	return metricResult[V]{ViewRevision: viewRevision, ChartRevision: chartRevision, Buckets: snapshot.Result.Buckets,
		Pivot: snapshot.Result.Pivot, Snapshot: &snapshot.MetricChartSnapshotSummary, PermissionFiltered: true}
}

func (chart metricSnapshotChart) verifyPublicSnapshot(ctx context.Context, tx *sql.Tx, tenantID string, snapshot storedMetricSnapshot) (bool, error) {
	if chart.sourceError != nil || chart.sourceScope != snapshot.SourceScope {
		return false, nil
	}
	proof := snapshot.Proof
	if proof.ProjectIDs == nil || proof.Fields == nil || proof.Records == nil || proof.Nodes == nil ||
		!slices.Equal(chart.plan.publicMetricScope.proof.ProjectIDs, proof.ProjectIDs) {
		return false, nil
	}
	if viewID := metricSnapshotFixedViewID(chart.plan); viewID != "" {
		current, err := validateMetricSnapshotFixedMembers(ctx, tx, tenantID, viewID, proof.FixedMembers)
		if !current || err != nil {
			return false, err
		}
	}
	return validateMetricSnapshotPublicProof(ctx, tx, tenantID, proof)
}

func metricSnapshotProjection(snapshot storedMetricSnapshot, available, includeResult bool) MetricChartSnapshot {
	result := MetricChartSnapshot{MetricChartSnapshotSummary: snapshot.MetricChartSnapshotSummary,
		Chart: snapshot.Scope.Ref, Available: available}
	if available && includeResult {
		result.Result = snapshot.Result
	}
	return result
}

func metricChartSnapshotNotFound() error {
	return missing("metric_chart_snapshot_not_found", "图表快照不存在或无法访问")
}

func metricChartSnapshotMissing() error {
	return conflict("metric_chart_snapshot_missing", "当前图表配置暂无快照，请先手动刷新")
}

func metricChartSnapshotDrilldownUnsupported() error {
	return conflict("metric_chart_snapshot_drilldown_unsupported", "快照图表不支持下钻，请切换到实时查询")
}
