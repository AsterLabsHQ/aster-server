package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/definitionkit/configengine"
)

type metricSnapshotChart struct {
	scope       metricSnapshotScope
	chart       MetricChart
	plan        panoramaMetricPlan
	sourceScope string
	queryScope  string
	sourceError error
}

func resolveMetricSnapshotChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, ref MetricChartRef, write bool) (metricSnapshotChart, error) {
	switch ref.Kind {
	case metricChartPanoramaViewOwner:
		return panoramaSnapshotChart(ctx, tx, holidays, actor, ref, write)
	case metricChartProjectViewOwner:
		return projectViewSnapshotChart(ctx, tx, holidays, actor, ref, write)
	case metricChartBoardOwner:
		return boardSnapshotChart(ctx, tx, holidays, actor, ref, write)
	case metricChartDetailOwner:
		return detailSnapshotChart(ctx, tx, holidays, actor, ref, write)
	default:
		return metricSnapshotChart{}, invalid("invalid_metric_chart_ref", "请选择有效的图表归属")
	}
}

func panoramaSnapshotChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, ref MetricChartRef, write bool) (metricSnapshotChart, error) {
	var view PanoramaView
	var err error
	if write {
		view, err = lockPanoramaMetricChartView(ctx, tx, actor, ref.ViewID, false)
	} else {
		view, err = findPanoramaMetricReadView(ctx, tx, actor, ref.ViewID)
	}
	if err != nil {
		return metricSnapshotChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, actor.TenantID, panoramaMetricChartOwner(view.ID), ref.ChartID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	view, err = applyPanoramaMetricPublication(ctx, tx, actor, chart.PanoramaPublication, view)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	plan, prepareErr := preparePanoramaMetrics(ctx, tx, holidays, actor, view, *chart.Query, true)
	if prepareErr == nil && !panoramaPublicationPlanComplete(view.Sources, plan.sources) {
		prepareErr = metricBoardSourceUnavailable()
	}
	return newMetricSnapshotChart(actor, metricSnapshotScope{Ref: ref, SpaceID: view.SpaceID}, chart, plan,
		panoramaSnapshotSourceProjects(view.Sources), panoramaSnapshotSourcePairs(view.Sources), chart.PanoramaPublication,
		panoramaMetricChartQueryError(prepareErr))
}

func projectViewSnapshotChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, ref MetricChartRef, write bool) (metricSnapshotChart, error) {
	view, err := findProjectViewMetricOwner(ctx, tx, actor, ref.ProjectID, ref.ViewID, write)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, actor.TenantID, projectViewMetricChartOwner(ref.ProjectID, view.ID), ref.ChartID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	plan, prepareErr := prepareProjectViewMetricPlan(ctx, tx, holidays, actor, ref.ProjectID, view, *chart.Query, false)
	return newMetricSnapshotChart(actor, metricSnapshotScope{Ref: ref, ProjectID: ref.ProjectID}, chart, plan,
		[]string{ref.ProjectID}, view.TypeID, view.Revision, projectViewMetricChartQueryError(prepareErr))
}

func boardSnapshotChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, ref MetricChartRef, write bool) (metricSnapshotChart, error) {
	board, err := findMetricBoard(ctx, tx, actor, ref.BoardID, write)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, actor.TenantID, metricBoardChartOwner(board.ID), ref.ChartID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	scope := metricSnapshotScope{Ref: ref, ProjectID: board.ProjectID, SpaceID: board.SpaceID}
	source := chart.BoardSettings.Source
	plan, err := prepareMetricBoardChartPlan(ctx, tx, holidays, actor, board, source, chart.PanoramaPublication, true, *chart.Query, false)
	err = metricBoardChartQueryError(err)
	if err != nil {
		return newMetricSnapshotChart(actor, scope, chart, plan, nil, nil, nil, err)
	}
	projects, sourceScope, viewCriteria, err := snapshotBoardSources(ctx, tx, actor, source, chart.PanoramaPublication)
	return newMetricSnapshotChart(actor, scope, chart, plan, projects, sourceScope,
		[]any{board.Filters, source, viewCriteria}, metricBoardSourceError(err))
}

func snapshotBoardSources(ctx context.Context, tx *sql.Tx, actor Principal, source MetricBoardChartSource, publication *panoramaMetricSourcePublication) ([]string, any, any, error) {
	switch source.Kind {
	case metricBoardSourceCrossProject:
		return panoramaSnapshotSourceProjects(source.Sources), panoramaSnapshotSourcePairs(source.Sources), 0, nil
	case metricBoardSourcePanoramaView:
		view, err := findPanoramaMetricReadView(ctx, tx, actor, source.ViewID)
		if err != nil {
			return nil, nil, nil, err
		}
		view, err = applyPanoramaMetricPublication(ctx, tx, actor, publication, view)
		if err != nil {
			return nil, nil, nil, err
		}
		return panoramaSnapshotSourceProjects(view.Sources), []any{source.ViewID, panoramaSnapshotSourcePairs(view.Sources)}, publication, nil
	case metricBoardSourceProjectView:
		view, err := findProjectViewMetricOwner(ctx, tx, actor, source.ProjectID, source.ViewID, false)
		return []string{source.ProjectID}, []string{source.ProjectID, source.ViewID, view.TypeID}, view.Revision, err
	default:
		return []string{source.ProjectID}, source.ProjectID, 0, nil
	}
}

func detailSnapshotChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, ref MetricChartRef, write bool) (metricSnapshotChart, error) {
	if write {
		if _, _, err := manageProjectConfiguration(ctx, tx, actor, ref.ProjectID, true); err != nil {
			return metricSnapshotChart{}, err
		}
	}
	detail, err := loadRecordDetailMetricContext(ctx, tx, holidays, actor, ref.ProjectID, ref.RecordID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	definition, err := detail.findChart(ref.ChartID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	chart := MetricChart{ID: ref.ChartID, Name: definition.Name, Revision: detail.definitionRevision,
		Owner: MetricChartOwner{Kind: metricChartDetailOwner, ID: detail.kind.ID, ProjectID: ref.ProjectID},
		Query: &definition.Query, Display: &definition.Display, UpdateMode: definition.UpdateMode}
	plan, _, prepareErr := detail.prepareChart(ctx, definition)
	scope := metricSnapshotScope{Ref: ref, ProjectID: ref.ProjectID, SpaceID: detail.project.SpaceID, AnchorTypeID: detail.kind.ID}
	return newMetricSnapshotChart(actor, scope, chart, plan, []string{ref.ProjectID}, definition.Source, nil, prepareErr)
}

func newMetricSnapshotChart(actor Principal, scope metricSnapshotScope, chart MetricChart, plan panoramaMetricPlan,
	projectIDs []string, sources any, criteria any, prepareErr error,
) (metricSnapshotChart, error) {
	result := metricSnapshotChart{scope: scope, chart: chart, plan: plan}
	if prepareErr == nil {
		_, displayErr := configengine.NormalizeMetricChartDisplay(*chart.Display, plan.input)
		prepareErr = panoramaMetricChartQueryError(displayErr)
	}
	if prepareErr != nil {
		var domain *Error
		if errors.As(prepareErr, &domain) && (domain.Code == "metric_chart_unavailable" || domain.Code == "application_operation_forbidden") {
			result.sourceError = prepareErr
			return result, nil
		}
		return metricSnapshotChart{}, prepareErr
	}
	source, err := json.Marshal([]any{scope.Ref.Kind, sources})
	if err != nil {
		return metricSnapshotChart{}, err
	}
	query, err := json.Marshal([]any{scope.Ref.Kind, sources, criteria, *chart.Query, *chart.Display})
	if err != nil {
		return metricSnapshotChart{}, err
	}
	result.sourceScope, result.queryScope = recordQueryChecksum(source), recordQueryChecksum(query)
	authorizeMetricSnapshotPlan(&result.plan, actor.TenantID, projectIDs)
	return result, nil
}

func panoramaSnapshotSourceProjects(sources []PanoramaViewSource) []string {
	projects := make([]string, 0, len(sources))
	for _, source := range sources {
		projects = append(projects, source.ProjectID)
	}
	return projects
}

func panoramaSnapshotSourcePairs(sources []PanoramaViewSource) [][2]string {
	pairs := make([][2]string, 0, len(sources))
	for _, source := range sources {
		pairs = append(pairs, [2]string{source.ProjectID, source.TypeID})
	}
	return pairs
}
