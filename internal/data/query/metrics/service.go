package metrics

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
)

// Service executes the read-only metric query, drilldown, snapshot read,
// CSV export, and flow metrics operations under repeatable-read transactions.
type Service struct {
	tx  *platformdb.TxManager
	now func() time.Time
}

// NewService constructs a read-only metrics query service backed by tx.
func NewService(tx *platformdb.TxManager) *Service {
	return &Service{tx: tx}
}

// NewServiceWithClock constructs a metrics query service with a custom clock
// for deterministic time-window tests.
func NewServiceWithClock(tx *platformdb.TxManager, now func() time.Time) *Service {
	return &Service{tx: tx, now: now}
}

func (s *Service) readOnly(ctx context.Context, fn func(*sql.Tx) error) error {
	return s.tx.ReadOnly(ctx, fn)
}

// QueryPanoramaMetrics executes an ad-hoc metric query against a panorama view.
func (s *Service) QueryPanoramaMetrics(ctx context.Context, principal metricsquery.Caller, viewID string, input metricsquery.PanoramaMetricQueryInput) (metricsquery.PanoramaMetricResult, error) {
	caller := queryCaller{Caller: principal}
	if caller.isApplication() {
		return metricsquery.PanoramaMetricResult{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) {
		return metricsquery.PanoramaMetricResult{}, errs.Invalid("invalid_panorama_view", "请提供有效的全景视图标识")
	}
	var result metricsquery.PanoramaMetricResult
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		view, err := querypanorama.FindPanoramaMetricViewTx(ctx, tx, caller.panoramaCaller(), viewID, true)
		if err != nil {
			return err
		}
		result, err = queryPanoramaMetricsTx(ctx, tx, caller, view, "", 0, input)
		return err
	})
	return result, err
}

// DrilldownPanoramaMetrics returns paginated source items backing one bucket of an ad-hoc panorama metric query.
func (s *Service) DrilldownPanoramaMetrics(ctx context.Context, principal metricsquery.Caller, viewID string, input metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	caller := queryCaller{Caller: principal}
	return s.drilldownPanoramaMetrics(ctx, caller, viewID, "", input)
}

// QueryPanoramaMetricChart evaluates a saved panorama metric chart (live or snapshot).
func (s *Service) QueryPanoramaMetricChart(ctx context.Context, principal metricsquery.Caller, viewID, chartID string) (metricsquery.PanoramaMetricResult, error) {
	caller := queryCaller{Caller: principal}
	var result metricsquery.PanoramaMetricResult
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		view, err := querypanorama.FindPanoramaMetricViewTx(ctx, tx, caller.panoramaCaller(), viewID, false)
		if err != nil {
			return err
		}
		chart, err := findMetricChart(ctx, tx, caller.tenantID(), panoramaMetricChartOwner(view.ID), chartID)
		if err != nil {
			return err
		}
		result, err = evaluatePanoramaMetricChartTx(ctx, tx, caller, view, chart)
		return err
	})
	return result, err
}

// DrilldownPanoramaMetricChart returns paginated source items backing one bucket of a saved panorama metric chart.
func (s *Service) DrilldownPanoramaMetricChart(ctx context.Context, principal metricsquery.Caller, viewID, chartID string, input metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	caller := queryCaller{Caller: principal}
	if !metricsquery.ValidMetricChartID(chartID) {
		return metricsquery.PanoramaMetricDrilldownPage{}, invalidPanoramaMetricDrilldown("请提供有效的全景图表标识")
	}
	return s.drilldownPanoramaMetrics(ctx, caller, viewID, chartID, input)
}

func (s *Service) drilldownPanoramaMetrics(ctx context.Context, caller queryCaller, viewID, chartID string, input metricsquery.PanoramaMetricDrilldownInput) (metricsquery.PanoramaMetricDrilldownPage, error) {
	if caller.isApplication() && chartID == "" {
		return metricsquery.PanoramaMetricDrilldownPage{}, applicationOperationForbidden()
	}
	if err := normalizePanoramaMetricDrilldown(&input, viewID, chartID != ""); err != nil {
		return metricsquery.PanoramaMetricDrilldownPage{}, err
	}
	var page metricsquery.PanoramaMetricDrilldownPage
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		view, err := querypanorama.FindPanoramaMetricViewTx(ctx, tx, caller.panoramaCaller(), viewID, chartID == "")
		if err != nil {
			return err
		}
		if chartID != "" {
			chart, err := findMetricChart(ctx, tx, caller.tenantID(), panoramaMetricChartOwner(view.ID), chartID)
			if err != nil {
				return err
			}
			view, err = panoramaSavedMetricReadScope(ctx, tx, caller, view, chart)
			if err != nil {
				return err
			}
			if input.ChartRevision != chart.Revision {
				return staleMetricChartRevision()
			}
			if chart.UpdateMode == metricChartSnapshotMode {
				return metricChartSnapshotDrilldownUnsupported()
			}
			input.Query = chart.Query
		}
		plan, err := preparePanoramaMetrics(ctx, tx, caller, view, *input.Query, true)
		if err != nil {
			if chartID != "" {
				err = panoramaMetricChartQueryError(err)
			}
			return err
		}
		revision, calendar, err := panoramaMetricReadRevision(ctx, tx, caller, view, chartID, input.ChartRevision, plan)
		if err != nil {
			return err
		}
		if input.ViewRevision != revision {
			return errs.Conflict("stale_panorama_view_revision", "全景视图已变更，请刷新后再试")
		}
		page, err = queryMetricDrilldown(ctx, tx, caller, view.ID, view.Sort, chartID, recordQueryChecksum([]byte(revision)), calendar, plan, input)
		if err != nil && chartID != "" {
			return panoramaMetricChartQueryError(err)
		}
		return err
	})
	return page, err
}

// QueryProjectViewMetricChart evaluates a saved project view metric chart (live or snapshot).
func (s *Service) QueryProjectViewMetricChart(ctx context.Context, principal metricsquery.Caller, projectID, viewID, chartID string) (metricsquery.ProjectViewMetricResult, error) {
	caller := queryCaller{Caller: principal}
	var result metricsquery.ProjectViewMetricResult
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		owner, chart, err := findProjectViewMetricChartTx(ctx, tx, caller, projectID, viewID, chartID)
		if err != nil {
			return err
		}
		result, err = evaluateProjectViewMetricChartTx(ctx, tx, caller, projectID, owner, chart)
		return err
	})
	return result, err
}

// DrilldownProjectViewMetricChart returns paginated source items backing one bucket of a saved project view metric chart.
func (s *Service) DrilldownProjectViewMetricChart(ctx context.Context, principal metricsquery.Caller, projectID, viewID, chartID string, input metricsquery.ProjectViewMetricDrilldownInput) (metricsquery.ProjectViewMetricDrilldownPage, error) {
	caller := queryCaller{Caller: principal}
	var page metricsquery.ProjectViewMetricDrilldownPage
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		owner, chart, err := findProjectViewMetricChartTx(ctx, tx, caller, projectID, viewID, chartID)
		if err != nil {
			return err
		}
		page, err = drilldownProjectViewMetricChartTx(ctx, tx, caller, projectID, owner, chart, input)
		return err
	})
	return page, err
}

// QueryMetricBoardChart evaluates a saved metric board chart (live or snapshot).
func (s *Service) QueryMetricBoardChart(ctx context.Context, principal metricsquery.Caller, boardID, chartID string) (metricsquery.MetricBoardChartResult, error) {
	caller := queryCaller{Caller: principal}
	var result metricsquery.MetricBoardChartResult
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		board, chart, err := findMetricBoardChartTx(ctx, tx, caller, boardID, chartID)
		if err != nil {
			return err
		}
		result, err = evaluateMetricBoardChartTx(ctx, tx, caller, board, chart)
		return err
	})
	return result, err
}

// DrilldownMetricBoardChart returns paginated source items backing one bucket of a metric board chart.
func (s *Service) DrilldownMetricBoardChart(ctx context.Context, principal metricsquery.Caller, boardID, chartID string, input metricsquery.MetricBoardChartDrilldownInput) (metricsquery.MetricBoardChartDrilldownPage, error) {
	caller := queryCaller{Caller: principal}
	if len(input.SourceRevision) != 43 {
		return metricsquery.MetricBoardChartDrilldownPage{}, invalidPanoramaMetricDrilldown("请提供图表查询返回的数据源版本")
	}
	if decoded, err := base64.RawURLEncoding.Strict().DecodeString(input.SourceRevision); err != nil || len(decoded) != 32 {
		return metricsquery.MetricBoardChartDrilldownPage{}, invalidPanoramaMetricDrilldown("请提供图表查询返回的数据源版本")
	}
	drilldown := metricsquery.MetricDrilldownInput[int64]{
		Keys:          input.Keys,
		MeasureID:     input.MeasureID,
		ViewRevision:  input.BoardRevision,
		ChartRevision: input.ChartRevision,
		Limit:         input.Limit,
		Cursor:        input.Cursor,
	}
	if err := normalizeNumericMetricDrilldown(&drilldown, boardID, true); err != nil {
		return metricsquery.MetricBoardChartDrilldownPage{}, err
	}
	var page metricsquery.MetricBoardChartDrilldownPage
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		board, chart, err := findMetricBoardChartTx(ctx, tx, caller, boardID, chartID)
		if err != nil {
			return err
		}
		if board.Revision != input.BoardRevision {
			return staleMetricBoardRevision()
		}
		if chart.Revision != input.ChartRevision {
			return staleMetricChartRevision()
		}
		if chart.UpdateMode == metricChartSnapshotMode {
			return metricChartSnapshotDrilldownUnsupported()
		}
		plan, _, err := prepareSavedMetricBoardChartTx(ctx, tx, caller, board, chart, true)
		if err != nil {
			return err
		}
		sourceRevision, err := metricBoardChartSourceRevisionTx(ctx, tx, caller, board, chart.ID, chart.Revision, plan)
		if err != nil {
			return err
		}
		if sourceRevision != input.SourceRevision {
			return errs.Conflict("stale_metric_board_source", "图表数据源已变更，请重新查询图表")
		}
		scope := metricBoardChartDrilldownHost(board)
		rawPage, err := queryNumericMetricDrilldown(ctx, tx, caller, scope, chart.ID, plan, drilldown)
		if err != nil {
			return metricBoardChartQueryError(err)
		}
		page = metricsquery.MetricBoardChartDrilldownPage{
			Items:              rawPage.Items,
			BoardRevision:      board.Revision,
			ChartRevision:      chart.Revision,
			SourceRevision:     sourceRevision,
			NextCursor:         rawPage.NextCursor,
			PermissionFiltered: rawPage.PermissionFiltered,
		}
		return nil
	})
	return page, err
}

// RecordDetailMetricCharts lists published detail metric charts for one work item with availability evaluation.
func (s *Service) RecordDetailMetricCharts(ctx context.Context, principal metricsquery.Caller, projectID, recordID string) ([]metricsquery.MetricChart, error) {
	caller := queryCaller{Caller: principal}
	var charts []metricsquery.MetricChart
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		detail, err := loadRecordDetailMetricContext(ctx, tx, caller, projectID, recordID)
		if err != nil {
			return err
		}
		charts = make([]metricsquery.MetricChart, 0, len(detail.kind.DetailMetricCharts))
		for _, definition := range detail.kind.DetailMetricCharts {
			id := detail.chartIDs[definition.Key]
			if id == "" {
				return fmt.Errorf("published detail metric chart %q has no assigned ID", definition.Key)
			}
			updateMode := definition.UpdateMode
			if updateMode == "" {
				updateMode = metricChartLiveMode
			}
			chart := metricsquery.MetricChart{
				ID:   id,
				Name: definition.Name,
				Owner: metricsquery.MetricChartOwner{
					Kind:      metricChartDetailOwner,
					ID:        detail.recordTypeID,
					ProjectID: projectID,
				},
				Revision:   detail.definitionRevision,
				UpdateMode: updateMode,
			}
			_, display, err := detail.prepareChart(ctx, definition)
			if err != nil {
				if domain, ok := errs.As(err); !ok || domain.Code != "metric_chart_unavailable" {
					return err
				}
			} else {
				chart.Available, chart.Display = true, &display
			}
			charts = append(charts, chart)
		}
		return nil
	})
	return charts, err
}

// QueryRecordDetailMetricChart evaluates a published work item detail metric chart (live or snapshot).
func (s *Service) QueryRecordDetailMetricChart(ctx context.Context, principal metricsquery.Caller, projectID, recordID, chartID string) (metricsquery.RecordDetailMetricChartResult, error) {
	caller := queryCaller{Caller: principal}
	if !metricsquery.ValidMetricChartID(chartID) {
		return metricsquery.RecordDetailMetricChartResult{}, errs.Invalid("invalid_metric_chart", "请选择有效的指标图表")
	}
	var result metricsquery.RecordDetailMetricChartResult
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		detail, err := loadRecordDetailMetricContext(ctx, tx, caller, projectID, recordID)
		if err != nil {
			return err
		}
		chart, err := detail.findChart(chartID)
		if err != nil {
			return err
		}
		result, err = detail.evaluateChart(ctx, chartID, chart)
		return err
	})
	return result, err
}

// DrilldownRecordDetailMetricChart returns paginated source items backing one bucket of a work item detail metric chart.
func (s *Service) DrilldownRecordDetailMetricChart(ctx context.Context, principal metricsquery.Caller, projectID, recordID, chartID string, input metricsquery.RecordDetailMetricChartDrilldownInput) (metricsquery.RecordDetailMetricChartDrilldownPage, error) {
	caller := queryCaller{Caller: principal}
	if !metricsquery.ValidMetricChartID(chartID) || !input.RecordRevision.Valid() {
		return metricsquery.RecordDetailMetricChartDrilldownPage{}, invalidPanoramaMetricDrilldown("请选择有效的图表和工作项修订号")
	}
	query := metricsquery.MetricDrilldownInput[int64]{
		Keys:          input.Keys,
		MeasureID:     input.MeasureID,
		ViewRevision:  input.DefinitionRevision,
		ChartRevision: input.ChartRevision,
		Limit:         input.Limit,
		Cursor:        input.Cursor,
	}
	if err := normalizeNumericMetricDrilldown(&query, recordID, true); err != nil {
		return metricsquery.RecordDetailMetricChartDrilldownPage{}, err
	}
	var page metricsquery.RecordDetailMetricChartDrilldownPage
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		detail, err := loadRecordDetailMetricContext(ctx, tx, caller, projectID, recordID)
		if err != nil {
			return err
		}
		chart, err := detail.findChart(chartID)
		if err != nil {
			return err
		}
		if input.DefinitionRevision != detail.definitionRevision {
			return errs.Conflict("stale_definition_revision", "项目定义已更新，请重新查询图表")
		}
		revision, err := detail.recordRevision(ctx)
		if err != nil {
			return err
		}
		if input.RecordRevision != revision {
			return errs.Conflict("stale_revision", "工作项已更新，请重新查询图表")
		}
		if input.ChartRevision != detail.definitionRevision {
			return staleMetricChartRevision()
		}
		if chart.UpdateMode == metricChartSnapshotMode {
			return metricChartSnapshotDrilldownUnsupported()
		}
		plan, _, err := detail.prepareChart(ctx, chart)
		if err != nil {
			return err
		}
		plan.sourceState = recordQueryChecksum([]byte(plan.sourceState + ":" + string(revision)))
		owner := numericMetricDrilldownHost{ID: detail.recordID, Revision: detail.definitionRevision, Sort: recordQueryCreatedDesc}
		rawPage, err := queryNumericMetricDrilldown(ctx, tx, caller, owner, chartID, plan, query)
		if err != nil {
			return recordDetailMetricChartQueryError(err)
		}
		page = metricsquery.RecordDetailMetricChartDrilldownPage{
			Items:              rawPage.Items,
			DefinitionRevision: detail.definitionRevision,
			RecordRevision:     revision,
			ChartRevision:      detail.definitionRevision,
			NextCursor:         rawPage.NextCursor,
			PermissionFiltered: rawPage.PermissionFiltered,
		}
		return nil
	})
	return page, err
}

// MetricChartSnapshotHistory lists captured snapshots for a metric chart along with live availability verification.
func (s *Service) MetricChartSnapshotHistory(ctx context.Context, principal metricsquery.Caller, ref metricsquery.MetricChartRef) ([]metricsquery.MetricChartSnapshot, error) {
	caller := queryCaller{Caller: principal}
	if err := validateMetricChartRef(ref); err != nil {
		return nil, err
	}
	var result []metricsquery.MetricChartSnapshot
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		chart, err := resolveMetricSnapshotChart(ctx, tx, caller, ref)
		if err != nil {
			return err
		}
		snapshots, err := listMetricSnapshots(ctx, tx, caller.tenantID(), chart.scope)
		if err != nil {
			return err
		}
		result = make([]metricsquery.MetricChartSnapshot, 0, len(snapshots))
		for _, snapshot := range snapshots {
			available, err := chart.verifyPublicSnapshot(ctx, tx, caller.tenantID(), snapshot)
			if err != nil {
				return err
			}
			result = append(result, metricSnapshotProjection(snapshot, available, false))
		}
		return nil
	})
	return result, err
}

// MetricChartSnapshot reads one metric chart snapshot by ID with public proof verification.
func (s *Service) MetricChartSnapshot(ctx context.Context, principal metricsquery.Caller, snapshotID string) (metricsquery.MetricChartSnapshot, error) {
	caller := queryCaller{Caller: principal}
	if !ValidMetricChartSnapshotID(snapshotID) {
		return metricsquery.MetricChartSnapshot{}, errs.Invalid("invalid_metric_chart_snapshot", "请选择有效的图表快照")
	}
	var snapshot metricsquery.MetricChartSnapshot
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		if caller.isApplication() {
			if err := querypanorama.VerifyInstallationTokenTx(ctx, tx, caller.panoramaCaller(), "work_items:read"); err != nil {
				return err
			}
		}
		stored, err := loadMetricSnapshot(ctx, tx, caller.tenantID(), snapshotID)
		if errors.Is(err, sql.ErrNoRows) {
			return metricChartSnapshotNotFound()
		}
		if err != nil {
			return err
		}
		chart, err := resolveMetricSnapshotChart(ctx, tx, caller, stored.Scope.Ref)
		if err != nil {
			if domain, ok := errs.As(err); ok && (domain.Status == 403 || domain.Status == 404) {
				return metricChartSnapshotNotFound()
			}
			return err
		}
		available, err := chart.verifyPublicSnapshot(ctx, tx, caller.tenantID(), stored)
		if err != nil {
			return err
		}
		snapshot = metricSnapshotProjection(stored, available, true)
		return nil
	})
	return snapshot, err
}

// ExportMetricChartCSV evaluates a saved metric chart and encodes its buckets as a CSV attachment.
func (s *Service) ExportMetricChartCSV(ctx context.Context, principal metricsquery.Caller, ref metricsquery.MetricChartRef) (metricsquery.ExportResult, error) {
	caller := queryCaller{Caller: principal}
	if err := validateMetricChartRef(ref); err != nil {
		return metricsquery.ExportResult{}, err
	}
	var export metricsquery.ExportResult
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		data, err := readSavedMetricChartDataTx(ctx, tx, caller, ref)
		if err != nil {
			return err
		}
		export, err = encodeMetricChartCSV(data)
		return err
	})
	return export, err
}

func queryPanoramaMetricsTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	view querypanorama.MetricPanoramaView,
	chartID string,
	chartRevision int64,
	input metricsquery.PanoramaMetricQueryInput,
) (metricsquery.PanoramaMetricResult, error) {
	plan, err := preparePanoramaMetrics(ctx, tx, caller, view, input, true)
	if err != nil {
		return metricsquery.PanoramaMetricResult{}, err
	}
	revision, _, err := panoramaMetricReadRevision(ctx, tx, caller, view, chartID, chartRevision, plan)
	if err != nil {
		return metricsquery.PanoramaMetricResult{}, err
	}
	return queryPreparedMetrics(ctx, tx, caller, revision, plan)
}

func evaluatePanoramaMetricChartTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	view querypanorama.MetricPanoramaView,
	chart storedMetricChart,
) (metricsquery.PanoramaMetricResult, error) {
	view, err := panoramaSavedMetricReadScope(ctx, tx, caller, view, chart)
	if err != nil {
		return metricsquery.PanoramaMetricResult{}, err
	}
	if chart.UpdateMode == metricChartSnapshotMode {
		snapshot, err := queryLatestMetricSnapshot(ctx, tx, caller, metricsquery.MetricChartRef{Kind: metricChartPanoramaViewOwner, ViewID: view.ID, ChartID: chart.ID})
		if err != nil {
			return metricsquery.PanoramaMetricResult{}, err
		}
		revision, err := panoramaSnapshotReadRevision(caller, view.ID, chart, snapshot)
		if err != nil {
			return metricsquery.PanoramaMetricResult{}, err
		}
		return snapshotMetricResult(snapshot, revision, chart.Revision), nil
	}
	display, err := normalizeMetricChartDisplay(*chart.Display, *chart.Query)
	if err != nil {
		return metricsquery.PanoramaMetricResult{}, panoramaMetricChartQueryError(err)
	}
	result, err := queryPanoramaMetricsTx(ctx, tx, caller, view, chart.ID, chart.Revision, *chart.Query)
	if err != nil {
		return metricsquery.PanoramaMetricResult{}, panoramaMetricChartQueryError(err)
	}
	if err := applyMetricChartDisplay(display, &result); err != nil {
		return metricsquery.PanoramaMetricResult{}, panoramaMetricChartQueryError(err)
	}
	result.ChartRevision = chart.Revision
	return result, nil
}

func findProjectViewMetricChartTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	projectID, viewID, chartID string,
) (queryviews.MetricViewOwner, storedMetricChart, error) {
	owner, err := queryviews.FindProjectViewMetricOwnerTx(ctx, tx, caller.viewsCaller(), projectID, viewID)
	if err != nil {
		return queryviews.MetricViewOwner{}, storedMetricChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, caller.tenantID(), projectViewMetricChartOwner(projectID, owner.View.ID), chartID)
	return owner, chart, err
}

func evaluateProjectViewMetricChartTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	projectID string,
	owner queryviews.MetricViewOwner,
	chart storedMetricChart,
) (metricsquery.ProjectViewMetricResult, error) {
	view := owner.View
	revision := owner.ReadRevision
	if chart.UpdateMode == metricChartSnapshotMode {
		snapshot, err := queryLatestMetricSnapshot(ctx, tx, caller, metricsquery.MetricChartRef{
			Kind: metricChartProjectViewOwner, ProjectID: projectID, ViewID: view.ID, ChartID: chart.ID,
		})
		if err != nil {
			return metricsquery.ProjectViewMetricResult{}, err
		}
		return snapshotMetricResult(snapshot, revision, chart.Revision), nil
	}
	plan, err := prepareProjectViewMetricPlan(ctx, tx, caller, projectID, view, *chart.Query, true)
	if err != nil {
		return metricsquery.ProjectViewMetricResult{}, projectViewMetricChartQueryError(err)
	}
	display, err := normalizeMetricChartDisplay(*chart.Display, plan.input)
	if err != nil {
		return metricsquery.ProjectViewMetricResult{}, projectViewMetricChartQueryError(err)
	}
	result, err := queryLiveChart(ctx, tx, caller, revision, plan, display)
	if err != nil {
		return metricsquery.ProjectViewMetricResult{}, projectViewMetricChartQueryError(err)
	}
	result.ChartRevision = chart.Revision
	return result, nil
}

func queryLiveChart[V metricsquery.MetricViewRevision](ctx context.Context, tx *sql.Tx, caller queryCaller, revision V,
	plan metricPlan, display metricsquery.MetricChartDisplay,
) (metricsquery.MetricResult[V], error) {
	result, err := queryPreparedMetrics(ctx, tx, caller, revision, plan)
	if err != nil {
		return metricsquery.MetricResult[V]{}, err
	}
	if err := applyMetricChartDisplay(display, &result); err != nil {
		return metricsquery.MetricResult[V]{}, err
	}
	return result, nil
}

func drilldownProjectViewMetricChartTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	projectID string,
	owner queryviews.MetricViewOwner,
	chart storedMetricChart,
	input metricsquery.ProjectViewMetricDrilldownInput,
) (metricsquery.ProjectViewMetricDrilldownPage, error) {
	view := owner.View
	if err := normalizeProjectViewMetricDrilldown(&input, view.ID, true); err != nil {
		return metricsquery.ProjectViewMetricDrilldownPage{}, err
	}
	if err := requireProjectViewMetricSource(view); err != nil {
		return metricsquery.ProjectViewMetricDrilldownPage{}, err
	}
	if chart.UpdateMode == metricChartSnapshotMode {
		return metricsquery.ProjectViewMetricDrilldownPage{}, metricChartSnapshotDrilldownUnsupported()
	}
	plan, err := prepareProjectViewMetricPlan(ctx, tx, caller, projectID, view, *chart.Query, true)
	if err != nil {
		return metricsquery.ProjectViewMetricDrilldownPage{}, projectViewMetricChartQueryError(err)
	}
	if _, err := normalizeMetricChartDisplay(*chart.Display, plan.input); err != nil {
		return metricsquery.ProjectViewMetricDrilldownPage{}, projectViewMetricChartQueryError(err)
	}
	revision := owner.ReadRevision
	if input.ViewRevision != revision {
		return metricsquery.ProjectViewMetricDrilldownPage{}, errs.Conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if input.ChartRevision != chart.Revision {
		return metricsquery.ProjectViewMetricDrilldownPage{}, staleMetricChartRevision()
	}
	order := recordQueryTitleAsc
	if view.Descending {
		order = recordQueryTitleDesc
	}
	state, calendar, err := metricDrilldownSourceState(ctx, tx, caller, revision, order, plan)
	if err != nil {
		return metricsquery.ProjectViewMetricDrilldownPage{}, projectViewMetricChartQueryError(err)
	}
	page, err := queryMetricDrilldown(ctx, tx, caller, view.ID, order, chart.ID, state, calendar, plan, input)
	return page, projectViewMetricChartQueryError(err)
}

func findMetricBoardChartTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	boardID, chartID string,
) (metricBoardRow, storedMetricChart, error) {
	board, err := findMetricBoard(ctx, tx, caller, boardID)
	if err != nil {
		return metricBoardRow{}, storedMetricChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, caller.tenantID(), metricBoardChartOwner(board.ID), chartID)
	return board, chart, err
}

func prepareSavedMetricBoardChartTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	board metricBoardRow,
	chart storedMetricChart,
	execute bool,
) (metricPlan, metricsquery.MetricChartDisplay, error) {
	published := caller.isApplication() || chart.UpdateMode == metricChartSnapshotMode
	plan, err := prepareMetricBoardChartPlan(ctx, tx, caller, board, chart.board.Source, chart.panoramaPublication, published, *chart.Query, execute)
	if err != nil {
		return metricPlan{}, metricsquery.MetricChartDisplay{}, metricBoardChartQueryError(err)
	}
	display, err := normalizeMetricChartDisplay(*chart.Display, plan.input)
	return plan, display, metricBoardChartQueryError(err)
}

func evaluateMetricBoardChartTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	board metricBoardRow,
	chart storedMetricChart,
) (metricsquery.MetricBoardChartResult, error) {
	if chart.UpdateMode == metricChartSnapshotMode {
		snapshot, err := queryLatestMetricSnapshot(ctx, tx, caller, metricsquery.MetricChartRef{Kind: metricChartBoardOwner, BoardID: board.ID, ChartID: chart.ID})
		if err != nil {
			return metricsquery.MetricBoardChartResult{}, err
		}
		return metricsquery.MetricBoardChartResult{
			BoardRevision:      board.Revision,
			ChartRevision:      chart.Revision,
			SourceRevision:     recordQueryChecksum([]byte(snapshot.ID)),
			Buckets:            snapshot.Result.Buckets,
			Pivot:              snapshot.Result.Pivot,
			Snapshot:           &snapshot.MetricChartSnapshotSummary,
			PermissionFiltered: true,
		}, nil
	}
	plan, display, err := prepareSavedMetricBoardChartTx(ctx, tx, caller, board, chart, true)
	if err != nil {
		return metricsquery.MetricBoardChartResult{}, err
	}
	result, err := queryLiveBoardChart(ctx, tx, caller, board, chart.ID, chart.Revision, plan, display)
	return result, metricBoardChartQueryError(err)
}

func queryLiveBoardChart(ctx context.Context, tx *sql.Tx, caller queryCaller, board metricBoardRow, definitionID string,
	chartRevision int64, plan metricPlan, display metricsquery.MetricChartDisplay,
) (metricsquery.MetricBoardChartResult, error) {
	result, err := queryLiveChart(ctx, tx, caller, board.Revision, plan, display)
	if err != nil {
		return metricsquery.MetricBoardChartResult{}, err
	}
	sourceRevision, err := metricBoardChartSourceRevisionTx(ctx, tx, caller, board, definitionID, chartRevision, plan)
	if err != nil {
		return metricsquery.MetricBoardChartResult{}, err
	}
	return metricsquery.MetricBoardChartResult{
		BoardRevision:      board.Revision,
		ChartRevision:      chartRevision,
		Buckets:            result.Buckets,
		SourceRevision:     sourceRevision,
		Pivot:              result.Pivot,
		PermissionFiltered: result.PermissionFiltered,
	}, nil
}

func metricBoardChartDrilldownHost(board metricBoardRow) numericMetricDrilldownHost {
	return numericMetricDrilldownHost{ID: board.ID, Revision: board.Revision, Sort: recordQueryCreatedDesc}
}

func metricBoardChartSourceRevisionTx(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	board metricBoardRow,
	definitionID string,
	chartRevision int64,
	plan metricPlan,
) (string, error) {
	view := metricBoardChartDrilldownHost(board)
	state, _, err := metricDrilldownSourceState(ctx, tx, caller, view.Revision, view.Sort, plan)
	if err != nil {
		return "", err
	}
	parts, err := json.Marshal([]any{
		"metric_board_source", caller.tenantID(), caller.memberID(), caller.appID(),
		caller.installationID(), board.ID, board.Revision, definitionID, chartRevision, state,
	})
	if err != nil {
		return "", err
	}
	return recordQueryChecksum(parts), nil
}

func (detail recordDetailMetricContext) evaluateChart(ctx context.Context, chartID string, chart detailProjectMetricChart) (metricsquery.RecordDetailMetricChartResult, error) {
	revision, err := detail.recordRevision(ctx)
	if err != nil {
		return metricsquery.RecordDetailMetricChartResult{}, err
	}
	if chart.UpdateMode == metricChartSnapshotMode {
		snapshot, err := queryLatestMetricSnapshot(ctx, detail.tx, detail.caller, metricsquery.MetricChartRef{
			Kind: metricChartDetailOwner, ProjectID: detail.project.ID, RecordID: detail.recordID, ChartID: chartID,
		})
		if err != nil {
			return metricsquery.RecordDetailMetricChartResult{}, err
		}
		return metricsquery.RecordDetailMetricChartResult{
			DefinitionRevision: detail.definitionRevision,
			RecordRevision:     revision,
			ChartRevision:      detail.definitionRevision,
			Buckets:            snapshot.Result.Buckets,
			Pivot:              snapshot.Result.Pivot,
			Snapshot:           &snapshot.MetricChartSnapshotSummary,
			PermissionFiltered: true,
		}, nil
	}
	plan, display, err := detail.prepareChart(ctx, chart)
	if err != nil {
		return metricsquery.RecordDetailMetricChartResult{}, err
	}
	metric, err := queryPreparedMetrics(ctx, detail.tx, detail.caller, detail.definitionRevision, plan)
	if err != nil {
		return metricsquery.RecordDetailMetricChartResult{}, recordDetailMetricChartQueryError(err)
	}
	if err := applyMetricChartDisplay(display, &metric); err != nil {
		return metricsquery.RecordDetailMetricChartResult{}, recordDetailMetricChartQueryError(err)
	}
	return metricsquery.RecordDetailMetricChartResult{
		DefinitionRevision: detail.definitionRevision,
		RecordRevision:     revision,
		ChartRevision:      detail.definitionRevision,
		Buckets:            metric.Buckets,
		Pivot:              metric.Pivot,
		PermissionFiltered: metric.PermissionFiltered,
	}, nil
}

func readSavedMetricChartDataTx(ctx context.Context, tx *sql.Tx, caller queryCaller, ref metricsquery.MetricChartRef) (savedMetricChartData, error) {
	switch ref.Kind {
	case metricChartPanoramaViewOwner:
		view, err := querypanorama.FindPanoramaMetricViewTx(ctx, tx, caller.panoramaCaller(), ref.ViewID, false)
		if err != nil {
			return savedMetricChartData{}, err
		}
		chart, err := findMetricChart(ctx, tx, caller.tenantID(), panoramaMetricChartOwner(view.ID), ref.ChartID)
		if err != nil {
			return savedMetricChartData{}, err
		}
		result, err := evaluatePanoramaMetricChartTx(ctx, tx, caller, view, chart)
		return savedMetricChartData{name: chart.Name, query: *chart.Query, buckets: result.Buckets, snapshot: result.Snapshot}, err
	case metricChartProjectViewOwner:
		owner, chart, err := findProjectViewMetricChartTx(ctx, tx, caller, ref.ProjectID, ref.ViewID, ref.ChartID)
		if err != nil {
			return savedMetricChartData{}, err
		}
		result, err := evaluateProjectViewMetricChartTx(ctx, tx, caller, ref.ProjectID, owner, chart)
		return savedMetricChartData{name: chart.Name, query: *chart.Query, buckets: result.Buckets, snapshot: result.Snapshot}, err
	case metricChartBoardOwner:
		board, chart, err := findMetricBoardChartTx(ctx, tx, caller, ref.BoardID, ref.ChartID)
		if err != nil {
			return savedMetricChartData{}, err
		}
		result, err := evaluateMetricBoardChartTx(ctx, tx, caller, board, chart)
		return savedMetricChartData{name: chart.Name, query: *chart.Query, buckets: result.Buckets, snapshot: result.Snapshot}, err
	case metricChartDetailOwner:
		detail, err := loadRecordDetailMetricContext(ctx, tx, caller, ref.ProjectID, ref.RecordID)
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
		return savedMetricChartData{}, errs.Invalid("invalid_metric_chart_ref", "请选择有效的图表归属")
	}
}
