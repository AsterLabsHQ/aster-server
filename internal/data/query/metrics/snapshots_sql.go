package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
)

type metricSnapshotScope struct {
	Ref                              metricsquery.MetricChartRef
	ProjectID, SpaceID, AnchorTypeID string
}

type metricSnapshotField struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
	FieldID   string `json:"fieldId"`
}

type metricSnapshotRelation struct {
	ProjectID       string `json:"projectId"`
	RelationID      string `json:"relationId"`
	SourceTypeID    string `json:"sourceTypeId"`
	TargetTypeID    string `json:"targetTypeId"`
	SelectorFieldID string `json:"selectorFieldId"`
}

type metricSnapshotRecord struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
	RecordID  string `json:"recordId"`
}

type metricSnapshotNode struct {
	ProjectID     string `json:"projectId"`
	RecordID      string `json:"recordId"`
	FlowRevision  int64  `json:"flowRevision"`
	FlowKey       string `json:"flowKey"`
	WorkflowEpoch int64  `json:"workflowEpoch"`
	NodeID        string `json:"nodeId"`
}

// A member key must still belong to its project, an option label to its
// field, and a status key to the record's pinned workflow.
type metricSnapshotKey struct {
	ProjectID    string `json:"projectId"`
	TypeID       string `json:"typeId,omitempty"`
	FieldID      string `json:"fieldId,omitempty"`
	Value        string `json:"value,omitempty"`
	RecordID     string `json:"recordId,omitempty"`
	FlowRevision int64  `json:"flowRevision"`
	FlowKey      string `json:"flowKey"`
}

type metricSnapshotProof struct {
	Keys         []metricSnapshotKey      `json:"keys"`
	ProjectIDs   []string                 `json:"projectIds"`
	Fields       []metricSnapshotField    `json:"fields"`
	Relations    []metricSnapshotRelation `json:"relations,omitempty"`
	Records      []metricSnapshotRecord   `json:"records"`
	Nodes        []metricSnapshotNode     `json:"nodes"`
	FixedMembers []PanoramaViewRecordRef  `json:"fixedMembers"`
}

type storedMetricSnapshot struct {
	metricsquery.MetricChartSnapshotSummary
	Scope                   metricSnapshotScope
	SourceScope, QueryScope string
	Result                  *metricsquery.MetricChartSnapshotResult
	Proof                   metricSnapshotProof
}

type metricSnapshotChart struct {
	scope       metricSnapshotScope
	chart       storedMetricChart
	plan        metricPlan
	sourceScope string
	queryScope  string
	sourceError error
}

const metricSnapshotSelectedColumnsSQL = `snapshot.id,snapshot.captured_at,snapshot.chart_revision,snapshot.source_scope,snapshot.query_scope,
	stream.owner_kind,COALESCE(stream.saved_chart_id,stream.detail_chart_id),
	COALESCE(chart.project_id,stream.anchor_project_id,''),COALESCE(chart.panorama_view_id,chart.project_view_id,''),
	COALESCE(chart.metric_board_id::text,''),COALESCE(stream.anchor_record_id::text,''),COALESCE(stream.anchor_type_id,''),
	COALESCE(chart.project_id,stream.anchor_project_id,board.project_id,''),COALESCE(panorama.space_id,board.space_id,project.space_id,''),
	snapshot.proof,`

const metricSnapshotFromSQL = ` FROM metric_chart_snapshots snapshot
	JOIN metric_chart_snapshot_streams stream ON (stream.tenant_id,stream.id)=(snapshot.tenant_id,snapshot.stream_id)
	LEFT JOIN metric_charts chart ON (chart.tenant_id,chart.id)=(stream.tenant_id,stream.saved_chart_id)
	LEFT JOIN metric_boards board ON (board.tenant_id,board.id)=(chart.tenant_id,chart.metric_board_id)
	LEFT JOIN panorama_views panorama ON (panorama.tenant_id,panorama.id)=(chart.tenant_id,chart.panorama_view_id)
	LEFT JOIN projects project ON (project.tenant_id,project.id)=(stream.tenant_id,COALESCE(chart.project_id,stream.anchor_project_id))`

const (
	metricSnapshotWhereDetailSQL = `stream.tenant_id=$1 AND stream.saved_chart_id IS NULL AND stream.detail_chart_id=$2
		AND (stream.anchor_project_id,stream.anchor_type_id,stream.anchor_record_id)=($3,$4,$5)
		AND stream.owner_kind='work_item_type_detail'`
	metricSnapshotWhereProjectViewSQL = `stream.tenant_id=$1 AND stream.saved_chart_id=$2 AND stream.owner_kind='project_view'
		AND (chart.project_id,chart.project_view_id)=($3,$4)`
	metricSnapshotWhereBoardSQL = `stream.tenant_id=$1 AND stream.saved_chart_id=$2 AND stream.owner_kind='metric_board'
		AND chart.metric_board_id=$3`
	metricSnapshotWherePanoramaSQL = `stream.tenant_id=$1 AND stream.saved_chart_id=$2 AND stream.owner_kind='panorama_view'
		AND chart.panorama_view_id=$3`
)

func listMetricSnapshots(ctx context.Context, tx *sql.Tx, tenantID string, scope metricSnapshotScope) ([]storedMetricSnapshot, error) {
	ref := scope.Ref
	var (
		rows *sql.Rows
		err  error
	)
	switch ref.Kind {
	case metricChartDetailOwner:
		rows, err = tx.QueryContext(ctx, `SELECT `+metricSnapshotSelectedColumnsSQL+`NULL::jsonb`+metricSnapshotFromSQL+
			` WHERE `+metricSnapshotWhereDetailSQL+` ORDER BY snapshot.sequence DESC`,
			tenantID, ref.ChartID, ref.ProjectID, scope.AnchorTypeID, ref.RecordID)
	case metricChartProjectViewOwner:
		rows, err = tx.QueryContext(ctx, `SELECT `+metricSnapshotSelectedColumnsSQL+`NULL::jsonb`+metricSnapshotFromSQL+
			` WHERE `+metricSnapshotWhereProjectViewSQL+` ORDER BY snapshot.sequence DESC`,
			tenantID, ref.ChartID, ref.ProjectID, ref.ViewID)
	case metricChartBoardOwner:
		rows, err = tx.QueryContext(ctx, `SELECT `+metricSnapshotSelectedColumnsSQL+`NULL::jsonb`+metricSnapshotFromSQL+
			` WHERE `+metricSnapshotWhereBoardSQL+` ORDER BY snapshot.sequence DESC`,
			tenantID, ref.ChartID, ref.BoardID)
	case metricChartPanoramaViewOwner:
		rows, err = tx.QueryContext(ctx, `SELECT `+metricSnapshotSelectedColumnsSQL+`NULL::jsonb`+metricSnapshotFromSQL+
			` WHERE `+metricSnapshotWherePanoramaSQL+` ORDER BY snapshot.sequence DESC`,
			tenantID, ref.ChartID, ref.ViewID)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []storedMetricSnapshot
	for rows.Next() {
		item, err := scanMetricSnapshot(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func latestMetricSnapshot(ctx context.Context, tx *sql.Tx, tenantID string, scope metricSnapshotScope) (storedMetricSnapshot, error) {
	ref := scope.Ref
	switch ref.Kind {
	case metricChartDetailOwner:
		return scanMetricSnapshot(tx.QueryRowContext(ctx, `SELECT `+metricSnapshotSelectedColumnsSQL+`snapshot.result`+metricSnapshotFromSQL+
			` WHERE `+metricSnapshotWhereDetailSQL+` ORDER BY snapshot.sequence DESC LIMIT 1`,
			tenantID, ref.ChartID, ref.ProjectID, scope.AnchorTypeID, ref.RecordID))
	case metricChartProjectViewOwner:
		return scanMetricSnapshot(tx.QueryRowContext(ctx, `SELECT `+metricSnapshotSelectedColumnsSQL+`snapshot.result`+metricSnapshotFromSQL+
			` WHERE `+metricSnapshotWhereProjectViewSQL+` ORDER BY snapshot.sequence DESC LIMIT 1`,
			tenantID, ref.ChartID, ref.ProjectID, ref.ViewID))
	case metricChartBoardOwner:
		return scanMetricSnapshot(tx.QueryRowContext(ctx, `SELECT `+metricSnapshotSelectedColumnsSQL+`snapshot.result`+metricSnapshotFromSQL+
			` WHERE `+metricSnapshotWhereBoardSQL+` ORDER BY snapshot.sequence DESC LIMIT 1`,
			tenantID, ref.ChartID, ref.BoardID))
	case metricChartPanoramaViewOwner:
		return scanMetricSnapshot(tx.QueryRowContext(ctx, `SELECT `+metricSnapshotSelectedColumnsSQL+`snapshot.result`+metricSnapshotFromSQL+
			` WHERE `+metricSnapshotWherePanoramaSQL+` ORDER BY snapshot.sequence DESC LIMIT 1`,
			tenantID, ref.ChartID, ref.ViewID))
	default:
		return storedMetricSnapshot{}, sql.ErrNoRows
	}
}

func loadMetricSnapshot(ctx context.Context, tx *sql.Tx, tenantID, snapshotID string) (storedMetricSnapshot, error) {
	return scanMetricSnapshot(tx.QueryRowContext(ctx, `SELECT `+metricSnapshotSelectedColumnsSQL+`snapshot.result`+metricSnapshotFromSQL+
		` WHERE (snapshot.tenant_id,snapshot.id)=($1,$2)`, tenantID, snapshotID))
}

func scanMetricSnapshot(row platformdb.RowScanner) (storedMetricSnapshot, error) {
	var stored storedMetricSnapshot
	var proof, result []byte
	scope := &stored.Scope
	ref := &scope.Ref
	if err := row.Scan(
		&stored.ID, &stored.CapturedAt, &stored.ChartRevision, &stored.SourceScope, &stored.QueryScope,
		&ref.Kind, &ref.ChartID, &ref.ProjectID, &ref.ViewID, &ref.BoardID, &ref.RecordID, &scope.AnchorTypeID,
		&scope.ProjectID, &scope.SpaceID, &proof, &result,
	); err != nil {
		return storedMetricSnapshot{}, err
	}
	stored.CapturedAt = stored.CapturedAt.UTC()
	if err := json.Unmarshal(proof, &stored.Proof); err != nil {
		return storedMetricSnapshot{}, err
	}
	if len(result) > 0 {
		if err := json.Unmarshal(result, &stored.Result); err != nil {
			return storedMetricSnapshot{}, err
		}
	}
	return stored, nil
}

func resolveMetricSnapshotChart(ctx context.Context, tx *sql.Tx, caller queryCaller, ref metricsquery.MetricChartRef) (metricSnapshotChart, error) {
	switch ref.Kind {
	case metricChartPanoramaViewOwner:
		return panoramaSnapshotChart(ctx, tx, caller, ref)
	case metricChartProjectViewOwner:
		return projectViewSnapshotChart(ctx, tx, caller, ref)
	case metricChartBoardOwner:
		return boardSnapshotChart(ctx, tx, caller, ref)
	case metricChartDetailOwner:
		return detailSnapshotChart(ctx, tx, caller, ref)
	default:
		return metricSnapshotChart{}, errs.Invalid("invalid_metric_chart_ref", "请选择有效的图表归属")
	}
}

func panoramaSnapshotChart(ctx context.Context, tx *sql.Tx, caller queryCaller, ref metricsquery.MetricChartRef) (metricSnapshotChart, error) {
	view, err := querypanorama.FindPanoramaMetricViewTx(ctx, tx, caller.panoramaCaller(), ref.ViewID, false)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, caller.tenantID(), panoramaMetricChartOwner(view.ID), ref.ChartID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	view, err = chart.panoramaPublication.apply(ctx, tx, caller, view)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	plan, prepareErr := preparePanoramaMetrics(ctx, tx, caller, view, *chart.Query, true)
	if prepareErr == nil && !panoramaPublicationPlanComplete(view.Sources, plan.sources) {
		prepareErr = metricBoardSourceUnavailable()
	}
	return newMetricSnapshotChart(
		metricSnapshotScope{Ref: ref, SpaceID: view.SpaceID}, chart, plan,
		panoramaSnapshotSourceProjects(view.Sources), panoramaSnapshotSourcePairs(view.Sources), chart.panoramaPublication,
		panoramaMetricChartQueryError(prepareErr),
	)
}

func projectViewSnapshotChart(ctx context.Context, tx *sql.Tx, caller queryCaller, ref metricsquery.MetricChartRef) (metricSnapshotChart, error) {
	owner, err := queryviews.FindProjectViewMetricOwnerTx(ctx, tx, caller.viewsCaller(), ref.ProjectID, ref.ViewID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	view := owner.View
	chart, err := findMetricChart(ctx, tx, caller.tenantID(), projectViewMetricChartOwner(ref.ProjectID, view.ID), ref.ChartID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	plan, prepareErr := prepareProjectViewMetricPlan(ctx, tx, caller, ref.ProjectID, view, *chart.Query, false)
	return newMetricSnapshotChart(
		metricSnapshotScope{Ref: ref, ProjectID: ref.ProjectID}, chart, plan,
		[]string{ref.ProjectID}, view.TypeID, view.Revision, projectViewMetricChartQueryError(prepareErr),
	)
}

func boardSnapshotChart(ctx context.Context, tx *sql.Tx, caller queryCaller, ref metricsquery.MetricChartRef) (metricSnapshotChart, error) {
	board, err := findMetricBoard(ctx, tx, caller, ref.BoardID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, caller.tenantID(), metricBoardChartOwner(board.ID), ref.ChartID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	scope := metricSnapshotScope{Ref: ref, ProjectID: board.ProjectID, SpaceID: board.SpaceID}
	source := chart.board.Source
	plan, err := prepareMetricBoardChartPlan(ctx, tx, caller, board, source, chart.panoramaPublication, true, *chart.Query, false)
	err = metricBoardChartQueryError(err)
	if err != nil {
		return newMetricSnapshotChart(scope, chart, plan, nil, nil, nil, err)
	}
	projects, sourceScope, viewCriteria, err := snapshotBoardSources(ctx, tx, caller, source, chart.panoramaPublication)
	return newMetricSnapshotChart(scope, chart, plan, projects, sourceScope,
		[]any{board.Filters, source, viewCriteria}, metricBoardSourceError(err))
}

func snapshotBoardSources(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	source MetricBoardChartSource,
	publication *panoramaMetricSourcePublication,
) ([]string, any, any, error) {
	switch source.Kind {
	case metricBoardSourceCrossProject:
		return panoramaSnapshotSourceProjects(source.Sources), panoramaSnapshotSourcePairs(source.Sources), 0, nil
	case metricBoardSourcePanoramaView:
		view, err := querypanorama.FindPanoramaMetricViewTx(ctx, tx, caller.panoramaCaller(), source.ViewID, false)
		if err != nil {
			return nil, nil, nil, err
		}
		view, err = publication.apply(ctx, tx, caller, view)
		if err != nil {
			return nil, nil, nil, err
		}
		return panoramaSnapshotSourceProjects(view.Sources), []any{source.ViewID, panoramaSnapshotSourcePairs(view.Sources)}, publication, nil
	case metricBoardSourceProjectView:
		owner, err := queryviews.FindProjectViewMetricOwnerTx(ctx, tx, caller.viewsCaller(), source.ProjectID, source.ViewID)
		if err != nil {
			return nil, nil, nil, err
		}
		return []string{source.ProjectID}, []string{source.ProjectID, source.ViewID, owner.View.TypeID}, owner.View.Revision, nil
	default:
		return []string{source.ProjectID}, source.ProjectID, 0, nil
	}
}

func detailSnapshotChart(ctx context.Context, tx *sql.Tx, caller queryCaller, ref metricsquery.MetricChartRef) (metricSnapshotChart, error) {
	detail, err := loadRecordDetailMetricContext(ctx, tx, caller, ref.ProjectID, ref.RecordID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	definition, err := detail.findChart(ref.ChartID)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	chart := storedMetricChart{MetricChart: metricsquery.MetricChart{
		ID:         ref.ChartID,
		Name:       definition.Name,
		Revision:   detail.definitionRevision,
		Owner:      metricsquery.MetricChartOwner{Kind: metricChartDetailOwner, ID: detail.kind.ID, ProjectID: ref.ProjectID},
		Query:      &definition.Query,
		Display:    &definition.Display,
		UpdateMode: definition.UpdateMode,
	}}
	plan, _, prepareErr := detail.prepareChart(ctx, definition)
	scope := metricSnapshotScope{Ref: ref, ProjectID: ref.ProjectID, SpaceID: detail.project.SpaceID, AnchorTypeID: detail.kind.ID}
	return newMetricSnapshotChart(scope, chart, plan, []string{ref.ProjectID}, definition.Source, nil, prepareErr)
}

func newMetricSnapshotChart(
	scope metricSnapshotScope,
	chart storedMetricChart,
	plan metricPlan,
	projectIDs []string,
	sources any,
	criteria any,
	prepareErr error,
) (metricSnapshotChart, error) {
	result := metricSnapshotChart{scope: scope, chart: chart, plan: plan}
	if prepareErr == nil {
		_, displayErr := normalizeMetricChartDisplay(*chart.Display, plan.input)
		prepareErr = panoramaMetricChartQueryError(displayErr)
	}
	if prepareErr != nil {
		if domain, ok := errs.As(prepareErr); ok && (domain.Code == "metric_chart_unavailable" || domain.Code == "application_operation_forbidden") {
			result.sourceError = prepareErr
			return result, nil
		}
		return metricSnapshotChart{}, prepareErr
	}
	source, err := json.Marshal([]any{scope.Ref.Kind, sources})
	if err != nil {
		return metricSnapshotChart{}, err
	}
	queryParts := []any{scope.Ref.Kind, sources, criteria, *chart.Query, plan.input.Bindings, *chart.Display}
	if plan.timeZone != "" {
		queryParts = append(queryParts, plan.timeZone)
	}
	query, err := json.Marshal(queryParts)
	if err != nil {
		return metricSnapshotChart{}, err
	}
	result.sourceScope, result.queryScope = recordQueryChecksum(source), recordQueryChecksum(query)
	projects := slices.Clone(projectIDs)
	slices.Sort(projects)
	result.plan.snapshotProjectIDs = sliceOrEmpty(slices.Compact(projects))
	return result, nil
}

func panoramaPublicationPlanComplete(published []PanoramaViewSource, resolved []querypanorama.MetricSource) bool {
	visible := make(map[[2]string]bool, len(resolved))
	for _, s := range resolved {
		visible[[2]string{s.ProjectID(), s.TypeID()}] = true
	}
	for _, s := range published {
		if !visible[[2]string{s.ProjectID, s.TypeID}] {
			return false
		}
	}
	return true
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

func queryLatestMetricSnapshot(ctx context.Context, tx *sql.Tx, caller queryCaller, ref metricsquery.MetricChartRef) (metricsquery.MetricChartSnapshot, error) {
	chart, err := resolveMetricSnapshotChart(ctx, tx, caller, ref)
	if err != nil {
		return metricsquery.MetricChartSnapshot{}, err
	}
	return readLatestMetricSnapshot(ctx, tx, caller.tenantID(), chart)
}

func readLatestMetricSnapshot(ctx context.Context, tx *sql.Tx, tenantID string, chart metricSnapshotChart) (metricsquery.MetricChartSnapshot, error) {
	if chart.sourceError != nil {
		return metricsquery.MetricChartSnapshot{}, chart.sourceError
	}
	snapshot, err := latestMetricSnapshot(ctx, tx, tenantID, chart.scope)
	if errors.Is(err, sql.ErrNoRows) {
		return metricsquery.MetricChartSnapshot{}, metricChartSnapshotMissing()
	}
	if err != nil {
		return metricsquery.MetricChartSnapshot{}, err
	}
	if snapshot.QueryScope != chart.queryScope {
		return metricsquery.MetricChartSnapshot{}, metricChartSnapshotMissing()
	}
	available, err := chart.verifyPublicSnapshot(ctx, tx, tenantID, snapshot)
	if err != nil {
		return metricsquery.MetricChartSnapshot{}, err
	}
	if !available {
		return metricsquery.MetricChartSnapshot{}, errs.Conflict("metric_chart_snapshot_unavailable", "快照中的公开数据范围已变更，请重新刷新")
	}
	return metricSnapshotProjection(snapshot, true, true), nil
}

func snapshotMetricResult[V metricsquery.MetricViewRevision](snapshot metricsquery.MetricChartSnapshot, viewRevision V, chartRevision int64) metricsquery.MetricResult[V] {
	return metricsquery.MetricResult[V]{
		ViewRevision:       viewRevision,
		ChartRevision:      chartRevision,
		Buckets:            snapshot.Result.Buckets,
		Pivot:              snapshot.Result.Pivot,
		Snapshot:           &snapshot.MetricChartSnapshotSummary,
		PermissionFiltered: true,
	}
}

func (chart metricSnapshotChart) verifyPublicSnapshot(ctx context.Context, tx *sql.Tx, tenantID string, snapshot storedMetricSnapshot) (bool, error) {
	if chart.sourceError != nil || chart.sourceScope != snapshot.SourceScope {
		return false, nil
	}
	proof := snapshot.Proof
	if proof.ProjectIDs == nil || proof.Keys == nil || proof.Fields == nil || proof.Records == nil || proof.Nodes == nil ||
		!slices.Equal(chart.plan.snapshotProjectIDs, proof.ProjectIDs) {
		return false, nil
	}
	if viewID := metricSnapshotFixedViewID(chart.plan); viewID != "" {
		current, err := validateMetricSnapshotFixedMembers(ctx, tx, tenantID, viewID, proof.FixedMembers)
		if !current || err != nil {
			return false, err
		}
	}
	return validateMetricSnapshotPublicProof(ctx, tx, tenantID, proof)
}

func metricSnapshotFixedViewID(plan metricPlan) string {
	if len(plan.sources) == 0 {
		return ""
	}
	return plan.sources[0].FixedViewID()
}

func validateMetricSnapshotFixedMembers(ctx context.Context, tx *sql.Tx, tenantID, viewID string, members []PanoramaViewRecordRef) (bool, error) {
	if members == nil || len(members) > maxMetricSnapshotRecords {
		return false, nil
	}
	if len(members) == 0 {
		return true, nil
	}
	projectIDs, recordIDs := make([]string, 0, len(members)), make([]string, 0, len(members))
	for _, member := range members {
		projectIDs, recordIDs = append(projectIDs, member.ProjectID), append(recordIDs, member.RecordID)
	}
	var complete bool
	err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS (
		SELECT 1 FROM unnest($3::text[], $4::uuid[]) picked(project_id, record_id)
		WHERE NOT EXISTS (
			SELECT 1 FROM panorama_view_records member
			WHERE (member.tenant_id,member.view_id,member.project_id,member.record_id)=($1,$2,picked.project_id,picked.record_id)
		))`, tenantID, viewID, projectIDs, recordIDs).Scan(&complete)
	return complete, err
}

func validateMetricSnapshotPublicProof(ctx context.Context, tx *sql.Tx, tenantID string, proof metricSnapshotProof) (bool, error) {
	if len(proof.Records) > maxMetricSnapshotRecords || len(proof.Nodes) > maxPanoramaMetricObjects+1 {
		return false, nil
	}
	if len(proof.Fields) != 0 {
		allowed, err := validateMetricSnapshotFields(ctx, tx, tenantID, proof.Fields)
		if !allowed || err != nil {
			return false, err
		}
	}
	if len(proof.Relations) != 0 {
		allowed, err := validateMetricSnapshotRelations(ctx, tx, tenantID, proof.Relations)
		if !allowed || err != nil {
			return false, err
		}
	}
	if len(proof.Records) != 0 || len(proof.Keys) != 0 {
		allowed, err := validateMetricSnapshotRecords(ctx, tx, tenantID, proof.Records, proof.Keys)
		if !allowed || err != nil {
			return false, err
		}
	}
	if len(proof.Nodes) != 0 {
		return validateMetricSnapshotNodes(ctx, tx, tenantID, proof.Nodes)
	}
	return true, nil
}

func validateMetricSnapshotRelations(ctx context.Context, tx *sql.Tx, tenantID string, relations []metricSnapshotRelation) (bool, error) {
	projects := make([]string, len(relations))
	ids := make([]string, len(relations))
	sources := make([]string, len(relations))
	targets := make([]string, len(relations))
	selectors := make([]string, len(relations))
	for i, relation := range relations {
		projects[i], ids[i] = relation.ProjectID, relation.RelationID
		sources[i], targets[i], selectors[i] = relation.SourceTypeID, relation.TargetTypeID, relation.SelectorFieldID
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT count(*)=cardinality($3::text[])
		FROM unnest($2::text[],$3::text[],$4::text[],$5::text[],$6::text[]) picked(project_id,id,source_type_id,target_type_id,selector_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=($1,picked.project_id)
		JOIN relation_defs relation ON (relation.tenant_id,relation.project_id,relation.id)=(p.tenant_id,p.id,picked.id)
		WHERE (relation.source_type_id,relation.target_type_id,COALESCE(relation.target_field_id,''))=
			(picked.source_type_id,picked.target_type_id,picked.selector_id)`, tenantID, projects, ids, sources, targets, selectors).Scan(&allowed)
	return allowed, err
}

func validateMetricSnapshotFields(ctx context.Context, tx *sql.Tx, tenantID string, fields []metricSnapshotField) (bool, error) {
	if len(fields) == 0 {
		return true, nil
	}
	projects := make([]string, len(fields))
	types := make([]string, len(fields))
	ids := make([]string, len(fields))
	for i, field := range fields {
		projects[i], types[i], ids[i] = field.ProjectID, field.TypeID, field.FieldID
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT count(*)=cardinality($4::text[])
		FROM unnest($2::text[],$3::text[],$4::text[]) picked(project_id,type_id,field_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=($1,picked.project_id)
		JOIN field_defs f ON (f.tenant_id,f.project_id,f.type_id,f.id)=(p.tenant_id,p.id,picked.type_id,picked.field_id)
		WHERE project_public_field_allows(f.read_role_ids, f.read_group_ids)`, tenantID, projects, types, ids).Scan(&allowed)
	return allowed, err
}

func validateMetricSnapshotRecords(ctx context.Context, tx *sql.Tx, tenantID string, records []metricSnapshotRecord, keys []metricSnapshotKey) (bool, error) {
	rawKeys, err := json.Marshal(sliceOrEmpty(keys))
	if err != nil {
		return false, err
	}
	projects := make([]string, len(records))
	types := make([]string, len(records))
	ids := make([]string, len(records))
	for i, record := range records {
		projects[i], types[i], ids[i] = record.ProjectID, record.TypeID, record.RecordID
	}
	var allowed bool
	err = tx.QueryRowContext(ctx, `SELECT count(*)=cardinality($4::uuid[]) AND NOT EXISTS (
			SELECT 1 FROM jsonb_to_recordset($5::jsonb) k("projectId" text,"typeId" text,"fieldId" text,value text,
				"recordId" uuid,"flowRevision" bigint,"flowKey" text)
			WHERE NOT CASE
				WHEN k."recordId" IS NOT NULL THEN EXISTS (
					SELECT 1 FROM records item WHERE (item.tenant_id,item.project_id,item.id,item.flow_config_revision,item.flow_key)
						= ($1,k."projectId",k."recordId",k."flowRevision",k."flowKey"))
				WHEN k."fieldId" IS NOT NULL THEN EXISTS (
					SELECT 1 FROM field_options opt WHERE (opt.tenant_id,opt.project_id,opt.type_id,opt.field_id,opt.label)
						= ($1,k."projectId",k."typeId",k."fieldId",k.value))
				ELSE EXISTS (
					SELECT 1 FROM (`+sqlMetricMembers+`) pm
					WHERE (pm.tenant_id,pm.project_id,pm.member_id)=($1,k."projectId",k.value))
			END)
		FROM unnest($2::text[],$3::text[],$4::uuid[]) picked(project_id,type_id,record_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=($1,picked.project_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.type_id,r.id)=(p.tenant_id,p.id,picked.type_id,picked.record_id)
		WHERE `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.NotDeleted), tenantID, projects, types, ids, string(rawKeys)).Scan(&allowed)
	return allowed, err
}

func validateMetricSnapshotNodes(ctx context.Context, tx *sql.Tx, tenantID string, nodes []metricSnapshotNode) (bool, error) {
	projects := make([]string, len(nodes))
	records := make([]string, len(nodes))
	flows := make([]string, len(nodes))
	revisions := make([]int64, len(nodes))
	epochs := make([]int64, len(nodes))
	ids := make([]string, len(nodes))
	for i, node := range nodes {
		projects[i], records[i], flows[i], revisions[i], epochs[i], ids[i] = node.ProjectID, node.RecordID, node.FlowKey, node.FlowRevision, node.WorkflowEpoch, node.NodeID
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT count(*)=cardinality($7::text[])
		FROM unnest($2::text[],$3::uuid[],$4::text[],$5::bigint[],$6::bigint[],$7::text[])
			picked(project_id,record_id,flow_key,flow_revision,workflow_epoch,node_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=($1,picked.project_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id,r.flow_key,r.flow_config_revision)=
			(p.tenant_id,p.id,picked.record_id,picked.flow_key,picked.flow_revision)
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)=
			(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE picked.workflow_epoch=`+recordWorkflowEpochSQL+`
		AND `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.NotDeleted)+` AND EXISTS (
			SELECT 1 FROM jsonb_array_elements(flow.snapshot#>'{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=picked.node_id AND COALESCE(item->'restricted','false'::jsonb)='false'::jsonb)`,
		tenantID, projects, records, flows, revisions, epochs, ids).Scan(&allowed)
	return allowed, err
}

func metricSnapshotProjection(snapshot storedMetricSnapshot, available, includeResult bool) metricsquery.MetricChartSnapshot {
	result := metricsquery.MetricChartSnapshot{
		MetricChartSnapshotSummary: snapshot.MetricChartSnapshotSummary,
		Chart:                      snapshot.Scope.Ref,
		Available:                  available,
	}
	if available && includeResult {
		result.Result = snapshot.Result
	}
	return result
}
