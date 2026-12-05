package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
)

func (s *Store) ExportMetricChartCSV(ctx context.Context, actor Principal, ref MetricChartRef) (RecordExportResult, error) {
	if err := validateMetricChartRef(ref); err != nil {
		return RecordExportResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordExportResult{}, err
	}
	defer tx.Rollback()
	data, err := readSavedMetricChartData(ctx, tx, s.regionalHolidays, actor, ref)
	if err != nil {
		return RecordExportResult{}, err
	}
	export, err := encodeMetricChartCSV(data)
	if err != nil {
		return RecordExportResult{}, err
	}
	return export, tx.Commit()
}

func encodeMetricChartCSV(data savedMetricChartData) (RecordExportResult, error) {
	var buffer bytes.Buffer
	writer := csv.NewWriter(&buffer)
	headers := metricChartDataHeaders(data.query)
	for i, header := range headers {
		headers[i] = safeRecordCSVText(header)
	}
	if err := writer.Write(headers); err != nil {
		return RecordExportResult{}, err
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
				values[i] = safeRecordCSVText(values[i])
			}
		}
		if err := writer.Write(values); err != nil {
			return RecordExportResult{}, err
		}
		if buffer.Len() > maxRecordExportBytes {
			return RecordExportResult{}, invalid("metric_chart_export_limit", "图表导出超过 10 MiB，请缩小查询范围")
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return RecordExportResult{}, err
	}
	if buffer.Len() > maxRecordExportBytes {
		return RecordExportResult{}, invalid("metric_chart_export_limit", "图表导出超过 10 MiB，请缩小查询范围")
	}
	return RecordExportResult{CSV: buffer.Bytes(), Count: len(data.buckets)}, nil
}
