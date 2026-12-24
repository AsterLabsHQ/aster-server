package metrics

import "context"

// Reader defines read-only metrics queries.
type Reader interface {
	QueryPanoramaMetrics(ctx context.Context, caller Caller, viewID string, input PanoramaMetricQueryInput) (PanoramaMetricResult, error)
	DrilldownPanoramaMetrics(ctx context.Context, caller Caller, viewID string, input PanoramaMetricDrilldownInput) (PanoramaMetricDrilldownPage, error)
	QueryPanoramaMetricChart(ctx context.Context, caller Caller, viewID, chartID string) (PanoramaMetricResult, error)
	DrilldownPanoramaMetricChart(ctx context.Context, caller Caller, viewID, chartID string, input PanoramaMetricDrilldownInput) (PanoramaMetricDrilldownPage, error)
	QueryProjectViewMetricChart(ctx context.Context, caller Caller, projectID, viewID, chartID string) (ProjectViewMetricResult, error)
	DrilldownProjectViewMetricChart(ctx context.Context, caller Caller, projectID, viewID, chartID string, input ProjectViewMetricDrilldownInput) (ProjectViewMetricDrilldownPage, error)
	QueryMetricBoardChart(ctx context.Context, caller Caller, boardID, chartID string) (MetricBoardChartResult, error)
	DrilldownMetricBoardChart(ctx context.Context, caller Caller, boardID, chartID string, input MetricBoardChartDrilldownInput) (MetricBoardChartDrilldownPage, error)
	RecordDetailMetricCharts(ctx context.Context, caller Caller, projectID, recordID string) ([]MetricChart, error)
	QueryRecordDetailMetricChart(ctx context.Context, caller Caller, projectID, recordID, chartID string) (RecordDetailMetricChartResult, error)
	DrilldownRecordDetailMetricChart(ctx context.Context, caller Caller, projectID, recordID, chartID string, input RecordDetailMetricChartDrilldownInput) (RecordDetailMetricChartDrilldownPage, error)
	MetricChartSnapshotHistory(ctx context.Context, caller Caller, ref MetricChartRef) ([]MetricChartSnapshot, error)
	MetricChartSnapshot(ctx context.Context, caller Caller, snapshotID string) (MetricChartSnapshot, error)
	ExportMetricChartCSV(ctx context.Context, caller Caller, ref MetricChartRef) (ExportResult, error)
	QueryFlowMetrics(ctx context.Context, caller Caller, spaceID string, input FlowMetricsQueryInput) (FlowMetricsResult, error)
}
