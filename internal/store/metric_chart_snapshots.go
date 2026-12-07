package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"ones.local/backend/internal/viewskit"
)

type MetricChartSnapshotRefreshInput = viewskit.MetricChartSnapshotRefreshInput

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
