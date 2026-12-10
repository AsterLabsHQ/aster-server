package store

import "ones.local/backend/internal/notificationkit"

type MetricChartRef = notificationkit.MetricChartRef

const (
	metricChartDetailOwner  = "work_item_type_detail"
	metricChartLiveMode     = "live"
	metricChartSnapshotMode = "snapshot"
)

func normalizeMetricChartUpdateMode(mode string) (string, error) {
	switch mode {
	case "", metricChartLiveMode:
		return metricChartLiveMode, nil
	case metricChartSnapshotMode:
		return metricChartSnapshotMode, nil
	default:
		return "", invalid("invalid_metric_chart_update_mode", "图表更新方式须为实时或快照")
	}
}
