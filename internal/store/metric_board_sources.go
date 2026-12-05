package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

const (
	metricBoardSourceProject      = "project"
	metricBoardSourceCrossProject = "cross_project"
	metricBoardSourceProjectView  = "project_view"
	metricBoardSourcePanoramaView = "panorama_view"
)

type MetricBoardTypeFilter struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
}

type MetricBoardFilters struct {
	CreatedFrom       *time.Time              `json:"createdFrom,omitempty"`
	CreatedBefore     *time.Time              `json:"createdBefore,omitempty"`
	AssigneeMemberIDs []string                `json:"assigneeMemberIds,omitempty"`
	WorkItemTypes     []MetricBoardTypeFilter `json:"workItemTypes,omitempty"`
}

type MetricBoardChartSource struct {
	Kind      string               `json:"kind"`
	ProjectID string               `json:"projectId,omitempty"`
	ViewID    string               `json:"viewId,omitempty"`
	Sources   []PanoramaViewSource `json:"sources,omitempty"`
	Columns   []PanoramaViewColumn `json:"columns,omitempty"`
}

func normalizeMetricBoardFilters(input MetricBoardFilters) (MetricBoardFilters, error) {
	if len(input.AssigneeMemberIDs) > MaxPanoramaSources || len(input.WorkItemTypes) > MaxPanoramaSources {
		return MetricBoardFilters{}, invalid("invalid_metric_board_filters", "看板筛选最多选择 200 个成员及 200 个工作项类型")
	}
	if input.CreatedFrom != nil {
		value := input.CreatedFrom.UTC()
		input.CreatedFrom = &value
	}
	if input.CreatedBefore != nil {
		value := input.CreatedBefore.UTC()
		input.CreatedBefore = &value
	}
	if input.CreatedFrom != nil && input.CreatedBefore != nil && !input.CreatedFrom.Before(*input.CreatedBefore) {
		return MetricBoardFilters{}, invalid("invalid_metric_board_filters", "创建时间的起点须早于截止时间")
	}
	input.AssigneeMemberIDs = slices.Clone(input.AssigneeMemberIDs)
	slices.Sort(input.AssigneeMemberIDs)
	for i, id := range input.AssigneeMemberIDs {
		if !configIdentifier.MatchString(id) || i > 0 && id == input.AssigneeMemberIDs[i-1] {
			return MetricBoardFilters{}, invalid("invalid_metric_board_filters", "看板成员筛选须使用有效且唯一的成员标识")
		}
	}
	input.WorkItemTypes = slices.Clone(input.WorkItemTypes)
	slices.SortFunc(input.WorkItemTypes, func(a, b MetricBoardTypeFilter) int {
		if project := cmp.Compare(a.ProjectID, b.ProjectID); project != 0 {
			return project
		}
		return cmp.Compare(a.TypeID, b.TypeID)
	})
	for i, kind := range input.WorkItemTypes {
		if !configIdentifier.MatchString(kind.ProjectID) || !configIdentifier.MatchString(kind.TypeID) ||
			i > 0 && kind == input.WorkItemTypes[i-1] {
			return MetricBoardFilters{}, invalid("invalid_metric_board_filters", "工作项类型筛选须指定有效且唯一的项目和类型组合")
		}
	}
	return input, nil
}

func normalizeMetricBoardChartSource(input MetricBoardChartSource) (MetricBoardChartSource, error) {
	switch input.Kind {
	case metricBoardSourceProject:
		if configIdentifier.MatchString(input.ProjectID) && input.ViewID == "" && len(input.Sources) == 0 && len(input.Columns) == 0 {
			return MetricBoardChartSource{Kind: input.Kind, ProjectID: input.ProjectID}, nil
		}
	case metricBoardSourceProjectView:
		if configIdentifier.MatchString(input.ProjectID) && configIdentifier.MatchString(input.ViewID) && len(input.Sources) == 0 && len(input.Columns) == 0 {
			return MetricBoardChartSource{Kind: input.Kind, ProjectID: input.ProjectID, ViewID: input.ViewID}, nil
		}
	case metricBoardSourcePanoramaView:
		if input.ProjectID == "" && configIdentifier.MatchString(input.ViewID) && len(input.Sources) == 0 && len(input.Columns) == 0 {
			return MetricBoardChartSource{Kind: input.Kind, ViewID: input.ViewID}, nil
		}
	case metricBoardSourceCrossProject:
		if input.ProjectID != "" || input.ViewID != "" {
			break
		}
		sources, columns, err := normalizePanoramaSourceMappings(input.Sources, input.Columns)
		if err != nil {
			return MetricBoardChartSource{}, invalid("invalid_metric_board_chart_source", "跨项目来源需要有效且唯一的项目、类型和字段映射")
		}
		return MetricBoardChartSource{Kind: input.Kind, Sources: sources, Columns: columns}, nil
	}
	return MetricBoardChartSource{}, invalid("invalid_metric_board_chart_source", "请选择有效的项目、跨项目来源或已有视图")
}

func (filters MetricBoardFilters) addRecordCriteria(source PanoramaViewSource, query *recordQueryStatement) {
	if len(filters.WorkItemTypes) != 0 && !slices.Contains(filters.WorkItemTypes, MetricBoardTypeFilter{ProjectID: source.ProjectID, TypeID: source.TypeID}) {
		query.predicates = append(query.predicates, "false")
	}
	if filters.CreatedFrom != nil {
		query.predicates = append(query.predicates, "r.created_at >= "+query.bind(*filters.CreatedFrom))
	}
	if filters.CreatedBefore != nil {
		query.predicates = append(query.predicates, "r.created_at < "+query.bind(*filters.CreatedBefore))
	}
	if len(filters.AssigneeMemberIDs) != 0 {
		query.predicates = append(query.predicates, `EXISTS (SELECT 1 FROM record_assignees board_assignee
			WHERE (board_assignee.tenant_id,board_assignee.project_id,board_assignee.record_id)=(r.tenant_id,r.project_id,r.id)
			AND board_assignee.member_id=ANY(`+query.bind(filters.AssigneeMemberIDs)+`::text[]))`)
	}
}

type metricBoardResolvedSource struct {
	projectViewCriteriaAudience string
	spaceID                     string
	projectViewRevision         ProjectViewReadRevision
	panoramaState               PanoramaReadRevision
	sources                     []panoramaQuerySource
	kinds                       map[string]string
	permissionFiltered          bool
}

type metricBoardDrilldownScope struct {
	SpaceID, ProjectID string
	Filters            MetricBoardFilters
}

func prepareMetricBoardChartPlan(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, board MetricBoard,
	source MetricBoardChartSource, publication *panoramaMetricSourcePublication, published bool, input PanoramaMetricQueryInput, execute bool,
) (panoramaMetricPlan, error) {
	plan, err := newPanoramaMetricPlan(input)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	plan.holidays = holidays
	resolved, err := resolveMetricBoardSource(ctx, tx, actor, board, source, publication, published, plan.input)
	if err != nil {
		return panoramaMetricPlan{}, metricBoardSourceError(err)
	}
	if actor.IsApplication() && panoramaMetricUsesMemberSchedule(plan.input.Object) {
		return panoramaMetricPlan{}, applicationOperationForbidden()
	}
	if err := plan.resolveSources(ctx, tx, actor, resolved.spaceID, resolved.sources, resolved.kinds); err != nil {
		return panoramaMetricPlan{}, metricBoardChartQueryError(err)
	}
	if err := validateMetricPlanApplicationAccess(plan, actor); err != nil {
		return panoramaMetricPlan{}, err
	}
	filters, err := normalizeMetricBoardFilters(board.Filters)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	plan.projectViewCriteriaAudience = resolved.projectViewCriteriaAudience
	plan.boardScope = &metricBoardDrilldownScope{SpaceID: board.SpaceID, ProjectID: board.ProjectID, Filters: filters}
	plan.permissionFiltered = resolved.permissionFiltered || actor.IsApplication()
	state := []any{source.Kind, source.ProjectID, source.ViewID, resolved.projectViewRevision, resolved.panoramaState}
	plan.boardPanoramaSource = resolved.panoramaState != ""
	for i := range plan.sources {
		item := &plan.sources[i]
		plan.permissionFiltered = plan.permissionFiltered || !item.access.admin
		item.boardFilters = &filters
		if item.projectViewCriteria == nil {
			continue
		}
		criteriaState, err := plan.prepareProjectViewSourceCriteria(ctx, item, execute)
		if err != nil {
			return panoramaMetricPlan{}, metricBoardChartQueryError(err)
		}
		state = append(state, criteriaState)
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	plan.sourceState = recordQueryChecksum(encoded)
	return plan, nil
}

func resolveMetricBoardSource(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard,
	source MetricBoardChartSource, publication *panoramaMetricSourcePublication, published bool, input PanoramaMetricQueryInput,
) (metricBoardResolvedSource, error) {
	switch source.Kind {
	case metricBoardSourceProject, metricBoardSourceProjectView:
		return resolveMetricBoardProjectSource(ctx, tx, actor, board, source, input)
	case metricBoardSourceCrossProject:
		return resolveMetricBoardCrossProjectSource(ctx, tx, actor, board, source, input)
	case metricBoardSourcePanoramaView:
		return resolveMetricBoardPanoramaSource(ctx, tx, actor, board, source.ViewID, publication, published, input)
	default:
		return metricBoardResolvedSource{}, metricBoardSourceUnavailable()
	}
}

func resolveMetricBoardProjectSource(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard,
	source MetricBoardChartSource, input PanoramaMetricQueryInput,
) (metricBoardResolvedSource, error) {
	var view SavedView
	if source.Kind == metricBoardSourceProjectView {
		var err error
		view, err = findProjectViewMetricOwner(ctx, tx, actor, source.ProjectID, source.ViewID, false)
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
		if err := requireProjectViewMetricSource(view); err != nil {
			return metricBoardResolvedSource{}, err
		}
	}
	revision, admin, err := projectRecordReadAccess(ctx, tx, actor, source.ProjectID)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	access := newRecordAccess(tx, actor, source.ProjectID)
	access.admin = admin
	project, spaceName, editor, err := projectViewMetricProject(ctx, access)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	if board.ProjectID == "" && project.SpaceID != board.SpaceID {
		return metricBoardResolvedSource{}, metricBoardSourceUnavailable()
	}
	access.projectEditor = editor
	sources, kinds, err := loadProjectViewMetricSources(ctx, access, project, spaceName, view.TypeID, revision, input)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	viewRevision, err := projectViewReadRevision(ctx, access, view)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	if view.ID != "" {
		view.FormulaSort = nil
		for i := range sources {
			sources[i].projectViewCriteria = &projectViewMetricCriteria{view: view}
		}
	}
	return metricBoardResolvedSource{spaceID: project.SpaceID, projectViewRevision: viewRevision, sources: sources, kinds: kinds,
		projectViewCriteriaAudience: view.CriteriaAudience, permissionFiltered: !admin}, nil
}

func resolveMetricBoardCrossProjectSource(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard,
	source MetricBoardChartSource, input PanoramaMetricQueryInput,
) (metricBoardResolvedSource, error) {
	catalog, err := loadPanoramaSourceCatalogForPrincipal(ctx, tx, actor, source.Sources, true)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	if err := requireMetricBoardConfiguredSources(board, len(source.Sources), catalog); err != nil {
		return metricBoardResolvedSource{}, err
	}
	kinds, err := metricBoardCrossProjectKinds(ctx, source.Columns, catalog)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	view := PanoramaView{PanoramaViewInput: PanoramaViewInput{Sources: source.Sources, Columns: source.Columns}, columnKinds: kinds}
	sources := panoramaQuerySourcesFromCatalog(view, catalog, true)
	if input.Object != "" {
		kinds = panoramaMetricKinds(view, sources, input)
	}
	return metricBoardResolvedSource{spaceID: board.SpaceID, sources: sources, kinds: kinds}, nil
}

func requireMetricBoardConfiguredSources(board MetricBoard, expected int, catalog []panoramaSourceCatalogEntry) error {
	if len(catalog) != expected || board.ProjectID == "" && slices.ContainsFunc(catalog, func(entry panoramaSourceCatalogEntry) bool {
		return entry.project.SpaceID != board.SpaceID
	}) {
		return metricBoardSourceUnavailable()
	}
	return nil
}

func metricBoardCrossProjectKinds(ctx context.Context, columns []PanoramaViewColumn,
	catalog []panoramaSourceCatalogEntry,
) (map[string]string, error) {
	bySource := make(map[[2]string]panoramaSourceCatalogEntry, len(catalog))
	for _, entry := range catalog {
		bySource[[2]string{entry.source.ProjectID, entry.source.TypeID}] = entry
	}
	kinds := make(map[string]string, len(columns))
	for _, column := range columns {
		for _, mapping := range column.Mappings {
			entry := bySource[[2]string{mapping.ProjectID, mapping.TypeID}]
			index := slices.IndexFunc(entry.kind.Fields, func(field Field) bool { return field.ID == mapping.FieldID })
			if index < 0 {
				return nil, metricBoardSourceUnavailable()
			}
			field := entry.kind.Fields[index]
			allowed, err := entry.access.allowsField(ctx, Record{}, fieldDefinitionAccess(field).read, false)
			if err != nil {
				return nil, err
			}
			kind := panoramaFieldKind(field)
			switch kind {
			case "text", "number", "percentage", "date", "boolean", "select":
			default:
				return nil, metricBoardSourceUnavailable()
			}
			if previous := kinds[column.ID]; !allowed || previous != "" && previous != kind {
				return nil, metricBoardSourceUnavailable()
			}
			kinds[column.ID] = kind
		}
	}
	return kinds, nil
}

func resolveMetricBoardPanoramaSource(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard, viewID string,
	publication *panoramaMetricSourcePublication, published bool, input PanoramaMetricQueryInput,
) (metricBoardResolvedSource, error) {
	view, err := findPanoramaMetricReadView(ctx, tx, actor, viewID)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	if published {
		view, err = publication.apply(ctx, tx, actor, view)
		if err != nil {
			return metricBoardResolvedSource{}, err
		}
	}
	catalog, err := loadPanoramaSourceCatalogForPrincipal(ctx, tx, actor, view.Sources, true)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	if board.ProjectID == "" {
		catalog = slices.DeleteFunc(catalog, func(entry panoramaSourceCatalogEntry) bool {
			return entry.project.SpaceID != board.SpaceID
		})
	}
	if published && !panoramaPublicationSourcesComplete(view.Sources, catalog) {
		return metricBoardResolvedSource{}, metricBoardSourceUnavailable()
	}
	sources := panoramaQuerySourcesFromCatalog(view, catalog, true)
	stamps, projectedSources, operationKinds, err := panoramaRecordReadProjection(ctx, tx, actor, view, sources)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	var effective PanoramaViewOperations
	if view.DefaultOperations != nil && view.DefaultOperations.Filter != nil {
		wanted := PanoramaViewOperations{Filter: view.DefaultOperations.Filter}
		if validPanoramaDefaultOperations(wanted, operationKinds) {
			effective = wanted
			filter := wanted.Filter
			ids := collectRecordFilterFields(*filter, nil)
			columns, err := panoramaOperationColumns(ids, operationKinds)
			if err != nil {
				return metricBoardResolvedSource{}, err
			}
			criteria := panoramaMetricViewFilter{filter: filter, ids: ids, columns: columns}
			for i := range projectedSources {
				projectedSources[i].mappedViewFilter = &criteria
			}
		} else if published {
			return metricBoardResolvedSource{}, metricBoardSourceUnavailable()
		}
	}
	members, err := panoramaVisibleFixedMembers(ctx, tx, projectedSources)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	scopeJSON, err := json.Marshal([]string{"metric_board_panorama_source_v1", actor.TenantID, actor.MemberID,
		actor.AppID, actor.InstallationID, board.ID, view.ID})
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	revision, err := panoramaRecordReadRevision(recordQueryChecksum(scopeJSON), view, stamps, effective, operationKinds, members)
	if err != nil {
		return metricBoardResolvedSource{}, err
	}
	kinds := operationKinds
	if input.Object != "" {
		kinds = panoramaMetricKinds(view, projectedSources, input)
	}
	return metricBoardResolvedSource{spaceID: view.SpaceID, sources: projectedSources, kinds: kinds, panoramaState: revision}, nil
}

func metricBoardSourceUnavailable() error {
	return conflict("metric_chart_unavailable", "图表的数据源不存在、不可访问或超出看板范围")
}

func metricBoardSourceError(err error) error {
	var domain *Error
	if errors.As(err, &domain) {
		switch domain.Code {
		case "project_not_found", "project_unpublished", "view_not_found", "panorama_view_not_found",
			"application_operation_forbidden", "insufficient_scope":
			return metricBoardSourceUnavailable()
		}
	}
	return err
}

func metricBoardChartQueryError(err error) error {
	err = projectViewMetricChartQueryError(err)
	var domain *Error
	if errors.As(err, &domain) && domain.Code == "metric_chart_unavailable" {
		return conflict("metric_chart_unavailable", "图表的部分查询配置已不可用")
	}
	return err
}

func lockMetricBoardChartSourceProjects(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard, source MetricBoardChartSource) (*panoramaMetricSourcePublication, error) {
	projects := make([]string, 0, len(source.Sources)+2)
	var panoramaRevision int64
	if board.ProjectID != "" {
		projects = append(projects, board.ProjectID)
	}
	if source.ProjectID != "" {
		projects = append(projects, source.ProjectID)
	}
	if source.Kind == metricBoardSourcePanoramaView {
		view, err := findPanoramaView(ctx, tx, actor, source.ViewID)
		if err != nil {
			return nil, metricBoardSourceError(err)
		}
		source.Sources = view.Sources
		panoramaRevision = view.rowRevision
	}
	for _, item := range source.Sources {
		projects = append(projects, item.ProjectID)
	}
	slices.Sort(projects)
	for _, projectID := range slices.Compact(projects) {
		project, _, _, err := projectRoleAccess(ctx, tx, actor, projectID, true)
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
	// Panorama updates lock their previous and next project sets. Rechecking
	// the revision after our locks ensures the source project set is stable.
	view, err := findPanoramaView(ctx, tx, actor, source.ViewID)
	if err != nil {
		return nil, metricBoardSourceError(err)
	}
	if view.rowRevision != panoramaRevision {
		return nil, conflict("stale_view_revision", "全景视图已更改，请刷新后重试")
	}
	return capturePanoramaMetricPublication(ctx, tx, actor, view)
}
