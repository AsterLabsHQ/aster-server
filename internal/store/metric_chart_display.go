package store

import (
	"encoding/json"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/viewskit"
)

type (
	MetricChartDisplay     = viewskit.MetricChartDisplay
	MetricChartSort        = viewskit.MetricChartSort
	MetricChartPivot       = viewskit.MetricChartPivot
	MetricChartPivotResult = viewskit.MetricChartPivotResult
	MetricChartPivotCell   = viewskit.MetricChartPivotCell
)

func applyMetricChartDisplay[V metricViewRevision](display MetricChartDisplay, result *metricResult[V]) error {
	if display.Type != "pivot" {
		result.Pivot = nil
		return nil
	}
	pivot := display.Pivot
	dimensionCount := len(display.Dimensions)
	if !configengine.ValidMetricChartPivotAxes(pivot, dimensionCount) {
		return configengine.InvalidMetricChartDisplay("透视表的行和列维度配置无效")
	}
	projection := MetricChartPivotResult{Rows: [][]*string{}, Columns: [][]*string{},
		Cells: make([]MetricChartPivotCell, 0, len(result.Buckets))}
	rows, columns := make(map[string]int), make(map[string]int)
	for _, bucket := range result.Buckets {
		if len(bucket.Keys) != dimensionCount {
			return configengine.InvalidMetricChartDisplay("透视表的维度与查询分组结果不一致")
		}
		cell := MetricChartPivotCell{
			Row:      metricChartAxisIndex(pivot.RowDimensions, bucket.Keys, rows, &projection.Rows),
			Column:   metricChartAxisIndex(pivot.ColumnDimensions, bucket.Keys, columns, &projection.Columns),
			RowCount: bucket.RowCount,
			Values:   make(map[string]*string, len(display.MeasureIDs)),
		}
		for _, id := range display.MeasureIDs {
			cell.Values[id] = bucket.Values[id]
		}
		projection.Cells = append(projection.Cells, cell)
	}
	result.Pivot = &projection
	return nil
}

func metricChartAxisIndex(axis []int, keys []*string, known map[string]int, tuples *[][]*string) int {
	tuple := make([]*string, len(axis))
	for index, dimension := range axis {
		tuple[index] = keys[dimension]
	}
	// JSON arrays preserve tuple boundaries and distinguish null from text.
	encoded, _ := json.Marshal(tuple)
	key := string(encoded)
	if index, exists := known[key]; exists {
		return index
	}
	index := len(*tuples)
	known[key] = index
	*tuples = append(*tuples, tuple)
	return index
}
