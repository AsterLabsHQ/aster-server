package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/viewskit"
)

type (
	MetricBoardChartInput = viewskit.MetricBoardChartInput
	MetricBoardChart      = viewskit.MetricBoardChart
)

func findMetricBoardChart(ctx context.Context, tx *sql.Tx, actor Principal, boardID, chartID string) (MetricBoard, MetricChart, error) {
	board, err := findMetricBoard(ctx, tx, actor, boardID, false)
	if err != nil {
		return MetricBoard{}, MetricChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, actor.TenantID, metricBoardChartOwner(board.ID), chartID)
	return board, chart, err
}

func prepareSavedMetricBoardChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, board MetricBoard, chart MetricChart, execute bool,
) (panoramaMetricPlan, MetricChartDisplay, error) {
	published := actor.IsApplication() || chart.UpdateMode == metricChartSnapshotMode
	plan, err := prepareMetricBoardChartPlan(ctx, tx, holidays, actor, board, chart.BoardSettings.Source, chart.PanoramaPublication, published, *chart.Query, execute)
	if err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, metricBoardChartQueryError(err)
	}
	display, err := configengine.NormalizeMetricChartDisplay(*chart.Display, plan.input)
	return plan, display, metricBoardChartQueryError(err)
}

func projectMetricBoardChart(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard, chart MetricChart) (MetricBoardChart, error) {
	result := MetricBoardChart{MetricChart: chart, Layout: chart.BoardSettings.Layout}
	_, display, err := prepareSavedMetricBoardChart(ctx, tx, nil, actor, board, chart, false)
	if err != nil {
		var problem *Error
		if !errors.As(err, &problem) || (problem.Code != "metric_chart_unavailable" && problem.Code != "application_operation_forbidden") {
			return MetricBoardChart{}, err
		}
		result.Available, result.Query, result.Display = false, nil, nil
		return result, nil
	}
	result.Available, result.Display = true, &display
	if board.CanEdit {
		result.Source = &chart.BoardSettings.Source
	} else {
		result.Query = nil
	}
	return result, nil
}
