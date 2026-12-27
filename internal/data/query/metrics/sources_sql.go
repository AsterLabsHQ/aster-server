package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
)

const (
	projectRowColumnsSQL = authzsql.ProjectRowColumns

	metricChartSelectColsSQL = `SELECT id, name, owner_kind, COALESCE(panorama_view_id,project_view_id,metric_board_id::text),
		COALESCE(project_id,''), revision, query_definition, display, board_settings, update_mode FROM metric_charts WHERE `

	recordWorkflowEpochSQL = `COALESCE((SELECT migration.record_revision FROM record_workflow_migrations migration
		WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(r.tenant_id,r.project_id,r.id)
		ORDER BY migration.record_revision DESC LIMIT 1),0)`

	projectDefinitionVersionSQL = `(revision = 1 OR definition_draft_revision IS NOT NULL)`

	metricBoardSelectSQL = `SELECT b.id, b.space_id, COALESCE(b.project_id,''), b.name, b.filters, b.revision, b.access_mode,
		($3::boolean OR COALESCE(board_grant.role,'')='collaborator')
		FROM metric_boards b
		LEFT JOIN LATERAL (
			SELECT candidate.role, candidate.is_direct FROM (
				SELECT grant_row.role, true AS is_direct FROM metric_board_member_grants grant_row
				WHERE (grant_row.tenant_id,grant_row.board_id,grant_row.member_id)=(b.tenant_id,b.id,$2)
				UNION ALL
				SELECT grant_row.role, false FROM metric_board_group_grants grant_row
				JOIN tenant_permission_groups g ON (g.tenant_id,g.id)=(grant_row.tenant_id,grant_row.group_id)
				JOIN tenant_permission_group_effective_members roster ON (roster.tenant_id,roster.group_id,roster.member_id)=(g.tenant_id,g.id,$2)
				WHERE (grant_row.tenant_id,grant_row.board_id)=(b.tenant_id,b.id) AND g.active
				AND permission_group_space_allows(g.tenant_id,g.space_id,b.project_id,CASE WHEN b.project_id IS NULL THEN b.space_id END,$2)
			) candidate ORDER BY (candidate.role='collaborator') DESC, candidate.is_direct DESC LIMIT 1
		) board_grant ON $2<>''
		WHERE b.tenant_id=$1 AND b.deleted_at IS NULL
		AND (b.access_mode<>'restricted' OR ($3)::boolean OR board_grant.role IS NOT NULL)
		AND ($2<>'' OR b.access_mode='project')
		AND (b.id,b.space_id)=($4,$5) AND b.project_id IS NOT DISTINCT FROM NULLIF($6,'')`
)

type metricChartQueryData struct {
	Bindings viewsmodel.ColumnBindings `json:"columnBindings,omitempty"`
	metricsquery.PanoramaMetricQueryInput
	PanoramaPublication *panoramaMetricSourcePublication `json:"panoramaPublication,omitempty"`
}

func panoramaMetricChartOwner(viewID string) metricsquery.MetricChartOwner {
	return metricsquery.MetricChartOwner{Kind: metricChartPanoramaViewOwner, ID: viewID}
}

func projectViewMetricChartOwner(projectID, viewID string) metricsquery.MetricChartOwner {
	return metricsquery.MetricChartOwner{Kind: metricChartProjectViewOwner, ID: viewID, ProjectID: projectID}
}

func metricBoardChartOwner(boardID string) metricsquery.MetricChartOwner {
	return metricsquery.MetricChartOwner{Kind: metricChartBoardOwner, ID: boardID}
}

func findMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, owner metricsquery.MetricChartOwner, chartID string) (storedMetricChart, error) {
	if !metricsquery.ValidMetricChartID(chartID) {
		return storedMetricChart{}, errs.Invalid("invalid_metric_chart", "请选择有效的指标图表")
	}
	var row *sql.Row
	switch owner.Kind {
	case metricChartProjectViewOwner:
		query := metricChartSelectColsSQL + `(tenant_id,project_view_id,project_id)=($1,$2,$3) AND owner_kind='project_view' AND deleted_at IS NULL AND id=$4`
		row = tx.QueryRowContext(ctx, query, tenantID, owner.ID, owner.ProjectID, chartID)
	case metricChartBoardOwner:
		query := metricChartSelectColsSQL + `(tenant_id,metric_board_id)=($1,$2) AND owner_kind='metric_board' AND NULLIF($3,'') IS NULL AND deleted_at IS NULL AND id=$4`
		row = tx.QueryRowContext(ctx, query, tenantID, owner.ID, owner.ProjectID, chartID)
	default:
		query := metricChartSelectColsSQL + `(tenant_id,panorama_view_id)=($1,$2) AND owner_kind='panorama_view' AND project_id IS NOT DISTINCT FROM NULLIF($3,'') AND deleted_at IS NULL AND id=$4`
		row = tx.QueryRowContext(ctx, query, tenantID, owner.ID, owner.ProjectID, chartID)
	}
	chart, found, err := platformdb.ScanOptional(row, scanMetricChart)
	if err != nil {
		return storedMetricChart{}, err
	}
	if !found {
		return storedMetricChart{}, metricChartNotFound()
	}
	return chart, nil
}

func scanMetricChart(row platformdb.RowScanner) (storedMetricChart, error) {
	var chart storedMetricChart
	var definition, presentation, boardSettings []byte
	if err := row.Scan(
		&chart.ID, &chart.Name, &chart.Owner.Kind, &chart.Owner.ID, &chart.Owner.ProjectID,
		&chart.Revision, &definition, &presentation, &boardSettings, &chart.UpdateMode,
	); err != nil {
		return storedMetricChart{}, err
	}
	var query metricChartQueryData
	if err := json.Unmarshal(definition, &query); err != nil {
		return storedMetricChart{}, err
	}
	var display metricsquery.MetricChartDisplay
	if err := json.Unmarshal(presentation, &display); err != nil {
		return storedMetricChart{}, err
	}
	if boardSettings != nil {
		if err := json.Unmarshal(boardSettings, &chart.board); err != nil {
			return storedMetricChart{}, err
		}
	}
	query.PanoramaMetricQueryInput.Bindings = query.Bindings
	if pub := query.PanoramaPublication; pub != nil && pub.DefaultOperations != nil {
		pub.DefaultOperations.Bindings = pub.DefaultBindings
	}
	chart.Query, chart.Display = &query.PanoramaMetricQueryInput, &display
	chart.panoramaPublication = query.PanoramaPublication
	return chart, nil
}

type metricBoardRow struct {
	ID         string
	SpaceID    string
	ProjectID  string
	Name       string
	Filters    MetricBoardFilters
	Revision   int64
	AccessMode string
	CanEdit    bool
}

func metricBoardMissing() error {
	return errs.Concealed("metric_board_not_found", "度量看板不存在或无法访问")
}

func staleMetricBoardRevision() error {
	return errs.Conflict("stale_metric_board_revision", "度量看板已变更，请刷新后再编辑")
}

func metricBoardScopeError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return metricBoardMissing()
	}
	if problem, ok := errs.As(err); ok && (problem.Code == "project_not_found" || problem.Code == "space_not_found") {
		return metricBoardMissing()
	}
	return err
}

func findMetricBoard(ctx context.Context, tx *sql.Tx, caller queryCaller, id string) (metricBoardRow, error) {
	if !metricsquery.ValidMetricBoardID(id) {
		return metricBoardRow{}, errs.Invalid("invalid_metric_board", "请选择有效的度量看板")
	}
	if caller.Subject.Kind() == 0 && caller.InstallationTokenDigest != ([32]byte{}) {
		return metricBoardRow{}, errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
	}
	authorization, err := authz.NewTenantContext(tx, caller.Subject, caller.tenantID(), "metric_board.lookup")
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return metricBoardRow{}, applicationOperationForbidden()
	}
	if errors.Is(err, authz.ErrInvalidContext) {
		if caller.isApplication() {
			return metricBoardRow{}, errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
		}
		return metricBoardRow{}, metricBoardMissing()
	}
	if err != nil {
		return metricBoardRow{}, metricBoardScopeError(err)
	}
	if authorization.Subject().Kind() == authz.Installation {
		if err := querypanorama.VerifyInstallationTokenTx(ctx, authorization.Transaction(), caller.panoramaCaller(), authorization.Permission().InstallationScope); err != nil {
			return metricBoardRow{}, err
		}
	}
	var spaceID, projectID string
	err = authorization.Transaction().QueryRowContext(ctx,
		`SELECT space_id, COALESCE(project_id,'') FROM metric_boards WHERE (tenant_id,id)=($1,$2) AND deleted_at IS NULL`,
		authorization.TenantID(), id,
	).Scan(&spaceID, &projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return metricBoardRow{}, metricBoardMissing()
	}
	if err != nil {
		return metricBoardRow{}, err
	}
	if caller.isApplication() && projectID == "" {
		return metricBoardRow{}, metricBoardMissing()
	}
	resolvedSpaceID, role, err := resolveMetricBoardScopeRead(ctx, tx, caller, spaceID, projectID)
	if err != nil {
		return metricBoardRow{}, metricBoardScopeError(err)
	}
	var board metricBoardRow
	var filters []byte
	err = tx.QueryRowContext(ctx, metricBoardSelectSQL,
		authorization.TenantID(), authorization.Subject().MemberID(), role == "admin", id, resolvedSpaceID, projectID,
	).Scan(&board.ID, &board.SpaceID, &board.ProjectID, &board.Name, &filters, &board.Revision, &board.AccessMode, &board.CanEdit)
	if errors.Is(err, sql.ErrNoRows) {
		return metricBoardRow{}, metricBoardMissing()
	}
	if err != nil {
		return metricBoardRow{}, err
	}
	if err := json.Unmarshal(filters, &board.Filters); err != nil {
		return metricBoardRow{}, err
	}
	return board, nil
}

func resolveMetricBoardScopeRead(ctx context.Context, tx *sql.Tx, caller queryCaller, spaceID, projectID string) (string, string, error) {
	if caller.isApplication() && projectID == "" {
		return "", "", applicationOperationForbidden()
	}
	if projectID == "" {
		scope, err := authz.NewSpaceContext(tx, caller.Subject, caller.tenantID(), spaceID, "metric_board.read_space")
		if errors.Is(err, authz.ErrSubjectNotAllowed) {
			return "", "", applicationOperationForbidden()
		}
		if errors.Is(err, authz.ErrInvalidContext) {
			return "", "", errs.Concealed("space_not_found", "空间不存在或无法访问")
		}
		if err != nil {
			return "", "", err
		}
		var role string
		err = scope.Transaction().QueryRowContext(ctx,
			`SELECT m.role FROM active_spaces s
			JOIN space_effective_members m ON (m.tenant_id,m.space_id)=(s.tenant_id,s.id)
			WHERE (s.tenant_id,s.id,m.member_id)=($1,$2,$3)`,
			scope.TenantID(), scope.SpaceID(), scope.Subject().MemberID(),
		).Scan(&role)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", errs.Concealed("space_not_found", "空间不存在或无法访问")
		}
		return spaceID, role, err
	}
	scope, err := authz.NewProjectContext(tx, caller.Subject, caller.tenantID(), projectID, "metric_board.read")
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return "", "", applicationOperationForbidden()
	}
	if errors.Is(err, authz.ErrInvalidContext) {
		if caller.isApplication() {
			return "", "", errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
		}
		return "", "", errs.Concealed("project_not_found", "项目不存在或无法访问")
	}
	if err != nil {
		return "", "", err
	}
	if scope.Subject().Kind() == authz.Installation {
		if _, err := applicationProjectRevisionTx(ctx, scope.Transaction(), caller, scope.ProjectID(), scope.Permission().InstallationScope); err != nil {
			return "", "", err
		}
		var activeSpaceID string
		err := scope.Transaction().QueryRowContext(ctx,
			`SELECT space_id FROM active_projects WHERE (tenant_id,id)=($1,$2)`,
			scope.TenantID(), scope.ProjectID(),
		).Scan(&activeSpaceID)
		return activeSpaceID, "", err
	}
	proj, _, role, err := memberProjectAccessTx(ctx, scope.Transaction(), scope.Subject(), scope.ProjectID())
	if err != nil {
		return "", "", err
	}
	return proj.SpaceID, role, nil
}

func applicationProjectRevisionTx(ctx context.Context, tx *sql.Tx, caller queryCaller, projectID, requiredScope string) (int64, error) {
	if err := querypanorama.VerifyInstallationTokenTx(ctx, tx, caller.panoramaCaller(), requiredScope); err != nil {
		return 0, err
	}
	var revision int64
	err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(p.current_config_revision, 0)
		FROM active_projects p JOIN application_project_grants grant_role
			ON (grant_role.tenant_id, grant_role.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $2 AND grant_role.installation_id = $3`,
		caller.tenantID(), projectID, caller.installationID(),
	).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errs.Concealed("project_not_found", "项目不存在或无法访问")
	}
	return revision, err
}

func memberProjectAccessTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) (panoramaquery.Project, int64, string, error) {
	if subject.Kind() != authz.Member || subject.TenantID() == "" || subject.MemberID() == "" ||
		projectID == "" || strings.TrimSpace(projectID) != projectID {
		return panoramaquery.Project{}, 0, "", errs.Concealed("project_not_found", "项目不存在或无法访问")
	}
	project, configRev, role, err := authzread.ProjectRoleAccessWithProject(ctx, tx, subject, projectID, false)
	if err != nil {
		return panoramaquery.Project{}, 0, "", err
	}
	return panoramaquery.Project{
		ID:                project.ID,
		Name:              project.Name,
		SpaceID:           project.SpaceID,
		TemplateID:        project.TemplateID,
		TemplateRevision:  project.TemplateRevision,
		LifecycleRevision: project.LifecycleRevision,
	}, configRev, role, nil
}

func projectRecordReadAccessTx(ctx context.Context, tx *sql.Tx, caller queryCaller, projectID string) (int64, bool, error) {
	if caller.Subject.Kind() == 0 && caller.InstallationTokenDigest != ([32]byte{}) {
		return 0, false, errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return 0, false, errs.Concealed("project_not_found", "项目不存在或无法访问")
	}
	var revision int64
	var role string
	var err error
	if caller.isApplication() {
		revision, err = applicationProjectRevisionTx(ctx, tx, caller, projectID, "work_items:read")
	} else {
		_, revision, role, err = memberProjectAccessTx(ctx, tx, caller.Subject, projectID)
	}
	if err == nil && revision == 0 {
		err = errs.Conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	return revision, role == "admin", err
}

func projectViewMetricProjectTx(ctx context.Context, tx *sql.Tx, caller queryCaller, projectID string) (panoramaquery.Project, string, bool, error) {
	var proj panoramaquery.Project
	var templateID sql.NullString
	var templateRev sql.NullInt64
	var spaceName string
	var editor bool
	query := `SELECT ` + projectRowColumnsSQL + `, CASE WHEN EXISTS (
		SELECT 1 FROM space_effective_members member
		WHERE (member.tenant_id,member.space_id,member.member_id)=(p.tenant_id,p.space_id,$3)
	) THEN space.name ELSE '' END, COALESCE(project_member.role='editor', false)
	FROM active_projects p JOIN spaces space ON (space.tenant_id,space.id)=(p.tenant_id,p.space_id)
	LEFT JOIN project_members project_member ON (project_member.tenant_id,project_member.project_id,project_member.member_id)=
		(p.tenant_id,p.id,$3)
	WHERE (p.tenant_id,p.id)=($1,$2)`
	err := tx.QueryRowContext(ctx, query, caller.tenantID(), projectID, caller.memberID()).Scan(
		&proj.ID, &proj.Name, &proj.SpaceID, &templateID, &templateRev, &proj.LifecycleRevision, &spaceName, &editor,
	)
	if templateID.Valid {
		proj.TemplateID = templateID.String
	}
	if templateRev.Valid {
		proj.TemplateRevision = templateRev.Int64
	}
	return proj, spaceName, editor, err
}

func (publication *panoramaMetricSourcePublication) apply(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	view querypanorama.MetricPanoramaView,
) (querypanorama.MetricPanoramaView, error) {
	if publication == nil {
		return querypanorama.MetricPanoramaView{}, errs.Concealed("metric_chart_not_found", "图表不存在或无法访问")
	}
	if caller.isApplication() {
		projects := make([]string, 0, len(publication.Sources))
		for _, s := range publication.Sources {
			projects = append(projects, s.ProjectID)
		}
		slices.Sort(projects)
		for _, projectID := range slices.Compact(projects) {
			_, err := applicationProjectRevisionTx(ctx, tx, caller, projectID, "work_items:read")
			if domain, ok := errs.As(err); ok && (domain.Code == "project_not_found" || domain.Code == "insufficient_scope") {
				return querypanorama.MetricPanoramaView{}, errs.Concealed("panorama_view_not_found", "全景视图不存在或无法访问")
			}
			if err != nil {
				return querypanorama.MetricPanoramaView{}, err
			}
		}
	}
	view.Sort, view.Scope = publication.Sort, publication.Scope
	view.Sources, view.Columns = publication.Sources, publication.Columns
	view.ColumnKinds, view.DefaultOperations = publication.ColumnKinds, publication.DefaultOperations
	return view, nil
}

func panoramaSavedMetricReadScope(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	view querypanorama.MetricPanoramaView,
	chart storedMetricChart,
) (querypanorama.MetricPanoramaView, error) {
	if caller.isApplication() || chart.UpdateMode == metricChartSnapshotMode {
		return chart.panoramaPublication.apply(ctx, tx, caller, view)
	}
	return view, nil
}

func preparePanoramaMetrics(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	view querypanorama.MetricPanoramaView,
	input metricsquery.PanoramaMetricQueryInput,
	includeProject bool,
) (metricPlan, error) {
	plan, err := newMetricPlan(input)
	if err != nil {
		return metricPlan{}, err
	}
	permID := "panorama_view.read"
	requireComplete := false
	if caller.isApplication() {
		permID = "metric_chart.read_sources"
		requireComplete = true
	}
	displaySources, stamps, operationSources, operationKinds, err := querypanorama.LoadPanoramaMetricSourcesTx(
		ctx, tx, caller.panoramaCaller(), view, permID, "", requireComplete, "panorama_view_not_found", includeProject,
	)
	if err != nil {
		return metricPlan{}, err
	}
	if caller.isApplication() && panoramaMetricUsesMemberSchedule(plan.input.Object) {
		return metricPlan{}, applicationOperationForbidden()
	}
	plan.panoramaReadSources = stamps
	plan.displaySources = displaySources
	kinds := operationKinds
	if plan.input.Object != panoramaMetricObjectWorkItem {
		kinds = objectMetricKinds(plan.input.Object)
	}
	if err := plan.resolveSources(ctx, tx, caller, view.SpaceID, operationSources, kinds); err != nil {
		return metricPlan{}, err
	}
	if err := validateMetricPlanApplicationAccess(plan, caller); err != nil {
		return metricPlan{}, err
	}
	plan.permissionFiltered = caller.isApplication() || slices.ContainsFunc(displaySources, func(s querypanorama.MetricSource) bool {
		return !s.Admin()
	})
	return plan, nil
}

type projectViewMetricSourceState struct {
	BusinessLineDirectoryRevision *int64
	FormulaRecords                string
}

func requireProjectViewMetricSource(view viewsquery.SavedView) error {
	if view.Mode == "tree" {
		return errs.Conflict("metric_chart_unavailable", "树形视图暂不支持指标图表查询")
	}
	return nil
}

func prepareProjectViewMetricPlan(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	projectID string,
	view viewsquery.SavedView,
	input metricsquery.PanoramaMetricQueryInput,
	execute bool,
) (metricPlan, error) {
	if err := requireProjectViewMetricSource(view); err != nil {
		return metricPlan{}, err
	}
	plan, err := newMetricPlan(input)
	if err != nil {
		return metricPlan{}, err
	}
	revision, admin, err := projectRecordReadAccessTx(ctx, tx, caller, projectID)
	if err != nil {
		return metricPlan{}, err
	}
	if caller.isApplication() && panoramaMetricUsesMemberSchedule(plan.input.Object) {
		return metricPlan{}, applicationOperationForbidden()
	}
	plan.permissionFiltered = !admin
	plan.projectViewCriteriaAudience = view.CriteriaAudience
	plan.projectView = &view
	project, spaceName, editor, err := projectViewMetricProjectTx(ctx, tx, caller, projectID)
	if err != nil {
		return metricPlan{}, err
	}
	var allowedTypes []string
	if view.TypeID != "" {
		allowedTypes = []string{view.TypeID}
	}
	sources, kinds, err := querypanorama.LoadProjectMetricSourcesTx(
		ctx, tx, caller.panoramaCaller(), project, spaceName, admin, editor,
		allowedTypes, revision, panoramaMetricColumnIDs(plan.input), plan.input.Object != panoramaMetricObjectWorkItem,
	)
	if err != nil {
		return metricPlan{}, err
	}
	if len(sources) == 0 && view.TypeID != "" {
		return metricPlan{}, errs.Conflict("metric_chart_unavailable", "视图的工作项类型已不可用")
	}
	if plan.input.Object != panoramaMetricObjectWorkItem {
		kinds = objectMetricKinds(plan.input.Object)
	}
	if err := plan.resolveSources(ctx, tx, caller, project.SpaceID, sources, kinds); err != nil {
		return metricPlan{}, err
	}
	if err := validateMetricPlanApplicationAccess(plan, caller); err != nil {
		return metricPlan{}, err
	}
	view.FormulaSort, view.FieldSorts = nil, nil
	state := []any{projectID, revision}
	for i := range plan.sources {
		criteriaState, err := plan.applyProjectViewSourceCriteria(ctx, tx, caller, &plan.sources[i], view, execute)
		if err != nil {
			return metricPlan{}, err
		}
		state = append(state, criteriaState)
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return metricPlan{}, err
	}
	plan.sourceState = recordQueryChecksum(encoded)
	return plan, nil
}

func (plan metricPlan) applyProjectViewSourceCriteria(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	source *querypanorama.MetricSource,
	view viewsquery.SavedView,
	execute bool,
) (projectViewMetricSourceState, error) {
	var chartOpFilterJSON any
	chartOpColFieldsJSON := "{}"
	chartOpColOptsJSON := "{}"
	if execute && plan.input.Object == panoramaMetricObjectWorkItem && plan.input.Filter != nil {
		rawFilter, err := querypanorama.CompileOperationFilter(*plan.input.Filter, plan.kinds)
		if err != nil {
			return projectViewMetricSourceState{}, err
		}
		chartOpFilterJSON = string(rawFilter)
		filterCols := collectFilterFields(*plan.input.Filter, nil)
		colFields, colOpts := sourceColumnMaps(*source, filterCols, plan.input.Bindings)
		rawFields, err := json.Marshal(colFields)
		if err != nil {
			return projectViewMetricSourceState{}, err
		}
		rawOpts, err := json.Marshal(colOpts)
		if err != nil {
			return projectViewMetricSourceState{}, err
		}
		chartOpColFieldsJSON = string(rawFields)
		chartOpColOptsJSON = string(rawOpts)
	}
	var captureRollup func(string, []string, bool, bool, bool) error
	if plan.publicCapture != nil {
		captureRollup = plan.publicCapture.rollupRecorder(source.ProjectID())
	}
	criteria, err := queryviews.PrepareProjectViewMetricCriteriaTx(
		ctx, tx, caller.viewsCaller(), source.ProjectID(), source.TypeID(),
		source.Admin(), source.Editor(), plan.publicOnly, captureRollup, view, plan.input.Search,
		chartOpFilterJSON, chartOpColFieldsJSON, chartOpColOptsJSON, execute,
	)
	if err != nil {
		return projectViewMetricSourceState{}, err
	}
	if view.Scope == "fixed" {
		source.ParentFilter.FixedProjectViewID = view.ID
	}
	source.ParentFilter.StatusID = view.StatusID
	source.ParentFilter.StatusIsCategory = view.TypeID == "" && view.StatusID != ""
	source.ParentFilter.AssigneeID = view.AssigneeID
	if view.Search != "" && view.Search != plan.input.Search {
		source.ParentFilter.ExtraSearch = view.Search
	}
	if criteria.HasBusinessLine {
		source.ParentFilter.HasBusinessLine = true
		source.ParentFilter.BusinessLineIDs = criteria.BusinessLineIDs
		source.ParentFilter.IncludeUnassignedBL = criteria.IncludeUnassignedBL
	}
	if criteria.HasNativeFilter {
		var raw json.RawMessage = json.RawMessage(criteria.NativeFilterJSON)
		source.ParentFilter.ViewNativeFilter = raw
	}
	if criteria.HasFormulaFilter {
		source.ParentFilter.HasFormulaFilter = true
		source.ParentFilter.FormulaRecordIDs = criteria.FormulaRecordIDs
	}
	return projectViewMetricSourceState{
		BusinessLineDirectoryRevision: criteria.BusinessLineDirectoryRevision,
		FormulaRecords:                criteria.FormulaRecordsChecksum,
	}, nil
}

func sourceColumnMaps(source querypanorama.MetricSource, columnIDs []string, bindings viewsmodel.ColumnBindings) (map[string]string, map[string]map[string][]string) {
	colFields := make(map[string]string, len(columnIDs))
	colOpts := make(map[string]map[string][]string)
	for _, colID := range columnIDs {
		fid, kind, opts := source.ColumnFieldSpec(colID)
		if fid == "" {
			continue
		}
		colFields[colID] = fid
		if kind == "select" && len(opts) > 0 {
			colOpts[colID] = querypanorama.FilterOptionLabelsWithParents(opts, source.ColumnOptionParents(colID), bindings, source.ProjectID(), source.TypeID(), colID)
		}
	}
	return colFields, colOpts
}

type metricBoardResolvedSource struct {
	projectViewCriteriaAudience string
	spaceID                     string
	projectViewRevision         metricsquery.ProjectViewReadRevision
	panoramaState               metricsquery.PanoramaReadRevision
	sources                     []querypanorama.MetricSource
	kinds                       map[string]string
	permissionFiltered          bool
	projectView                 *viewsquery.SavedView
}

func prepareMetricBoardChartPlan(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	board metricBoardRow,
	source MetricBoardChartSource,
	publication *panoramaMetricSourcePublication,
	published bool,
	input metricsquery.PanoramaMetricQueryInput,
	execute bool,
) (metricPlan, error) {
	plan, err := newMetricPlan(input)
	if err != nil {
		return metricPlan{}, err
	}
	resolved, err := resolveMetricBoardSource(ctx, tx, caller, board, source, publication, published, plan.input)
	if err != nil {
		return metricPlan{}, metricBoardSourceError(err)
	}
	if caller.isApplication() && panoramaMetricUsesMemberSchedule(plan.input.Object) {
		return metricPlan{}, applicationOperationForbidden()
	}
	// Saved chart readers translate invalid bindings to a conflict. New
	// definitions report validation errors directly to the editor.
	if err := plan.resolveSources(ctx, tx, caller, resolved.spaceID, resolved.sources, resolved.kinds); err != nil {
		return metricPlan{}, err
	}
	if err := validateMetricPlanApplicationAccess(plan, caller); err != nil {
		return metricPlan{}, err
	}
	filters, err := normalizeMetricBoardFilters(board.Filters)
	if err != nil {
		return metricPlan{}, err
	}
	plan.projectViewCriteriaAudience = resolved.projectViewCriteriaAudience
	plan.projectView = resolved.projectView
	plan.boardScope = &metricBoardDrilldownScope{SpaceID: board.SpaceID, ProjectID: board.ProjectID, Filters: filters}
	plan.permissionFiltered = resolved.permissionFiltered || caller.isApplication()
	state := []any{source.Kind, source.ProjectID, source.ViewID, resolved.projectViewRevision, resolved.panoramaState}
	plan.boardPanoramaSource = resolved.panoramaState != ""
	for i := range plan.sources {
		item := &plan.sources[i]
		plan.permissionFiltered = plan.permissionFiltered || !item.Admin()
		if len(filters.WorkItemTypes) != 0 && !slices.Contains(filters.WorkItemTypes, MetricBoardTypeFilter{
			ProjectID: item.ProjectID(),
			TypeID:    item.TypeID(),
		}) {
			item.ParentFilter.BoardRejected = true
		}
		item.ParentFilter.BoardCreatedFrom = filters.CreatedFrom
		item.ParentFilter.BoardCreatedBefore = filters.CreatedBefore
		item.ParentFilter.BoardAssigneeMemberID = filters.AssigneeMemberIDs
		if resolved.projectView != nil {
			criteriaState, err := plan.applyProjectViewSourceCriteria(ctx, tx, caller, item, *resolved.projectView, execute)
			if err != nil {
				return metricPlan{}, metricBoardChartQueryError(err)
			}
			state = append(state, criteriaState)
		}
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return metricPlan{}, err
	}
	plan.sourceState = recordQueryChecksum(encoded)
	return plan, nil
}

func resolveMetricBoardSource(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	board metricBoardRow,
	source MetricBoardChartSource,
	publication *panoramaMetricSourcePublication,
	published bool,
	input metricsquery.PanoramaMetricQueryInput,
) (metricBoardResolvedSource, error) {
	switch source.Kind {
	case metricBoardSourceProject, metricBoardSourceProjectView:
		var view viewsquery.SavedView
		var viewRev metricsquery.ProjectViewReadRevision
		if source.Kind == metricBoardSourceProjectView {
			owner, err := queryviews.FindProjectViewMetricOwnerTx(ctx, tx, caller.viewsCaller(), source.ProjectID, source.ViewID)
			if err != nil {
				return metricBoardResolvedSource{}, err
			}
			if err := requireProjectViewMetricSource(owner.View); err != nil {
				return metricBoardResolvedSource{}, err
			}
			view = owner.View
			viewRev = owner.ReadRevision
		}
		revision, admin, err := projectRecordReadAccessTx(ctx, tx, caller, source.ProjectID)
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
		project, spaceName, editor, err := projectViewMetricProjectTx(ctx, tx, caller, source.ProjectID)
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
		if board.ProjectID == "" && project.SpaceID != board.SpaceID {
			return metricBoardResolvedSource{}, metricBoardSourceUnavailable()
		}
		var allowedTypes []string
		if view.TypeID != "" {
			allowedTypes = []string{view.TypeID}
		}
		sources, kinds, err := querypanorama.LoadProjectMetricSourcesTx(
			ctx, tx, caller.panoramaCaller(), project, spaceName, admin, editor,
			allowedTypes, revision, panoramaMetricColumnIDs(input), input.Object != panoramaMetricObjectWorkItem,
		)
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
		if len(sources) == 0 && view.TypeID != "" {
			return metricBoardResolvedSource{}, errs.Conflict("metric_chart_unavailable", "视图的工作项类型已不可用")
		}
		if input.Object != panoramaMetricObjectWorkItem {
			kinds = objectMetricKinds(input.Object)
		}
		var savedPtr *viewsquery.SavedView
		if view.ID != "" {
			view.FormulaSort, view.FieldSorts = nil, nil
			vCopy := view
			savedPtr = &vCopy
		}
		return metricBoardResolvedSource{
			spaceID:                     project.SpaceID,
			projectViewRevision:         viewRev,
			sources:                     sources,
			kinds:                       kinds,
			projectViewCriteriaAudience: view.CriteriaAudience,
			permissionFiltered:          !admin,
			projectView:                 savedPtr,
		}, nil

	case metricBoardSourceCrossProject:
		sources, kinds, err := querypanorama.LoadCrossProjectMetricSourcesTx(
			ctx, tx, caller.panoramaCaller(), board.ProjectID, board.SpaceID, source.Sources, source.Columns,
		)
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
		if input.Object != panoramaMetricObjectWorkItem {
			kinds = objectMetricKinds(input.Object)
		}
		return metricBoardResolvedSource{spaceID: board.SpaceID, sources: sources, kinds: kinds}, nil

	case metricBoardSourcePanoramaView:
		view, err := querypanorama.FindPanoramaMetricViewTx(ctx, tx, caller.panoramaCaller(), source.ViewID, false)
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
		if published {
			view, err = publication.apply(ctx, tx, caller, view)
			if err != nil {
				return metricBoardResolvedSource{}, err
			}
		}
		filterSpace := ""
		if board.ProjectID == "" {
			filterSpace = board.SpaceID
		}
		_, stamps, projectedSources, operationKinds, err := querypanorama.LoadPanoramaMetricSourcesTx(
			ctx, tx, caller.panoramaCaller(), view, "metric_chart.read_sources", filterSpace, published, "metric_chart_unavailable", true,
		)
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
		var effective PanoramaViewOperations
		if view.DefaultOperations != nil && view.DefaultOperations.Filter != nil {
			wanted := PanoramaViewOperations{Filter: view.DefaultOperations.Filter, Bindings: view.DefaultOperations.Bindings}
			filterCols := collectFilterFields(*wanted.Filter, nil)
			if !querypanorama.ValidColumnBindings(projectedSources, filterCols, wanted.Bindings, viewsmodel.FilterLabels(wanted.Filter)) {
				return metricBoardResolvedSource{}, metricBoardSourceUnavailable()
			}
			if querypanorama.ValidDefaultOperations(wanted, operationKinds) {
				effective = wanted
				rawOpFilter, err := querypanorama.CompileOperationFilter(*wanted.Filter, operationKinds)
				if err != nil {
					return metricBoardResolvedSource{}, err
				}
				for i := range projectedSources {
					colFields, colOpts := sourceColumnMaps(projectedSources[i], filterCols, wanted.Bindings)
					projectedSources[i].ParentFilter.MappedOpFilter = json.RawMessage(rawOpFilter)
					projectedSources[i].ParentFilter.MappedOpColFields = colFields
					projectedSources[i].ParentFilter.MappedOpColOpts = colOpts
				}
			} else if published {
				return metricBoardResolvedSource{}, metricBoardSourceUnavailable()
			}
		}
		members, err := querypanorama.VisibleFixedMembersTx(ctx, tx, caller.Subject, projectedSources)
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
		scopeJSON, err := json.Marshal([]string{
			"metric_board_panorama_source_v1", caller.tenantID(), caller.memberID(),
			caller.appID(), caller.installationID(), board.ID, view.ID,
		})
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
		revision, err := querypanorama.RecordReadRevision(recordQueryChecksum(scopeJSON), view, stamps, effective, operationKinds, members)
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
		kinds := operationKinds
		if input.Object != panoramaMetricObjectWorkItem {
			kinds = objectMetricKinds(input.Object)
		}
		return metricBoardResolvedSource{
			spaceID:       view.SpaceID,
			sources:       projectedSources,
			kinds:         kinds,
			panoramaState: revision,
		}, nil

	default:
		return metricBoardResolvedSource{}, metricBoardSourceUnavailable()
	}
}

// Record detail metric chart context & definition structures.
type detailProjectDefinition struct {
	Types     []detailProjectType     `json:"types"`
	Relations []detailProjectRelation `json:"relations,omitempty"`
	Workflows []detailProjectWorkflow `json:"workflows,omitempty"`
}

type detailProjectType struct {
	ID                 string                     `json:"id"`
	IsTask             bool                       `json:"isTask,omitempty"`
	WorkflowIDs        []string                   `json:"workflowIds,omitempty"`
	DetailMetricCharts []detailProjectMetricChart `json:"detailMetricCharts,omitempty"`
}

type detailProjectRelation struct {
	ID           string `json:"id"`
	SourceTypeID string `json:"sourceTypeId"`
	TargetTypeID string `json:"targetTypeId"`
	Hierarchy    bool   `json:"hierarchy,omitempty"`
}

type detailProjectWorkflow struct {
	ID       string                 `json:"id"`
	NodeFlow *detailProjectNodeFlow `json:"nodeFlow,omitempty"`
}

type detailProjectNodeFlow struct {
	Nodes []detailProjectNode `json:"nodes"`
}

type detailProjectNode struct {
	ID         string `json:"id"`
	Completion string `json:"completion"`
}

type detailProjectMetricChart struct {
	Key        string                                `json:"key"`
	Name       string                                `json:"name"`
	Source     ProjectDetailMetricSource             `json:"source"`
	Query      metricsquery.PanoramaMetricQueryInput `json:"query"`
	Display    metricsquery.MetricChartDisplay       `json:"display"`
	UpdateMode string                                `json:"updateMode,omitempty"`
}

type recordDetailMetricContext struct {
	tx                 *sql.Tx
	caller             queryCaller
	admin              bool
	editor             bool
	project            panoramaquery.Project
	spaceName          string
	recordID           string
	recordTypeID       string
	definition         detailProjectDefinition
	definitionRevision int64
	kind               detailProjectType
	chartIDs           map[string]string
}

func loadRecordDetailMetricContext(ctx context.Context, tx *sql.Tx, caller queryCaller, projectID, recordID string) (recordDetailMetricContext, error) {
	configRevision, admin, err := projectRecordReadAccessTx(ctx, tx, caller, projectID)
	if err != nil {
		return recordDetailMetricContext{}, err
	}
	if !metricsquery.ValidWorkItemID(recordID) {
		return recordDetailMetricContext{}, errs.Concealed("record_not_found", "工作项不存在或无法访问")
	}
	rowVisible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)
	var recordTypeID string
	err = tx.QueryRowContext(ctx,
		`SELECT r.type_id FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+rowVisible,
		caller.tenantID(), projectID, recordID, caller.memberID(), admin,
	).Scan(&recordTypeID)
	if errors.Is(err, sql.ErrNoRows) {
		return recordDetailMetricContext{}, errs.Concealed("record_not_found", "工作项不存在或无法访问")
	}
	if err != nil {
		return recordDetailMetricContext{}, err
	}

	var defRevision int64
	if configRevision > 0 {
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE((SELECT revision FROM project_config_revisions
				WHERE (tenant_id, project_id) = ($1, $2) AND revision <= $3 AND `+projectDefinitionVersionSQL+`
				ORDER BY revision DESC LIMIT 1), 0)`,
			caller.tenantID(), projectID, configRevision,
		).Scan(&defRevision); err != nil {
			return recordDetailMetricContext{}, err
		}
	}
	var rawDef []byte
	err = tx.QueryRowContext(ctx,
		`SELECT definition FROM project_config_revisions WHERE (tenant_id,project_id,revision)=($1,$2,$3)`,
		caller.tenantID(), projectID, defRevision,
	).Scan(&rawDef)
	if errors.Is(err, sql.ErrNoRows) {
		return recordDetailMetricContext{}, errs.Concealed("project_config_not_found", "项目配置版本不存在或无法访问")
	}
	if err != nil {
		return recordDetailMetricContext{}, err
	}
	var definition detailProjectDefinition
	if err := json.Unmarshal(rawDef, &definition); err != nil {
		return recordDetailMetricContext{}, err
	}
	typeIdx := slices.IndexFunc(definition.Types, func(t detailProjectType) bool { return t.ID == recordTypeID })
	if typeIdx < 0 {
		return recordDetailMetricContext{}, metricChartNotFound()
	}
	kind := definition.Types[typeIdx]
	project, spaceName, editor, err := projectViewMetricProjectTx(ctx, tx, caller, projectID)
	if err != nil {
		return recordDetailMetricContext{}, err
	}
	chartKeys := make([]string, len(kind.DetailMetricCharts))
	queries := make(map[string]*metricsquery.PanoramaMetricQueryInput, len(chartKeys))
	for i := range kind.DetailMetricCharts {
		chart := &kind.DetailMetricCharts[i]
		chartKeys[i], queries[chart.Key] = chart.Key, &chart.Query
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT chart_key, id, bindings FROM project_type_detail_chart_ids
		 WHERE (tenant_id,project_id,type_id)=($1,$2,$3) AND chart_key=ANY($4::text[])`,
		caller.tenantID(), projectID, kind.ID, chartKeys,
	)
	if err != nil {
		return recordDetailMetricContext{}, err
	}
	defer rows.Close()
	chartIDs := make(map[string]string)
	for rows.Next() {
		var key, id string
		var bindings []byte
		if err := rows.Scan(&key, &id, &bindings); err != nil {
			return recordDetailMetricContext{}, err
		}
		if err := json.Unmarshal(bindings, &queries[key].Bindings); err != nil {
			return recordDetailMetricContext{}, err
		}
		chartIDs[key] = id
	}
	if err := rows.Err(); err != nil {
		return recordDetailMetricContext{}, err
	}
	return recordDetailMetricContext{
		tx:                 tx,
		caller:             caller,
		admin:              admin,
		editor:             editor,
		project:            project,
		spaceName:          spaceName,
		recordID:           recordID,
		recordTypeID:       recordTypeID,
		definition:         definition,
		definitionRevision: defRevision,
		kind:               kind,
		chartIDs:           chartIDs,
	}, nil
}

func (detail recordDetailMetricContext) findChart(chartID string) (detailProjectMetricChart, error) {
	for _, chart := range detail.kind.DetailMetricCharts {
		if detail.chartIDs[chart.Key] == chartID {
			if chart.UpdateMode == "" {
				chart.UpdateMode = metricChartLiveMode
			}
			return chart, nil
		}
	}
	return detailProjectMetricChart{}, metricChartNotFound()
}

func (detail recordDetailMetricContext) recordRevision(ctx context.Context) (metricsquery.WorkItemRevision, error) {
	revs, err := querypanorama.LoadWorkItemRevisionsTx(ctx, detail.tx, detail.caller.Subject, []querypanorama.WorkItemRevisionTargetSpec{
		{ProjectID: detail.project.ID, RecordID: detail.recordID, Admin: detail.admin},
	})
	if err != nil {
		return "", err
	}
	rev := revs[[2]string{detail.project.ID, detail.recordID}]
	if rev == "" {
		return "", errs.Concealed("record_not_found", "工作项不存在或无法访问")
	}
	return rev, nil
}

func (detail recordDetailMetricContext) prepareChart(ctx context.Context, chart detailProjectMetricChart) (metricPlan, metricsquery.MetricChartDisplay, error) {
	plan, err := newMetricPlan(chart.Query)
	if err != nil {
		return metricPlan{}, metricsquery.MetricChartDisplay{}, recordDetailMetricChartQueryError(err)
	}
	if plan.input.Object != panoramaMetricObjectWorkItem {
		return metricPlan{}, metricsquery.MetricChartDisplay{}, recordDetailMetricUnavailable()
	}
	allowedTypes, err := detailSourceTypeIDs(detail.definition, detail.kind, chart.Source)
	if err != nil {
		return metricPlan{}, metricsquery.MetricChartDisplay{}, recordDetailMetricUnavailable()
	}
	scope, err := detail.sourceScope(ctx, chart.Source)
	if err != nil {
		return metricPlan{}, metricsquery.MetricChartDisplay{}, err
	}
	sources, kinds, err := querypanorama.LoadProjectMetricSourcesTx(
		ctx, detail.tx, detail.caller.panoramaCaller(), detail.project, detail.spaceName, detail.admin, detail.editor,
		sliceOrEmpty(allowedTypes), detail.definitionRevision, panoramaMetricColumnIDs(plan.input), false,
	)
	if err != nil {
		return metricPlan{}, metricsquery.MetricChartDisplay{}, err
	}
	if len(sources) == 0 && (chart.Source.TypeID != "" || chart.Source.Kind == projectDetailMetricRelation) {
		return metricPlan{}, metricsquery.MetricChartDisplay{}, recordDetailMetricUnavailable()
	}
	if err := plan.resolveSources(ctx, detail.tx, detail.caller, detail.project.SpaceID, sources, kinds); err != nil {
		return metricPlan{}, metricsquery.MetricChartDisplay{}, recordDetailMetricChartQueryError(err)
	}
	display, err := normalizeMetricChartDisplay(chart.Display, plan.input)
	if err != nil {
		return metricPlan{}, metricsquery.MetricChartDisplay{}, recordDetailMetricChartQueryError(err)
	}
	encoded, err := json.Marshal(scope)
	if err != nil {
		return metricPlan{}, metricsquery.MetricChartDisplay{}, err
	}
	plan.detailScope = &scope
	plan.sourceState = recordQueryChecksum(encoded)
	plan.permissionFiltered = !detail.admin
	return plan, display, nil
}

func (detail recordDetailMetricContext) sourceScope(ctx context.Context, source ProjectDetailMetricSource) (recordDetailMetricScope, error) {
	scope := recordDetailMetricScope{
		ProjectID: detail.project.ID,
		RecordID:  detail.recordID,
		TypeID:    detail.kind.ID,
		Source:    source,
	}
	if source.Kind != projectDetailMetricNodeSubtasks {
		return scope, nil
	}
	var pinnedFlow string
	err := detail.tx.QueryRowContext(ctx,
		`SELECT r.flow_key, r.flow_config_revision, `+recordWorkflowEpochSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`,
		detail.caller.tenantID(), scope.ProjectID, scope.RecordID,
	).Scan(&pinnedFlow, &scope.FlowRevision, &scope.WorkflowEpoch)
	if err != nil {
		return recordDetailMetricScope{}, err
	}
	if pinnedFlow != source.WorkflowID {
		return recordDetailMetricScope{}, recordDetailMetricUnavailable()
	}
	if err := querypanorama.ValidateTaskOwnerNodeTx(
		ctx, detail.tx, detail.caller.Subject, detail.project.ID, detail.admin, detail.editor, detail.recordID, source.NodeID,
	); err != nil {
		if domain, ok := errs.As(err); ok && domain.Code == "record_node_task_not_found" {
			return recordDetailMetricScope{}, recordDetailMetricUnavailable()
		}
		return recordDetailMetricScope{}, err
	}
	return scope, nil
}

func detailSourceTypeIDs(definition detailProjectDefinition, anchorType detailProjectType, source ProjectDetailMetricSource) ([]string, error) {
	optionalType := source.TypeID == "" || configIdentifier.MatchString(source.TypeID)
	validShape := false
	switch source.Kind {
	case projectDetailMetricHierarchyChildren:
		validShape = optionalType && source.RelationID == "" && source.Direction == "" && source.WorkflowID == "" && source.NodeID == ""
	case projectDetailMetricRelation:
		validShape = source.TypeID == "" && configIdentifier.MatchString(source.RelationID) &&
			(source.Direction == "forward" || source.Direction == "reverse") && source.WorkflowID == "" && source.NodeID == ""
	case projectDetailMetricNodeSubtasks:
		validShape = optionalType && configIdentifier.MatchString(source.WorkflowID) && configIdentifier.MatchString(source.NodeID) &&
			source.RelationID == "" && source.Direction == ""
	}
	if !validShape {
		return nil, errs.Invalid("invalid_project_detail_metric_source", "详情图表须选择直接子项、关联关系及方向，或所属流程的节点子任务")
	}
	types := indexBy(definition.Types, func(t detailProjectType) string { return t.ID })
	switch source.Kind {
	case projectDetailMetricHierarchyChildren:
		if source.TypeID != "" {
			if _, ok := types[source.TypeID]; !ok {
				return nil, errs.Invalid("invalid_project_detail_metric_source", "请选择已定义的子工作项类型")
			}
			return []string{source.TypeID}, nil
		}
		children := make(map[string]bool)
		for _, rel := range definition.Relations {
			if rel.Hierarchy && rel.SourceTypeID == anchorType.ID {
				if _, ok := types[rel.TargetTypeID]; ok {
					children[rel.TargetTypeID] = true
				}
			}
		}
		return slices.Sorted(maps.Keys(children)), nil
	case projectDetailMetricRelation:
		for _, rel := range definition.Relations {
			if rel.ID != source.RelationID {
				continue
			}
			from, to := rel.SourceTypeID, rel.TargetTypeID
			if source.Direction == "reverse" {
				from, to = to, from
			}
			if from == anchorType.ID {
				if _, ok := types[to]; ok {
					return []string{to}, nil
				}
			}
			break
		}
		return nil, errs.Invalid("invalid_project_detail_metric_source", "关联关系及方向须由当前工作项类型指向已定义的工作项类型")
	case projectDetailMetricNodeSubtasks:
		nodeExists := slices.Contains(anchorType.WorkflowIDs, source.WorkflowID) &&
			slices.ContainsFunc(definition.Workflows, func(wf detailProjectWorkflow) bool {
				return wf.ID == source.WorkflowID && wf.NodeFlow != nil &&
					slices.ContainsFunc(wf.NodeFlow.Nodes, func(n detailProjectNode) bool {
						return n.ID == source.NodeID && n.Completion != "automatic"
					})
			})
		if !nodeExists {
			return nil, errs.Invalid("invalid_project_detail_metric_source", "节点须属于当前工作项类型已绑定的流程，且不可自动完成")
		}
		if source.TypeID != "" {
			if !types[source.TypeID].IsTask {
				return nil, errs.Invalid("invalid_project_detail_metric_source", "请选择已定义的任务类型")
			}
			return []string{source.TypeID}, nil
		}
		ids := make([]string, 0, len(types))
		for _, kind := range definition.Types {
			if kind.IsTask {
				ids = append(ids, kind.ID)
			}
		}
		slices.Sort(ids)
		return ids, nil
	default:
		return nil, errs.Invalid("invalid_project_detail_metric_source", "度量图表的数据源无效")
	}
}
