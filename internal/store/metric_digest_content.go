package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ones.local/backend/internal/notificationkit"
)

const (
	maxMetricDigestTableRows = 3
)

type MetricDigestContent = notificationkit.MetricDigestContent
type MetricDigestChart = notificationkit.MetricDigestChart

func renderMemberMetricDigest(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, title string, refs []MetricChartRef,
	scheduledFor time.Time, baseURL string,
) (NotificationContent, error) {
	return renderMetricDigest(title, refs, scheduledFor, baseURL, func(ref MetricChartRef) (savedMetricChartData, error) {
		return readSavedMetricChartData(ctx, tx, holidays, actor, ref)
	})
}

func renderMetricDigest(title string, refs []MetricChartRef, scheduledFor time.Time, baseURL string,
	read func(MetricChartRef) (savedMetricChartData, error),
) (NotificationContent, error) {
	digest := &MetricDigestContent{ScheduledFor: scheduledFor.UTC(), Charts: make([]MetricDigestChart, 0, len(refs))}
	for _, ref := range refs {
		values, err := read(ref)
		if err != nil {
			var domain *Error
			if !errors.As(err, &domain) {
				return NotificationContent{}, err
			}
			digest.Charts = append(digest.Charts, MetricDigestChart{Name: "图表不可用"})
			continue
		}
		path := metricChartPath(ref)
		section := MetricDigestChart{Available: true, Chart: &ref, Name: values.name, URL: baseURL + path,
			Columns: metricChartDataHeaders(values.query), Snapshot: values.snapshot,
			Truncated: len(values.buckets) > maxMetricDigestTableRows}
		for _, bucket := range values.buckets[:min(len(values.buckets), maxMetricDigestTableRows)] {
			row := metricChartDataRow(values.query, bucket)
			for i, cell := range row {
				if cell != nil && len(*cell) > notificationkit.MaxMetricDigestCellBytes {
					value := notificationkit.TrimMetricDigestText(*cell, notificationkit.MaxMetricDigestCellBytes)
					row[i], section.Truncated = &value, true
				}
			}
			section.Rows = append(section.Rows, row)
		}
		digest.Charts = append(digest.Charts, section)
	}
	return NotificationContent{Title: title, MetricDigest: digest}, nil
}
