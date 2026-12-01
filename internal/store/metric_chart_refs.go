package store

type MetricChartRef struct {
	Kind      string `json:"kind"`
	ChartID   string `json:"chartId"`
	ProjectID string `json:"projectId,omitempty"`
	ViewID    string `json:"viewId,omitempty"`
	BoardID   string `json:"boardId,omitempty"`
	RecordID  string `json:"recordId,omitempty"`
}

const (
	metricChartDetailOwner  = "work_item_type_detail"
	metricChartLiveMode     = "live"
	metricChartSnapshotMode = "snapshot"
)

func validateMetricChartRef(ref MetricChartRef) error {
	if ValidMetricChartID(ref.ChartID) {
		switch ref.Kind {
		case metricChartPanoramaViewOwner:
			if configIdentifier.MatchString(ref.ViewID) && ref.ProjectID == "" && ref.BoardID == "" && ref.RecordID == "" {
				return nil
			}
		case metricChartProjectViewOwner:
			if configIdentifier.MatchString(ref.ViewID) && configIdentifier.MatchString(ref.ProjectID) && ref.BoardID == "" && ref.RecordID == "" {
				return nil
			}
		case metricChartBoardOwner:
			if ValidMetricBoardID(ref.BoardID) && ref.ProjectID == "" && ref.ViewID == "" && ref.RecordID == "" {
				return nil
			}
		case metricChartDetailOwner:
			if ValidWorkItemID(ref.RecordID) && configIdentifier.MatchString(ref.ProjectID) && ref.ViewID == "" && ref.BoardID == "" {
				return nil
			}
		}
	}
	return invalid("invalid_metric_chart_ref", "请选择有效的图表及其归属")
}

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
