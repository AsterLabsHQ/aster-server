package metrics

import (
	"bytes"
	"encoding/csv"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
)

type savedMetricChartData struct {
	name     string
	query    metricsquery.PanoramaMetricQueryInput
	buckets  []metricsquery.PanoramaMetricBucket
	snapshot *metricsquery.MetricChartSnapshotSummary
}

func encodeMetricChartCSV(data savedMetricChartData) (metricsquery.ExportResult, error) {
	var buffer bytes.Buffer
	writer := csv.NewWriter(&buffer)
	headers := metricChartDataHeaders(data.query)
	for i, header := range headers {
		headers[i] = safeCSVText(header)
	}
	if err := writer.Write(headers); err != nil {
		return metricsquery.ExportResult{}, err
	}

	dimensionCount := len(metricDimensions(data.query))
	values := make([]string, len(headers))
	for _, bucket := range data.buckets {
		clear(values)
		for i, value := range metricChartDataRow(data.query, bucket) {
			if value == nil {
				continue
			}
			values[i] = *value
			if i < dimensionCount {
				values[i] = safeCSVText(values[i])
			}
		}
		if err := writer.Write(values); err != nil {
			return metricsquery.ExportResult{}, err
		}
		if buffer.Len() > maxRecordExportBytes {
			return metricsquery.ExportResult{}, errs.Invalid("metric_chart_export_limit", "图表导出超过 10 MiB，请缩小查询范围")
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return metricsquery.ExportResult{}, err
	}
	if buffer.Len() > maxRecordExportBytes {
		return metricsquery.ExportResult{}, errs.Invalid("metric_chart_export_limit", "图表导出超过 10 MiB，请缩小查询范围")
	}
	return metricsquery.ExportResult{CSV: buffer.Bytes(), Count: len(data.buckets)}, nil
}

func metricChartDataHeaders(query metricsquery.PanoramaMetricQueryInput) []string {
	dimensions := metricDimensions(query)
	columns := make([]string, 0, len(dimensions)+1+len(query.Measures))
	for _, dimension := range dimensions {
		name := dimension.Kind
		if dimension.ColumnID != "" {
			name = dimension.ColumnID
		} else if dimension.Property != "" {
			name = dimension.Property
		}
		if dimension.Granularity != "" {
			name += ":" + dimension.Granularity
		}
		columns = append(columns, "group:"+name)
	}
	columns = append(columns, "row_count")
	for _, measure := range query.Measures {
		columns = append(columns, "metric:"+measure.ID)
	}
	return columns
}

func metricChartDataRow(query metricsquery.PanoramaMetricQueryInput, bucket metricsquery.PanoramaMetricBucket) []*string {
	dimensionCount := len(metricDimensions(query))
	cells := make([]*string, dimensionCount, dimensionCount+1+len(query.Measures))
	copy(cells, bucket.Keys)
	if dimensionCount == 1 && len(bucket.Keys) == 0 {
		cells[0] = bucket.Key
	}
	count := strconv.FormatInt(bucket.RowCount, 10)
	cells = append(cells, &count)
	for _, measure := range query.Measures {
		cells = append(cells, bucket.Values[measure.ID])
	}
	return cells
}

func safeCSVText(value string) string {
	trimmed := strings.TrimLeftFunc(value, func(char rune) bool {
		return unicode.Is(unicode.Cf, char) || unicode.IsSpace(char) && char != '\t' && char != '\r' && char != '\n'
	})
	first, _ := utf8.DecodeRuneInString(trimmed)
	switch first {
	case '=', '+', '-', '@', '＝', '＋', '－', '＠', '\t', '\r', '\n':
		return "'" + value
	default:
		return value
	}
}
