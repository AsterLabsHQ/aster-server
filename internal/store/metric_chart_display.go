package store

import (
	"encoding/json"
	"slices"
)

type MetricChartDisplay struct {
	Type       string            `json:"type"`
	Dimensions []int             `json:"dimensions,omitempty"`
	MeasureIDs []string          `json:"measureIds,omitempty"`
	Sort       *MetricChartSort  `json:"sort,omitempty"`
	TopN       int               `json:"topN,omitempty"`
	ShowValues bool              `json:"showValues,omitempty"`
	Pivot      *MetricChartPivot `json:"pivot,omitempty"`
}

type MetricChartSort struct {
	Dimension *int   `json:"dimension,omitempty"`
	MeasureID string `json:"measureId,omitempty"`
	Direction string `json:"direction"`
}

type MetricChartPivot struct {
	RowDimensions    []int `json:"rowDimensions"`
	ColumnDimensions []int `json:"columnDimensions"`
}

type MetricChartPivotResult struct {
	Rows    [][]*string            `json:"rows"`
	Columns [][]*string            `json:"columns"`
	Cells   []MetricChartPivotCell `json:"cells"`
}

type MetricChartPivotCell struct {
	Row      int                `json:"row"`
	Column   int                `json:"column"`
	RowCount int64              `json:"rowCount"`
	Values   map[string]*string `json:"values"`
}

func invalidMetricChartDisplay(message string) error {
	return invalid("invalid_metric_chart_display", message)
}

func cloneMetricChartDisplay(display MetricChartDisplay) MetricChartDisplay {
	display.Dimensions = slices.Clone(display.Dimensions)
	display.MeasureIDs = slices.Clone(display.MeasureIDs)
	if display.Sort != nil {
		sort := *display.Sort
		if sort.Dimension != nil {
			dimension := *sort.Dimension
			sort.Dimension = &dimension
		}
		display.Sort = &sort
	}
	if display.Pivot != nil {
		display.Pivot = &MetricChartPivot{RowDimensions: slices.Clone(display.Pivot.RowDimensions),
			ColumnDimensions: slices.Clone(display.Pivot.ColumnDimensions)}
	}
	return display
}

func normalizeMetricChartDisplay(display MetricChartDisplay, query PanoramaMetricQueryInput) (MetricChartDisplay, error) {
	dimensionCount := len(metricDimensions(query))
	display = cloneMetricChartDisplay(display)
	if len(display.Dimensions) == 0 {
		for index := range dimensionCount {
			display.Dimensions = append(display.Dimensions, index)
		}
	}
	dimensions := make(map[int]bool, len(display.Dimensions))
	for _, dimension := range display.Dimensions {
		if dimension < 0 || dimension >= dimensionCount || dimensions[dimension] {
			return MetricChartDisplay{}, invalidMetricChartDisplay("图表维度须引用不同的查询分组位置")
		}
		dimensions[dimension] = true
	}

	queryMeasures := make(map[string]bool, len(query.Measures))
	for _, measure := range query.Measures {
		queryMeasures[measure.ID] = true
	}
	if len(display.MeasureIDs) == 0 {
		for _, measure := range query.Measures {
			display.MeasureIDs = append(display.MeasureIDs, measure.ID)
		}
	}
	measures := make(map[string]bool, len(display.MeasureIDs))
	for _, id := range display.MeasureIDs {
		if !queryMeasures[id] || measures[id] {
			return MetricChartDisplay{}, invalidMetricChartDisplay("图表度量须引用不同的查询指标")
		}
		measures[id] = true
	}
	if len(measures) < 1 || len(measures) > maxPanoramaMetricMeasures {
		return MetricChartDisplay{}, invalidMetricChartDisplay("请选择 1 至 8 个图表度量")
	}

	if err := validateMetricChartDisplayType(display, dimensionCount); err != nil {
		return MetricChartDisplay{}, err
	}
	if display.TopN < 0 || display.TopN > maxPanoramaMetricBuckets || (display.TopN > 0 && len(dimensions) == 0) {
		return MetricChartDisplay{}, invalidMetricChartDisplay("有分组的图表可设置 1 至 200 的 TopN")
	}
	if display.Sort != nil {
		sort := display.Sort
		switch {
		case sort.Direction != "asc" && sort.Direction != "desc", display.Type == "indicator":
			return MetricChartDisplay{}, invalidMetricChartDisplay("图表排序须使用有效的升序或降序")
		case sort.Dimension != nil && sort.MeasureID == "" && dimensions[*sort.Dimension]:
		case sort.Dimension == nil && measures[sort.MeasureID]:
		default:
			return MetricChartDisplay{}, invalidMetricChartDisplay("图表排序须选择一个已显示的维度或度量")
		}
	}
	return display, nil
}

func validateMetricChartDisplayType(display MetricChartDisplay, queryDimensionCount int) error {
	if display.Type != "pivot" && display.Pivot != nil {
		return invalidMetricChartDisplay("只有透视表可以配置行和列维度")
	}
	dimensions, measures := len(display.Dimensions), len(display.MeasureIDs)
	switch display.Type {
	case "bar", "line", "horizontal_bar", "area":
		if dimensions != queryDimensionCount || dimensions < 1 || dimensions > 2 {
			return invalidMetricChartDisplay("柱状图、条形图、折线图和面积图须显示查询的全部维度，查询须按 1 至 2 个维度分组")
		}
	case "donut", "funnel":
		if dimensions != 1 || queryDimensionCount != 1 || measures != 1 {
			return invalidMetricChartDisplay("环形图和漏斗图须使用一个查询分组维度并显示一个度量")
		}
	case "indicator":
		if queryDimensionCount != 0 || measures != 1 {
			return invalidMetricChartDisplay("指标卡须使用无分组查询并选择一个度量")
		}
	case "table":
		if dimensions > maxPanoramaMetricDimensions {
			return invalidMetricChartDisplay("表格最多显示 4 个分组维度")
		}
	case "pivot":
		if dimensions != queryDimensionCount || !validMetricChartPivotAxes(display.Pivot, queryDimensionCount) {
			return invalidMetricChartDisplay("透视表须用不重叠的行和列轴覆盖全部查询维度")
		}
	default:
		return invalidMetricChartDisplay("请选择有效的指标图表类型")
	}
	return nil
}

func validMetricChartPivotAxes(pivot *MetricChartPivot, dimensionCount int) bool {
	if pivot == nil || len(pivot.RowDimensions) == 0 || len(pivot.ColumnDimensions) == 0 ||
		len(pivot.RowDimensions)+len(pivot.ColumnDimensions) != dimensionCount || dimensionCount > maxPanoramaMetricDimensions {
		return false
	}
	seen := make([]bool, dimensionCount)
	for _, axis := range [][]int{pivot.RowDimensions, pivot.ColumnDimensions} {
		for _, dimension := range axis {
			if dimension < 0 || dimension >= dimensionCount || seen[dimension] {
				return false
			}
			seen[dimension] = true
		}
	}
	return true
}

func applyMetricChartDisplay[V metricViewRevision](display MetricChartDisplay, result *metricResult[V]) error {
	if display.Type != "pivot" {
		result.Pivot = nil
		return nil
	}
	pivot := display.Pivot
	dimensionCount := len(display.Dimensions)
	if !validMetricChartPivotAxes(pivot, dimensionCount) {
		return invalidMetricChartDisplay("透视表的行和列维度配置无效")
	}
	projection := MetricChartPivotResult{Rows: [][]*string{}, Columns: [][]*string{},
		Cells: make([]MetricChartPivotCell, 0, len(result.Buckets))}
	rows, columns := make(map[string]int), make(map[string]int)
	for _, bucket := range result.Buckets {
		if len(bucket.Keys) != dimensionCount {
			return invalidMetricChartDisplay("透视表的维度与查询分组结果不一致")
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
