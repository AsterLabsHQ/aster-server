package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
)

// ViewCommands supplies metric chart commands with canonical source validation
// and read projection inside the owning transaction.
func ViewCommands(
	authorizeInstallation func(context.Context, *sql.Tx, viewsmodel.Actor, string, bool) error,
	authorizeProject func(context.Context, *sql.Tx, viewsmodel.Actor, string, string, bool) (int64, error),
	loadPanorama func(context.Context, *sql.Tx, viewsmodel.Actor, string) (viewsmodel.PanoramaView, error),
) viewstx.MetricsCollaborators {
	return viewstx.MetricsCollaborators{
		AuthorizeInstallation:        authorizeInstallation,
		AuthorizeInstallationProject: authorizeProject,
		NormalizeMetricChart:         normalizeMetricChartCommand,
		NormalizeMetricQuery:         configengine.NormalizePanoramaMetricQuery,
		NormalizeBoardChartSource:    normalizeMetricBoardChartSource,
		ProjectPanoramaChart:         projectPanoramaChartCommand,
		CapturePanoramaPublication:   querypanorama.CaptureMetricPublicationTx,
		ValidatePanoramaMetricQuery: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view viewsmodel.PanoramaView, query *metricsquery.PanoramaMetricQueryInput) error {
			plan, err := preparePanoramaMetrics(ctx, tx, metricCommandCaller(actor), panoramaMetricCommandView(view), unboundChartQuery(*query), false)
			return bindChartFields(query, plan, err)
		},
		ProjectProjectViewChart: projectProjectViewChartCommand,
		PreviewProjectViewChart: previewProjectViewChart,
		PreviewBoardChart: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, board viewsmodel.MetricBoard, chart *viewsmodel.MetricChart) (metricsquery.MetricBoardChartResult, error) {
			source := chart.BoardSettings.Source
			if source.Kind == metricBoardSourcePanoramaView {
				view, err := loadPanorama(ctx, tx, actor, source.ViewID)
				if err != nil {
					return metricsquery.MetricBoardChartResult{}, metricBoardSourceError(err)
				}
				chart.PanoramaPublication, err = querypanorama.CaptureMetricPublicationTx(ctx, tx, actor, view)
				if err != nil {
					return metricsquery.MetricBoardChartResult{}, metricBoardSourceError(err)
				}
			}
			return previewBoardChart(ctx, tx, metricCommandCaller(actor), metricCommandBoard(board), chart)
		},
		ValidateProjectViewMetricQuery: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID string, view viewsmodel.SavedView, query *metricsquery.PanoramaMetricQueryInput) error {
			plan, err := projectViewMetricCommandPlan(ctx, tx, metricCommandCaller(actor), projectID, view.ID, unboundChartQuery(*query))
			return bindChartFields(query, plan, err)
		},
		ProjectMetricBoardChart: projectMetricBoardChartCommand,
		LockMetricBoardChartSourceProjects: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, board viewsmodel.MetricBoard, source MetricBoardChartSource) (*viewsmodel.PanoramaMetricSourcePublication, error) {
			return lockMetricBoardChartSourceProjects(ctx, tx, actor, board, source, loadPanorama)
		},
		ValidateMetricBoardChartPlan: func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, board viewsmodel.MetricBoard, source MetricBoardChartSource, publication *viewsmodel.PanoramaMetricSourcePublication, query *metricsquery.PanoramaMetricQueryInput) error {
			plan, err := prepareMetricBoardChartPlan(ctx, tx, metricCommandCaller(actor), metricCommandBoard(board), source, metricCommandPublication(publication), true, unboundChartQuery(*query), false)
			return bindChartFields(query, plan, err)
		},
	}
}

// Validate the submitted shape and authorization before merging previous
// bindings. New columns need a fresh capture and removed ones must be dropped.
func unboundChartQuery(query metricsquery.PanoramaMetricQueryInput) metricsquery.PanoramaMetricQueryInput {
	query.Bindings = nil
	return query
}

func bindChartFields(query *metricsquery.PanoramaMetricQueryInput, plan metricPlan, err error) error {
	if err != nil || plan.input.Object != panoramaMetricObjectWorkItem {
		query.Bindings = nil
		return err
	}
	query.Bindings = querypanorama.CaptureColumnBindings(plan.sources, plan.columnIDs, viewsmodel.MetricFilterLabels(plan.input), query.Bindings)
	if !querypanorama.ValidColumnBindings(plan.sources, plan.columnIDs, query.Bindings, viewsmodel.MetricFilterLabels(plan.input)) {
		return staleChartBinding()
	}
	return nil
}

func metricCommandCaller(actor viewsmodel.Actor) queryCaller {
	return queryCaller{Caller: metricsquery.Caller{Subject: actor.Subject, InstallationTokenDigest: actor.Bearer.TokenDigest()}}
}

func metricCommandBoard(board viewsmodel.MetricBoard) metricBoardRow {
	return metricBoardRow{
		ID: board.ID, SpaceID: board.SpaceID, ProjectID: board.ProjectID, Name: board.Name,
		Filters: board.Filters, Revision: board.Revision, AccessMode: board.AccessMode, CanEdit: board.CanEdit,
	}
}

func metricCommandPublication(publication *viewsmodel.PanoramaMetricSourcePublication) *panoramaMetricSourcePublication {
	if publication == nil {
		return nil
	}
	return &panoramaMetricSourcePublication{
		Sort: publication.Sort, Scope: publication.Scope, Sources: publication.Sources, Columns: publication.Columns,
		DefaultBindings: publication.DefaultBindings,
		ColumnKinds:     publication.ColumnKinds, DefaultOperations: (*querypanorama.ViewOperations)(publication.DefaultOperations),
	}
}

func panoramaMetricCommandView(view viewsmodel.PanoramaView) querypanorama.MetricPanoramaView {
	return querypanorama.MetricPanoramaView{
		ID: view.ID, SpaceID: view.SpaceID, Visibility: view.Visibility, Scope: view.Scope, Name: view.Name,
		Sort: view.Sort, Sources: view.Sources, Columns: view.Columns, ColumnKinds: view.ColumnKinds,
		DefaultOperations: (*querypanorama.ViewOperations)(view.DefaultOperations),
	}
}

func normalizeMetricChartCommand(input viewsmodel.MetricChartInput) (viewsmodel.MetricChart, error) {
	name := strings.TrimSpace(input.Name)
	if !validate.ConfigText(name, 120) {
		return viewsmodel.MetricChart{}, errs.Invalid("invalid_metric_chart", "图表名称须为 1 至 120 字")
	}
	query, err := configengine.NormalizePanoramaMetricQuery(input.Query)
	if err != nil {
		return viewsmodel.MetricChart{}, err
	}
	display, err := configengine.NormalizeMetricChartDisplay(input.Display, query)
	if err != nil {
		return viewsmodel.MetricChart{}, err
	}
	mode, err := configengine.NormalizeMetricChartUpdateMode(input.UpdateMode)
	if err != nil {
		return viewsmodel.MetricChart{}, err
	}
	return viewsmodel.MetricChart{Name: name, Query: &query, Display: &display, Available: true, UpdateMode: mode}, nil
}

func normalizeMetricBoardChartSource(input MetricBoardChartSource) (MetricBoardChartSource, error) {
	identifier := validate.ConfigIdentifierPattern
	switch input.Kind {
	case metricBoardSourceProject:
		if identifier.MatchString(input.ProjectID) && input.ViewID == "" && len(input.Sources) == 0 && len(input.Columns) == 0 {
			return MetricBoardChartSource{Kind: input.Kind, ProjectID: input.ProjectID}, nil
		}
	case metricBoardSourceProjectView:
		if identifier.MatchString(input.ProjectID) && identifier.MatchString(input.ViewID) && len(input.Sources) == 0 && len(input.Columns) == 0 {
			return MetricBoardChartSource{Kind: input.Kind, ProjectID: input.ProjectID, ViewID: input.ViewID}, nil
		}
	case metricBoardSourcePanoramaView:
		if input.ProjectID == "" && identifier.MatchString(input.ViewID) && len(input.Sources) == 0 && len(input.Columns) == 0 {
			return MetricBoardChartSource{Kind: input.Kind, ViewID: input.ViewID}, nil
		}
	case metricBoardSourceCrossProject:
		if input.ProjectID == "" && input.ViewID == "" {
			sources, columns, err := querypanorama.NormalizePanoramaSourceMappings(input.Sources, input.Columns)
			if err != nil {
				return MetricBoardChartSource{}, errs.Invalid("invalid_metric_board_chart_source", "跨项目来源需要有效且唯一的项目、类型和字段映射")
			}
			return MetricBoardChartSource{Kind: input.Kind, Sources: sources, Columns: columns}, nil
		}
	}
	return MetricBoardChartSource{}, errs.Invalid("invalid_metric_board_chart_source", "请选择有效的项目、跨项目来源或已有视图")
}

func projectPanoramaChartCommand(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, stored viewsmodel.PanoramaView, chart *viewsmodel.MetricChart, skipUnavailable bool) (bool, error) {
	caller := metricCommandCaller(actor)
	view := panoramaMetricCommandView(stored)
	if caller.isApplication() || chart.UpdateMode == metricChartSnapshotMode {
		published, err := metricCommandPublication(chart.PanoramaPublication).apply(ctx, tx, caller, view)
		if err != nil {
			issue, ok := errs.As(err)
			if skipUnavailable && caller.isApplication() && ok && (issue.Status == 403 || issue.Status == 404) {
				return true, nil
			}
			return false, err
		}
		view = published
	}
	query, err := configengine.NormalizePanoramaMetricQuery(*chart.Query)
	var display metricsquery.MetricChartDisplay
	if err == nil {
		display, err = configengine.NormalizeMetricChartDisplay(*chart.Display, query)
	}
	if err == nil {
		_, err = preparePanoramaMetrics(ctx, tx, caller, view, query, false)
		if issue, ok := errs.As(err); err != nil {
			if skipUnavailable && caller.isApplication() && ok && (issue.Status == 403 || issue.Status == 404) {
				return true, nil
			}
			if !ok || (issue.Status == 404 && issue.Code != "planning_team_unavailable") {
				return false, err
			}
		}
	}
	chart.PanoramaPublication = nil
	chart.Available, chart.Query, chart.Display = err == nil, nil, nil
	if chart.Available {
		chart.Display = &display
		if stored.CanEdit {
			chart.Query = &query
			chart.Query.Bindings = nil
		}
	}
	return false, nil
}

// Previews validate and execute a single plan in the owner's read transaction.
// The caller supplies a creation input, so no prior bindings can be retained.
func previewProjectViewChart(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, viewID string, chart viewsmodel.MetricChart) (metricsquery.ProjectViewMetricResult, error) {
	caller := metricCommandCaller(actor)
	owner, err := queryviews.FindProjectViewMetricOwnerTx(ctx, tx, caller.viewsCaller(), projectID, viewID)
	if err != nil {
		return metricsquery.ProjectViewMetricResult{}, err
	}
	if !owner.View.CanEdit {
		return metricsquery.ProjectViewMetricResult{}, errs.Forbidden("project_admin_required", "需要项目管理员或视图协作者权限")
	}
	chart.Query.Bindings = nil
	plan, err := prepareProjectViewMetricPlan(ctx, tx, caller, projectID, owner.View, *chart.Query, true)
	if err := bindChartFields(chart.Query, plan, err); err != nil {
		return metricsquery.ProjectViewMetricResult{}, err
	}
	plan.input.Bindings = chart.Query.Bindings
	return queryLiveChart(ctx, tx, caller, owner.ReadRevision, plan, *chart.Display)
}

func previewBoardChart(ctx context.Context, tx *sql.Tx, caller queryCaller, board metricBoardRow, chart *viewsmodel.MetricChart) (metricsquery.MetricBoardChartResult, error) {
	chart.Query.Bindings = nil
	plan, err := prepareMetricBoardChartPlan(ctx, tx, caller, board, chart.BoardSettings.Source,
		metricCommandPublication(chart.PanoramaPublication), true, *chart.Query, true)
	if err := bindChartFields(chart.Query, plan, err); err != nil {
		return metricsquery.MetricBoardChartResult{}, err
	}
	plan.input.Bindings = chart.Query.Bindings
	// A proposal has no saved ID or revision. Scope its source token to the
	// complete normalized definition and the bindings visible to this editor.
	definition, err := json.Marshal([]any{chart.Name, chart.UpdateMode, chart.Query, chart.Query.Bindings, chart.Display, chart.BoardSettings})
	if err != nil {
		return metricsquery.MetricBoardChartResult{}, err
	}
	return queryLiveBoardChart(ctx, tx, caller, board, recordQueryChecksum(definition), 0, plan, *chart.Display)
}

func projectViewMetricCommandPlan(ctx context.Context, tx *sql.Tx, caller queryCaller, projectID, viewID string, query metricsquery.PanoramaMetricQueryInput) (metricPlan, error) {
	owner, err := queryviews.FindProjectViewMetricOwnerTx(ctx, tx, caller.viewsCaller(), projectID, viewID)
	if err != nil {
		return metricPlan{}, err
	}
	return prepareProjectViewMetricPlan(ctx, tx, caller, projectID, owner.View, query, false)
}

func projectProjectViewChartCommand(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID string, view viewsmodel.SavedView, chart *viewsmodel.MetricChart) error {
	display, err := configengine.NormalizeMetricChartDisplay(*chart.Display, *chart.Query)
	if err == nil {
		_, err = projectViewMetricCommandPlan(ctx, tx, metricCommandCaller(actor), projectID, view.ID, *chart.Query)
	}
	if err != nil {
		issue, ok := errs.As(projectViewMetricChartQueryError(err))
		if !ok || (issue.Code != "metric_chart_unavailable" && !(actor.IsApplication() && issue.Code == "application_operation_forbidden")) {
			return err
		}
		chart.Available, chart.Query, chart.Display = false, nil, nil
		return nil
	}
	chart.Available, chart.Display = true, &display
	chart.Query.Bindings = nil
	if !view.CanEdit {
		chart.Query = nil
	}
	return nil
}

func projectMetricBoardChartCommand(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, board viewsmodel.MetricBoard, chart viewsmodel.MetricChart) (viewsmodel.MetricBoardChart, error) {
	result := viewsmodel.MetricBoardChart{MetricChart: chart, Layout: chart.BoardSettings.Layout}
	result.PanoramaPublication, result.BoardSettings = nil, nil
	caller := metricCommandCaller(actor)
	readChart := storedMetricChart{MetricChart: metricsquery.MetricChart{Query: chart.Query, Display: chart.Display, UpdateMode: chart.UpdateMode},
		board:               &metricBoardChartSettings{Source: chart.BoardSettings.Source},
		panoramaPublication: metricCommandPublication(chart.PanoramaPublication),
	}
	_, display, err := prepareSavedMetricBoardChartTx(ctx, tx, caller, metricCommandBoard(board), readChart, false)
	if err != nil {
		issue, ok := errs.As(err)
		if !ok || (issue.Code != "metric_chart_unavailable" && issue.Code != "application_operation_forbidden") {
			return viewsmodel.MetricBoardChart{}, err
		}
		result.Available, result.Query, result.Display = false, nil, nil
		return result, nil
	}
	result.Available, result.Display = true, &display
	result.Query.Bindings = nil
	if board.CanEdit {
		result.Source = &chart.BoardSettings.Source
	} else {
		result.Query = nil
	}
	return result, nil
}

func lockMetricBoardChartSourceProjects(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, board viewsmodel.MetricBoard, source MetricBoardChartSource,
	loadPanorama func(context.Context, *sql.Tx, viewsmodel.Actor, string) (viewsmodel.PanoramaView, error),
) (*viewsmodel.PanoramaMetricSourcePublication, error) {
	projects := make([]string, 0, len(source.Sources)+2)
	if board.ProjectID != "" {
		projects = append(projects, board.ProjectID)
	}
	if source.ProjectID != "" {
		projects = append(projects, source.ProjectID)
	}
	var panoramaRevision int64
	if source.Kind == metricBoardSourcePanoramaView {
		view, err := loadPanorama(ctx, tx, actor, source.ViewID)
		if err != nil {
			return nil, metricBoardSourceError(err)
		}
		source.Sources, panoramaRevision = view.Sources, view.RowRevision
	}
	for _, item := range source.Sources {
		projects = append(projects, item.ProjectID)
	}
	slices.Sort(projects)
	for _, projectID := range slices.Compact(projects) {
		project, _, _, err := authzread.ProjectRoleAccessWithProject(ctx, tx, actor.Subject, projectID, true)
		if err != nil {
			return nil, metricBoardSourceError(err)
		}
		if board.ProjectID == "" && project.SpaceID != board.SpaceID {
			return nil, metricBoardSourceUnavailable()
		}
	}
	if panoramaRevision == 0 {
		return nil, nil
	}
	view, err := loadPanorama(ctx, tx, actor, source.ViewID)
	if err != nil {
		return nil, metricBoardSourceError(err)
	}
	if view.RowRevision != panoramaRevision {
		return nil, errs.Conflict("stale_view_revision", "全景视图已更改，请刷新后重试")
	}
	return querypanorama.CaptureMetricPublicationTx(ctx, tx, actor, view)
}
