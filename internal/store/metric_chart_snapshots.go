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

func metricChartSnapshotMissing() error {
	return conflict("metric_chart_snapshot_missing", "当前图表配置暂无快照，请先手动刷新")
}
