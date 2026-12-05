package store

import (
	"context"
	"database/sql"
	"net/url"
	"slices"
	"strconv"

	"ones.local/backend/internal/authz"
)

type savedMetricChartData struct {
	name     string
	query    PanoramaMetricQueryInput
	buckets  []PanoramaMetricBucket
	snapshot *MetricChartSnapshotSummary
}

func readSavedMetricChartData(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, ref MetricChartRef) (savedMetricChartData, error) {
	switch ref.Kind {
	case metricChartPanoramaViewOwner:
		view, err := findPanoramaMetricReadView(ctx, tx, actor, ref.ViewID)
		if err != nil {
			return savedMetricChartData{}, err
		}
		chart, err := findMetricChart(ctx, tx, actor.TenantID, panoramaMetricChartOwner(view.ID), ref.ChartID)
		if err != nil {
			return savedMetricChartData{}, err
		}
		result, err := evaluatePanoramaMetricChart(ctx, tx, holidays, actor, view, chart)
		return savedMetricChartData{name: chart.Name, query: *chart.Query, buckets: result.Buckets, snapshot: result.Snapshot}, err
	case metricChartProjectViewOwner:
		view, chart, err := findProjectViewMetricChart(ctx, tx, actor, ref.ProjectID, ref.ViewID, ref.ChartID)
		if err != nil {
			return savedMetricChartData{}, err
		}
		result, err := evaluateProjectViewMetricChart(ctx, tx, holidays, actor, ref.ProjectID, view, chart)
		return savedMetricChartData{name: chart.Name, query: *chart.Query, buckets: result.Buckets, snapshot: result.Snapshot}, err
	case metricChartBoardOwner:
		board, chart, err := findMetricBoardChart(ctx, tx, actor, ref.BoardID, ref.ChartID)
		if err != nil {
			return savedMetricChartData{}, err
		}
		result, err := evaluateMetricBoardChart(ctx, tx, holidays, actor, board, chart)
		return savedMetricChartData{name: chart.Name, query: *chart.Query, buckets: result.Buckets, snapshot: result.Snapshot}, err
	case metricChartDetailOwner:
		detail, err := loadRecordDetailMetricContext(ctx, tx, holidays, actor, ref.ProjectID, ref.RecordID)
		if err != nil {
			return savedMetricChartData{}, err
		}
		chart, err := detail.findChart(ref.ChartID)
		if err != nil {
			return savedMetricChartData{}, err
		}
		result, err := detail.evaluateChart(ctx, ref.ChartID, chart)
		return savedMetricChartData{name: chart.Name, query: chart.Query, buckets: result.Buckets, snapshot: result.Snapshot}, err
	default:
		return savedMetricChartData{}, invalid("invalid_metric_chart_ref", "请选择有效的图表归属")
	}
}

func (authority metricDigestChannelAuthority) readChart(ctx context.Context, tx *sql.Tx, ref MetricChartRef) (savedMetricChartData, error) {
	actor := authority.installation.principal()
	if !authority.matches(tx, actor.TenantID, authority.projectID, authority.spaceID) || !slices.Contains(authority.charts, ref) {
		return savedMetricChartData{}, automationAuthorityUnavailable()
	}
	publisherChart, err := authority.publisher.resolveChart(ctx, tx, ref)
	if err != nil {
		return savedMetricChartData{}, err
	}
	read := &metricDigestChartRead{
		installation: authority.installation, spaceID: authority.spaceID,
		ref: ref, projects: metricDigestChartProjects(publisherChart),
	}
	chart, err := resolveMetricSnapshotChart(context.WithValue(ctx, metricDigestChartReadKey{}, read), tx, authority.holidays, actor, ref, false)
	if err != nil {
		return savedMetricChartData{}, err
	}
	if chart.sourceError != nil {
		return savedMetricChartData{}, chart.sourceError
	}
	projects := metricDigestChartProjects(chart)
	for _, projectID := range projects {
		if !slices.Contains(read.projects, projectID) {
			return savedMetricChartData{}, automationAuthorityUnavailable()
		}
	}
	if err := lockMetricDigestProjectGrants(ctx, tx, authority.installation.subject, projects); err != nil {
		return savedMetricChartData{}, err
	}
	if err := lockMetricDigestPublisherMemberships(ctx, tx, authority.publisher.subject, projects); err != nil {
		return savedMetricChartData{}, err
	}
	audience, err := authz.NewProjectPublicAudience(actor.TenantID, projects)
	if err != nil {
		return savedMetricChartData{}, metricSnapshotRequiresPublicQuery()
	}
	return readPublicMetricDigestChart(ctx, tx, actor.TenantID, chart, audience)
}

func metricDigestChartProjects(chart metricSnapshotChart) []string {
	projects := chart.plan.publicMetricScope.proof.ProjectIDs
	if projectID := chart.scope.ProjectID; projectID != "" && !slices.Contains(projects, projectID) {
		projects = append(slices.Clone(projects), projectID)
	}
	return projects
}

func readPublicMetricDigestChart(ctx context.Context, tx *sql.Tx, tenantID string, chart metricSnapshotChart,
	audience authz.ProjectPublicAudience,
) (savedMetricChartData, error) {
	if chart.plan.publicMetricScope == nil || chart.plan.publicMetricScope.tenantID != tenantID {
		return savedMetricChartData{}, metricSnapshotRequiresPublicQuery()
	}
	for _, projectID := range metricDigestChartProjects(chart) {
		if !audience.Allows(tenantID, projectID) {
			return savedMetricChartData{}, metricSnapshotRequiresPublicQuery()
		}
	}
	data := savedMetricChartData{name: chart.chart.Name, query: chart.plan.input}
	if chart.chart.UpdateMode == metricChartSnapshotMode {
		snapshot, err := readLatestMetricSnapshot(ctx, tx, tenantID, chart)
		if err != nil {
			return savedMetricChartData{}, err
		}
		data.buckets, data.snapshot = snapshot.Result.Buckets, &snapshot.MetricChartSnapshotSummary
		return data, nil
	}
	plan, err := preparePublicMetricPlan(ctx, tx, chart.plan, false)
	if err != nil {
		return savedMetricChartData{}, err
	}
	result, err := queryPreparedPanoramaMetrics(ctx, tx, Principal{TenantID: tenantID}, chart.chart.Revision, plan)
	data.buckets = result.Buckets
	return data, err
}

func metricChartDataHeaders(query PanoramaMetricQueryInput) []string {
	dimensions := metricDimensions(query)
	columns := make([]string, 0, len(dimensions)+1+len(query.Measures))
	for _, dimension := range dimensions {
		name := dimension.Kind
		if dimension.ColumnID != "" {
			name = dimension.ColumnID
		}
		columns = append(columns, "group:"+name)
	}
	columns = append(columns, "row_count")
	for _, measure := range query.Measures {
		columns = append(columns, "metric:"+measure.ID)
	}
	return columns
}

func metricChartDataRow(query PanoramaMetricQueryInput, bucket PanoramaMetricBucket) []*string {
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

func metricChartPath(ref MetricChartRef) string {
	var owner string
	switch ref.Kind {
	case metricChartProjectViewOwner:
		owner = "/projects/" + url.PathEscape(ref.ProjectID) + "/views/" + url.PathEscape(ref.ViewID)
	case metricChartPanoramaViewOwner:
		owner = "/panorama-views/" + url.PathEscape(ref.ViewID)
	case metricChartBoardOwner:
		owner = "/metric-boards/" + url.PathEscape(ref.BoardID)
	}
	return "/open/v1" + owner + "/charts/" + url.PathEscape(ref.ChartID)
}
