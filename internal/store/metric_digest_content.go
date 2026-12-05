package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"time"
	"unicode/utf8"
)

const (
	maxMetricDigestTableRows = 3
	maxMetricDigestCellBytes = 128
)

type MetricDigestContent struct {
	ScheduledFor time.Time           `json:"scheduledFor"`
	Charts       []MetricDigestChart `json:"charts"`
}

type MetricDigestChart struct {
	Available bool                        `json:"available"`
	Chart     *MetricChartRef             `json:"chart,omitempty"`
	Name      string                      `json:"name"`
	URL       string                      `json:"url,omitempty"`
	Columns   []string                    `json:"columns,omitempty"`
	Rows      [][]*string                 `json:"rows,omitempty"`
	Truncated bool                        `json:"truncated,omitempty"`
	Snapshot  *MetricChartSnapshotSummary `json:"snapshot,omitempty"`
}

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
				if cell != nil && len(*cell) > maxMetricDigestCellBytes {
					value := trimMetricDigestText(*cell, maxMetricDigestCellBytes)
					row[i], section.Truncated = &value, true
				}
			}
			section.Rows = append(section.Rows, row)
		}
		digest.Charts = append(digest.Charts, section)
	}
	return NotificationContent{Title: title, MetricDigest: digest}, nil
}

func trimMetricDigestText(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	const ellipsis = "…"
	end := maxBytes - len(ellipsis)
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + ellipsis
}

func notificationMetricDigestBaseURL(workItemPattern string) string {
	workItemURL, err := url.Parse(notificationWorkItemURL(workItemPattern, "project", "record"))
	if err != nil || workItemURL == nil {
		return ""
	}
	if workItemURL.Scheme != "https" || workItemURL.Host == "" || len(workItemURL.Host) > 260 {
		return ""
	}
	return "https://" + workItemURL.Host
}
