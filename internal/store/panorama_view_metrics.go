package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

const (
	maxPanoramaMetricMeasures                    = 8
	maxPanoramaMetricDimensions                  = 4
	maxPanoramaMetricBuckets                     = 200
	maxPanoramaMetricScalarBytes                 = 4096
	maxPanoramaMetricTeams                       = 20
	panoramaMetricObjectNode                     = "node"
	panoramaMetricObjectSubtask                  = "subtask"
	panoramaMetricObjectNodePersonalPlan         = "node_personal_plan"
	panoramaMetricObjectNodePersonalWorkload     = "node_personal_workload"
	panoramaMetricObjectNodeTeamWorkload         = "node_team_workload"
	panoramaMetricObjectWorkItemPersonalWorkload = "work_item_personal_workload"
	panoramaMetricObjectWorkItemTeamWorkload     = "work_item_team_workload"
	panoramaMetricObjectNodeContributor          = "node_contributor"
	panoramaMetricObjectSubtaskContributor       = "subtask_contributor"
	panoramaMetricActualMinutes                  = "actualMinutes"
	panoramaMetricMemberID                       = "memberId"
	panoramaMetricEntryCount                     = "entryCount"
)

type PanoramaMetricQueryInput struct {
	Object                string                    `json:"object,omitempty"`
	DateRange             *PanoramaMetricDateRange  `json:"dateRange,omitempty"`
	ActualDateRange       *PanoramaMetricDateRange  `json:"actualDateRange,omitempty"`
	IncludeDirectSubtasks bool                      `json:"includeDirectSubtasks,omitempty"`
	TeamIDs               []string                  `json:"teamIds,omitempty"`
	Search                string                    `json:"search,omitempty"`
	Filter                *RecordQueryFilter        `json:"filter,omitempty"`
	Dimension             *PanoramaMetricDimension  `json:"dimension,omitempty"`
	Dimensions            []PanoramaMetricDimension `json:"dimensions,omitempty"`
	Measures              []PanoramaMetricMeasure   `json:"measures"`
}

type PanoramaMetricDimension struct {
	Kind     string `json:"kind"`
	ColumnID string `json:"columnId,omitempty"`
}

type PanoramaMetricMeasure struct {
	ID        string                 `json:"id"`
	Operation string                 `json:"operation"`
	ColumnID  string                 `json:"columnId,omitempty"`
	Filter    *RecordQueryFilter     `json:"filter,omitempty"`
	Formula   *PanoramaMetricFormula `json:"formula,omitempty"`
}

type metricViewRevision interface {
	int64 | PanoramaReadRevision | ProjectViewReadRevision
}

type PanoramaMetricResult = metricResult[PanoramaReadRevision]
type ProjectViewMetricResult = metricResult[ProjectViewReadRevision]

type metricResult[V metricViewRevision] struct {
	Snapshot           *MetricChartSnapshotSummary `json:"snapshot,omitempty"`
	ViewRevision       V                           `json:"viewRevision"`
	ChartRevision      int64                       `json:"chartRevision,omitempty"`
	Buckets            []PanoramaMetricBucket      `json:"buckets"`
	Pivot              *MetricChartPivotResult     `json:"pivot,omitempty"`
	PermissionFiltered bool                        `json:"permissionFiltered,omitempty"`
}

type PanoramaMetricBucket struct {
	Key      *string            `json:"key"`
	Keys     []*string          `json:"keys,omitempty"`
	RowCount int64              `json:"rowCount"`
	Values   map[string]*string `json:"values"`
}

func (s *Store) QueryPanoramaMetrics(ctx context.Context, actor Principal, viewID string, input PanoramaMetricQueryInput) (PanoramaMetricResult, error) {
	if actor.IsApplication() {
		return PanoramaMetricResult{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) {
		return PanoramaMetricResult{}, invalid("invalid_panorama_view", "请提供有效的全景视图标识")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	defer tx.Rollback()
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	result, err := queryPanoramaMetrics(ctx, tx, s.regionalHolidays, actor, view, "", 0, input)
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	return result, tx.Commit()
}

func normalizePanoramaMetricQuery(input PanoramaMetricQueryInput) (PanoramaMetricQueryInput, error) {
	input, err := normalizePanoramaMetricQueryShape(input)
	if err != nil {
		return PanoramaMetricQueryInput{}, err
	}
	if _, err := orderPanoramaMetricFormulas(input.Measures); err != nil {
		return PanoramaMetricQueryInput{}, err
	}
	return input, nil
}

func normalizePanoramaMetricQueryShape(input PanoramaMetricQueryInput) (PanoramaMetricQueryInput, error) {
	switch input.Object {
	case "", "work_item":
		input.Object = ""
	case panoramaMetricObjectNode, panoramaMetricObjectSubtask, panoramaMetricObjectNodePersonalPlan, panoramaMetricObjectNodePersonalWorkload, panoramaMetricObjectNodeTeamWorkload,
		panoramaMetricObjectNodeContributor, panoramaMetricObjectSubtaskContributor,
		panoramaMetricObjectWorkItemPersonalWorkload, panoramaMetricObjectWorkItemTeamWorkload:
	default:
		return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "请选择有效的工作项、节点、子任务、个人排期、个人工作量或贡献人指标对象")
	}
	if input.IncludeDirectSubtasks && !panoramaMetricIsWorkItemWorkload(input.Object) {
		return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "仅工作项个人或团队工作量可纳入直接子任务")
	}
	if input.TeamIDs != nil {
		if !panoramaMetricIsTeamWorkload(input.Object) || len(input.TeamIDs) == 0 || !validDefinitionIDs(input.TeamIDs, maxPanoramaMetricTeams) ||
			slices.ContainsFunc(input.TeamIDs, func(id string) bool { return !validPlanningTeamID(id) }) {
			return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "团队工作量须使用 1 至 20 个不同且有效的团队标识")
		}
		input.TeamIDs = slices.Sorted(slices.Values(input.TeamIDs))
	}
	if input.DateRange != nil {
		dateRange, err := normalizePanoramaMetricDateRange(input.Object, *input.DateRange)
		if err != nil {
			return PanoramaMetricQueryInput{}, err
		}
		input.DateRange = &dateRange
	}
	query := RecordQueryInput{Search: input.Search, Filter: input.Filter}
	if err := normalizeRecordQuery(&query); err != nil {
		return PanoramaMetricQueryInput{}, err
	}
	input.Search, input.Filter = query.Search, query.Filter
	if input.Dimensions != nil && (input.Dimension != nil || len(input.Dimensions) < 1 || len(input.Dimensions) > maxPanoramaMetricDimensions) {
		return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "请使用单个分组维度，或单独选择 1 至 4 个有序分组维度")
	}
	dimensions := metricDimensions(input)
	seenDimensions := make(map[PanoramaMetricDimension]bool, len(dimensions))
	for _, dimension := range dimensions {
		isProject := dimension.Kind == "project" && dimension.ColumnID == ""
		isMappedColumn := dimension.Kind == "column" && configIdentifier.MatchString(dimension.ColumnID)
		if !isProject && !isMappedColumn {
			return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "分组维度须选择项目或有效的聚合列")
		}
		if seenDimensions[dimension] {
			return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "分组维度不能重复")
		}
		seenDimensions[dimension] = true
	}
	if input.Dimension != nil {
		dimension := *input.Dimension
		input.Dimension = &dimension
	}
	input.Dimensions = slices.Clone(input.Dimensions)
	if len(input.Measures) < 1 || len(input.Measures) > maxPanoramaMetricMeasures {
		return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "请选择 1 至 8 个指标")
	}
	input.Measures = slices.Clone(input.Measures)
	seen := make(map[string]bool, len(input.Measures))
	for i, measure := range input.Measures {
		if !configIdentifier.MatchString(measure.ID) || seen[measure.ID] {
			return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "指标须使用不同且有效的标识")
		}
		seen[measure.ID] = true
		if measure.Operation == panoramaMetricFormulaOperation {
			formula, err := normalizePanoramaMetricFormula(measure)
			if err != nil {
				return PanoramaMetricQueryInput{}, err
			}
			input.Measures[i].Formula = formula
			continue
		}
		if measure.Formula != nil {
			return PanoramaMetricQueryInput{}, invalidPanoramaMetricFormula("只有公式指标可以提供公式")
		}
		switch measure.Operation {
		case "count":
			if measure.ColumnID != "" {
				return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "工作项计数无需指定聚合列")
			}
		case "sum", "avg", "min", "max":
			if !configIdentifier.MatchString(measure.ColumnID) {
				return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "数值指标须指定有效的聚合列")
			}
		default:
			return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "指标类型无效")
		}
		filter, err := normalizeRecordQueryFilter(measure.Filter)
		if err != nil {
			return PanoramaMetricQueryInput{}, err
		}
		input.Measures[i].Filter = filter
	}
	if input.ActualDateRange != nil {
		dateRange, err := normalizePanoramaMetricActualDateRange(input, *input.ActualDateRange)
		if err != nil {
			return PanoramaMetricQueryInput{}, err
		}
		input.ActualDateRange = &dateRange
	}
	return input, nil
}

func normalizePanoramaMetricDateRange(object string, dateRange PanoramaMetricDateRange) (PanoramaMetricDateRange, error) {
	if object != panoramaMetricObjectNode && object != panoramaMetricObjectSubtask && !panoramaMetricUsesMemberSchedule(object) {
		return PanoramaMetricDateRange{}, invalid("invalid_panorama_metric_date_range", "日期区间仅用于流程节点、子任务、节点个人排期或个人工作量的工时分摊")
	}
	if validPanoramaMetricDateSpan(dateRange) {
		return dateRange, nil
	}
	return PanoramaMetricDateRange{}, invalid("invalid_panorama_metric_date_range", "请输入有效的起止日期，区间须按先后顺序且最多包含 3660 天")
}

func normalizePanoramaMetricActualDateRange(input PanoramaMetricQueryInput, dateRange PanoramaMetricDateRange) (PanoramaMetricDateRange, error) {
	regularActualTime := (input.Object == panoramaMetricObjectNode || input.Object == panoramaMetricObjectSubtask) &&
		slices.Contains(panoramaMetricColumnIDs(input), panoramaMetricActualMinutes)
	if !regularActualTime && !panoramaMetricByContributor(input.Object) {
		return PanoramaMetricDateRange{}, invalid("invalid_panorama_metric_actual_date_range", "实际工时日期区间仅用于贡献人指标，或引用实际分钟数的节点和子任务指标")
	}
	if !validPanoramaMetricDateSpan(dateRange) {
		return PanoramaMetricDateRange{}, invalid("invalid_panorama_metric_actual_date_range", "实际工时起止日期须有效并按先后顺序填写，最多包含 3660 天")
	}
	return dateRange, nil
}

func panoramaMetricByContributor(object string) bool {
	return object == panoramaMetricObjectNodeContributor || object == panoramaMetricObjectSubtaskContributor
}

func panoramaMetricUsesMemberSchedule(object string) bool {
	return object == panoramaMetricObjectNodePersonalPlan || panoramaMetricIsNodeWorkload(object) || panoramaMetricIsWorkItemWorkload(object)
}

func panoramaMetricIsNodeWorkload(object string) bool {
	return object == panoramaMetricObjectNodePersonalWorkload || object == panoramaMetricObjectNodeTeamWorkload
}

func panoramaMetricIsWorkItemWorkload(object string) bool {
	return object == panoramaMetricObjectWorkItemPersonalWorkload || object == panoramaMetricObjectWorkItemTeamWorkload
}

func panoramaMetricIsTeamWorkload(object string) bool {
	return object == panoramaMetricObjectNodeTeamWorkload || object == panoramaMetricObjectWorkItemTeamWorkload
}

func validPanoramaMetricDateSpan(dateRange PanoramaMetricDateRange) bool {
	start, end, valid := panoramaMetricAllocationDates(dateRange.StartDate, dateRange.EndDate)
	return valid && end-start+1 <= maxPanoramaMetricAllocationDays
}

func metricDimensions(input PanoramaMetricQueryInput) []PanoramaMetricDimension {
	if input.Dimension != nil {
		return []PanoramaMetricDimension{*input.Dimension}
	}
	return input.Dimensions
}

func validateResolvedPanoramaMetricQuery(input PanoramaMetricQueryInput, kinds map[string]string) error {
	input, err := normalizePanoramaMetricQuery(input)
	if err != nil {
		return err
	}
	_, _, err = resolvePanoramaMetricColumns(input, kinds)
	return err
}

func validatePanoramaMetricQuery(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, input PanoramaMetricQueryInput) error {
	_, err := preparePanoramaMetrics(ctx, tx, nil, actor, view, input, false)
	return err
}

func panoramaMetricKinds(view PanoramaView, sources []panoramaQuerySource, input PanoramaMetricQueryInput) map[string]string {
	switch input.Object {
	case panoramaMetricObjectNode, panoramaMetricObjectSubtask:
		return map[string]string{"name": "text", "status": "text", "estimatedMinutes": "number", "allocatedMinutes": "number",
			panoramaMetricActualMinutes: "number"}
	case panoramaMetricObjectNodePersonalPlan, panoramaMetricObjectNodePersonalWorkload, panoramaMetricObjectNodeTeamWorkload,
		panoramaMetricObjectWorkItemPersonalWorkload, panoramaMetricObjectWorkItemTeamWorkload:
		return map[string]string{"name": "text", "status": "text", panoramaMetricMemberID: "text",
			"estimatedMinutes": "number", "allocatedMinutes": "number"}
	case panoramaMetricObjectNodeContributor, panoramaMetricObjectSubtaskContributor:
		return map[string]string{"name": "text", "status": "text", panoramaMetricMemberID: "text",
			panoramaMetricActualMinutes: "number", panoramaMetricEntryCount: "number"}
	default:
		return panoramaOperationKinds(view, sources)
	}
}

func panoramaMetricColumnIDs(input PanoramaMetricQueryInput) []string {
	var ids []string
	if input.Filter != nil {
		ids = collectRecordFilterFields(*input.Filter, nil)
	}
	for _, dimension := range metricDimensions(input) {
		if dimension.Kind == "column" && !slices.Contains(ids, dimension.ColumnID) {
			ids = append(ids, dimension.ColumnID)
		}
	}
	for _, measure := range input.Measures {
		if measure.Filter != nil {
			ids = collectRecordFilterFields(*measure.Filter, ids)
		}
		if measure.ColumnID != "" && !slices.Contains(ids, measure.ColumnID) {
			ids = append(ids, measure.ColumnID)
		}
	}
	return ids
}

func resolvePanoramaMetricColumns(input PanoramaMetricQueryInput, kinds map[string]string) ([]string, map[string]panoramaOperationColumn, error) {
	ids := panoramaMetricColumnIDs(input)
	for _, measure := range input.Measures {
		if measure.ColumnID == "" {
			continue
		}
		if kind := kinds[measure.ColumnID]; kind != "number" && kind != "percentage" {
			return nil, nil, invalid("invalid_panorama_view_column", "数值指标须使用当前可用于聚合的数字或百分比列")
		}
	}
	columns, err := panoramaOperationColumns(ids, kinds)
	if err != nil {
		return nil, nil, err
	}
	// Validate operands even when every source or record is filtered out.
	validateOperand := func(any) string { return "$1" }
	if _, err := panoramaMetricFilter(input.Filter, columns, validateOperand); err != nil {
		return nil, nil, err
	}
	for _, measure := range input.Measures {
		if _, err := panoramaMetricFilter(measure.Filter, columns, validateOperand); err != nil {
			return nil, nil, err
		}
	}
	return ids, columns, nil
}

func panoramaMetricFilter(filter *RecordQueryFilter, columns map[string]panoramaOperationColumn, bind func(any) string) (string, error) {
	if filter == nil {
		return "", nil
	}
	return panoramaOperationFilter(*filter, columns, bind)
}

type panoramaMetricPlan struct {
	projectViewCriteriaAudience string
	input                       PanoramaMetricQueryInput
	sources                     []panoramaQuerySource
	columnIDs                   []string
	columns                     map[string]panoramaOperationColumn
	baseMeasures                []PanoramaMetricMeasure
	formulas                    []panoramaMetricFormulaStep
	teamMembers                 panoramaWorkloadTeamScope
	teamRosterFingerprint       string
	panoramaReadSources         []panoramaRecordReadSource
	panoramaDisplaySources      []panoramaQuerySource
	permissionFiltered          bool
	sourceState                 string
	boardScope                  *metricBoardDrilldownScope
	boardPanoramaSource         bool
	detailMetricScope           *recordDetailMetricScope
	publicMetricScope           *metricSnapshotPlanScope
	holidays                    RegionalHolidayReader
}

type panoramaMetricViewFilter struct {
	filter  *RecordQueryFilter
	ids     []string
	columns map[string]panoramaOperationColumn
}

func (source panoramaQuerySource) addMappedMetricFilter(query *recordQueryStatement, mapping *panoramaMetricViewFilter) error {
	projection := panoramaMappedRecordColumns(source, mapping.ids, mapping.columns, query.bind)
	predicate, err := panoramaMetricFilter(mapping.filter, mapping.columns, query.bind)
	if err != nil {
		return err
	}
	query.predicates = append(query.predicates, "EXISTS (SELECT 1 FROM LATERAL ("+projection+") AS mapped WHERE "+predicate+")")
	return nil
}

func validateMetricPlanApplicationAccess(plan panoramaMetricPlan, actor Principal) error {
	if actor.IsApplication() && plan.input.Object != "" {
		_, usesActualMinutes := plan.columns[panoramaMetricActualMinutes]
		if usesActualMinutes || panoramaMetricByContributor(plan.input.Object) || panoramaMetricUsesMemberSchedule(plan.input.Object) {
			return applicationOperationForbidden()
		}
	}
	return nil
}

func preparePanoramaMetrics(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, view PanoramaView, input PanoramaMetricQueryInput,
	includeProject bool,
) (panoramaMetricPlan, error) {
	plan, err := newPanoramaMetricPlan(input)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	plan.holidays = holidays
	sources, err := loadPanoramaMetricReadSources(ctx, tx, actor, view, includeProject)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	if actor.IsApplication() && panoramaMetricUsesMemberSchedule(plan.input.Object) {
		return panoramaMetricPlan{}, applicationOperationForbidden()
	}
	stamps, operationSources, operationKinds, err := panoramaRecordReadProjection(ctx, tx, actor, view, sources)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	plan.panoramaReadSources, plan.panoramaDisplaySources = stamps, sources
	kinds := operationKinds
	if plan.input.Object != "" {
		kinds = panoramaMetricKinds(view, sources, plan.input)
	}
	if err := plan.resolveSources(ctx, tx, actor, view.SpaceID, operationSources, kinds); err != nil {
		return panoramaMetricPlan{}, err
	}
	if err := validateMetricPlanApplicationAccess(plan, actor); err != nil {
		return panoramaMetricPlan{}, err
	}
	plan.permissionFiltered = actor.IsApplication() || slices.ContainsFunc(sources, func(source panoramaQuerySource) bool {
		return !source.access.admin
	})
	return plan, nil
}

func loadPanoramaMetricReadSources(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView,
	includeProject bool,
) ([]panoramaQuerySource, error) {
	if !actor.IsApplication() {
		return loadPanoramaQuerySources(ctx, tx, actor, view, includeProject)
	}
	catalog, err := loadPanoramaSourceCatalogForPrincipal(ctx, tx, actor, view.Sources, includeProject)
	if err != nil {
		return nil, err
	}
	if !panoramaPublicationSourcesComplete(view.Sources, catalog) {
		return nil, missing("panorama_view_not_found", "全景视图不存在或无法访问")
	}
	return panoramaQuerySourcesFromCatalog(view, catalog, includeProject), nil
}

func newPanoramaMetricPlan(input PanoramaMetricQueryInput) (panoramaMetricPlan, error) {
	input, err := normalizePanoramaMetricQueryShape(input)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	orderedFormulas, err := orderPanoramaMetricFormulas(input.Measures)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	formulas, err := planPanoramaMetricFormulas(orderedFormulas)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	plan := panoramaMetricPlan{input: input, formulas: formulas}
	for _, measure := range input.Measures {
		if measure.Formula == nil {
			plan.baseMeasures = append(plan.baseMeasures, measure)
		}
	}
	return plan, nil
}

func (plan *panoramaMetricPlan) resolveSources(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string,
	sources []panoramaQuerySource, kinds map[string]string,
) error {
	ids, columns, err := resolvePanoramaMetricColumns(plan.input, kinds)
	if err != nil {
		return err
	}
	plan.sources, plan.columnIDs, plan.columns = sources, ids, columns
	if len(plan.input.TeamIDs) != 0 {
		projectIDs := make([]string, 0, len(sources))
		for _, source := range sources {
			projectIDs = append(projectIDs, source.access.projectID)
		}
		slices.Sort(projectIDs)
		plan.teamMembers, plan.teamRosterFingerprint, err = resolvePanoramaPlanningTeamMembers(ctx, tx, actor, spaceID,
			slices.Compact(projectIDs), plan.input.TeamIDs)
		if err != nil {
			return err
		}
		if plan.teamMembers == nil {
			// An explicit selection must never fall back to the unfiltered scope.
			plan.teamMembers = make(panoramaWorkloadTeamScope)
		}
	}
	return nil
}

func (plan panoramaMetricPlan) loadAuthorizedObjects(ctx context.Context, tx *sql.Tx, actor Principal,
	calendar TenantWorkCalendar,
) ([]panoramaMetricObjectRow, error) {
	object := plan.input.Object
	byContributor := panoramaMetricByContributor(object)
	switch object {
	case panoramaMetricObjectNodeContributor:
		object = panoramaMetricObjectNode
	case panoramaMetricObjectSubtaskContributor:
		object = panoramaMetricObjectSubtask
	}
	rows, err := loadPanoramaMetricObjects(ctx, tx, actor, plan.sources, object, plan.input.Search, plan.input.IncludeDirectSubtasks,
		plan.teamMembers, false)
	if err != nil {
		return nil, err
	}
	if !byContributor {
		if err := allocatePanoramaMetricObjects(ctx, calendar, rows, plan.input.DateRange); err != nil {
			return nil, err
		}
	}
	if _, usesActualMinutes := plan.columns[panoramaMetricActualMinutes]; usesActualMinutes || byContributor {
		return loadPanoramaMetricActualTime(ctx, tx, actor, plan.sources, rows, plan.input.ActualDateRange, byContributor)
	}
	return rows, nil
}

func queryPanoramaMetrics(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, view PanoramaView, chartID string, chartRevision int64,
	input PanoramaMetricQueryInput,
) (PanoramaMetricResult, error) {
	plan, err := preparePanoramaMetrics(ctx, tx, holidays, actor, view, input, false)
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	revision, _, err := panoramaMetricReadRevision(ctx, tx, actor, view, chartID, chartRevision, plan)
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	return queryPreparedPanoramaMetrics(ctx, tx, actor, revision, plan)
}

func queryPreparedPanoramaMetrics[V metricViewRevision](ctx context.Context, tx *sql.Tx, actor Principal,
	viewRevision V, plan panoramaMetricPlan,
) (metricResult[V], error) {
	objects, err := plan.loadMetricCandidateObjects(ctx, tx, actor)
	if err != nil {
		return metricResult[V]{}, err
	}
	return queryMetricCandidateBuckets(ctx, tx, viewRevision, plan, objects)
}

func (plan panoramaMetricPlan) loadMetricCandidateObjects(ctx context.Context, tx *sql.Tx, actor Principal) ([]panoramaMetricObjectRow, error) {
	if plan.input.Object == "" {
		return nil, nil
	}
	var calendar TenantWorkCalendar
	if plan.input.DateRange != nil {
		var err error
		calendar, err = loadTenantWorkCalendarWithHolidays(ctx, tx, plan.holidays, actor.TenantID)
		if err != nil {
			return nil, err
		}
	}
	return plan.loadAuthorizedObjects(ctx, tx, actor, calendar)
}

func queryMetricCandidateBuckets[V metricViewRevision](ctx context.Context, tx *sql.Tx, viewRevision V, plan panoramaMetricPlan,
	objectRows []panoramaMetricObjectRow,
) (metricResult[V], error) {
	result := metricResult[V]{ViewRevision: viewRevision, Buckets: []PanoramaMetricBucket{}, PermissionFiltered: plan.permissionFiltered}
	if plan.input.Object == "" && len(plan.sources) == 0 {
		if len(metricDimensions(plan.input)) == 0 {
			// Without a readable column mapping only counts and formulas are valid.
			zero := "0"
			bucket := PanoramaMetricBucket{Values: make(map[string]*string, len(plan.input.Measures))}
			for _, measure := range plan.baseMeasures {
				bucket.Values[measure.ID] = &zero
			}
			if err := evaluatePanoramaMetricFormulas(bucket.Values, plan.formulas); err != nil {
				return metricResult[V]{}, err
			}
			result.Buckets = append(result.Buckets, bucket)
		}
		return result, nil
	}
	statement, args, err := plan.statement(ctx, objectRows)
	if err != nil {
		return metricResult[V]{}, err
	}
	if err := disableWideUnionParallelism(ctx, tx, len(plan.sources)); err != nil {
		return metricResult[V]{}, err
	}
	result.Buckets, err = queryRows(ctx, tx, plan.scanBucket, statement, args...)
	if err != nil {
		return metricResult[V]{}, err
	}
	if len(result.Buckets) > maxPanoramaMetricBuckets {
		return metricResult[V]{}, invalid("panorama_metric_bucket_limit", "全景指标的分组超过 200 项，请缩小查询范围")
	}
	return result, nil
}

func (plan panoramaMetricPlan) statement(ctx context.Context, objectRows []panoramaMetricObjectRow) (string, []any, error) {
	var candidates, selects, aliases, ordering, keyLimits []string
	var grouping string
	for i, dimension := range metricDimensions(plan.input) {
		key, kind := panoramaMetricDimensionExpression(dimension, plan.columns)
		alias := "bucket_key_" + strconv.Itoa(i)
		candidates = append(candidates, key+" AS "+alias)
		aliases = append(aliases, alias)
		ordering = append(ordering, alias+" ASC NULLS LAST")
		keyText := panoramaScalarText(alias, kind)
		tooLong := "octet_length(" + keyText + ") > " + strconv.Itoa(maxPanoramaMetricScalarBytes)
		selects = append(selects, "CASE WHEN "+tooLong+" THEN NULL ELSE "+keyText+" END")
		keyLimits = append(keyLimits, "COALESCE("+tooLong+", false)")
	}
	anyKeyTooLong := "false"
	if len(aliases) > 0 {
		anyKeyTooLong = strings.Join(keyLimits, " OR ")
		grouping = " GROUP BY " + strings.Join(aliases, ", ") + " ORDER BY " + strings.Join(ordering, ", ") +
			" LIMIT " + strconv.Itoa(maxPanoramaMetricBuckets+1)
	}
	selects = append(selects, anyKeyTooLong, "count(*)")
	query := &recordQueryStatement{}
	for i, measure := range plan.baseMeasures {
		argument := "*"
		if measure.Operation != "count" {
			argument = "measure_" + strconv.Itoa(i)
			candidates = append(candidates, "mapped."+plan.columns[measure.ColumnID].alias+" AS "+argument)
		}
		aggregate := measure.Operation + "(" + argument + ")"
		if measure.Filter != nil {
			alias := "measure_condition_" + strconv.Itoa(i)
			// Every source exposes the same typed mapped columns. Reuse the
			// measure arguments across branches to bound PostgreSQL bind slots.
			predicate, err := panoramaMetricFilter(measure.Filter, plan.columns, query.bind)
			if err != nil {
				return "", nil, err
			}
			candidates = append(candidates, "("+predicate+") AS "+alias)
			aggregate += " FILTER (WHERE " + alias + ")"
		}
		if measure.Operation == "count" {
			selects = append(selects, "("+aggregate+")::text")
			continue
		}
		selects = append(selects, panoramaScalarText(aggregate, "number"))
	}
	if len(candidates) == 0 {
		candidates = []string{"1 AS candidate"}
	}
	projection := "SELECT " + strings.Join(candidates, ", ") + " "
	parts, args, err := plan.metricCandidateParts(ctx, objectRows, projection, len(query.args))
	if err != nil {
		return "", nil, err
	}
	return "WITH candidates AS NOT MATERIALIZED (" + strings.Join(parts, " UNION ALL ") + ") SELECT " +
		strings.Join(selects, ", ") + " FROM candidates" + grouping, append(query.args, args...), nil
}

func (plan panoramaMetricPlan) metricCandidateParts(ctx context.Context, objectRows []panoramaMetricObjectRow,
	projection string, argOffset int,
) ([]string, []any, error) {
	if plan.input.Object != "" {
		relation, params, err := panoramaMetricObjectCandidates(objectRows, plan.columnIDs, plan.columns, plan.input.Filter, argOffset)
		if err != nil {
			return nil, nil, err
		}
		return []string{projection + relation}, params, nil
	}
	parts := make([]string, 0, len(plan.sources))
	var args []any
	for _, source := range plan.sources {
		relation, params, err := panoramaMappedCandidates(ctx, source, RecordQueryInput{Search: plan.input.Search}, plan.input.Filter,
			plan.columnIDs, plan.columns, argOffset+len(args))
		if err != nil {
			return nil, nil, err
		}
		parts = append(parts, projection+relation)
		args = append(args, params...)
	}
	return parts, args, nil
}

// Object rows come from the authorized parent/source expansion in the same
// read snapshot. Map only object fields before applying metric-level predicates.
func panoramaMetricObjectCandidates(rows []panoramaMetricObjectRow, ids []string, columns map[string]panoramaOperationColumn,
	filter *RecordQueryFilter, argOffset int,
) (string, []any, error) {
	if rows == nil {
		rows = []panoramaMetricObjectRow{}
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		return "", nil, err
	}
	query := &recordQueryStatement{argOffset: argOffset}
	relation := `FROM jsonb_to_recordset(` + query.bind(string(encoded)) + `::jsonb) AS r(
		project_id text, record_id uuid, parent_record_id text, node_id text,
		name text, status text, estimate_minutes bigint, allocated_minutes text, actual_minutes bigint,
		member_id text, entry_count bigint, source_index integer,
		record_type_id text, record_type_name text, record_title text, record_status text,
		record_revision bigint, record_created_at timestamptz)`
	if len(ids) > 0 {
		mapped := make([]string, 0, len(ids))
		for _, id := range ids {
			var expression string
			switch id {
			case "name":
				expression = `NULLIF(r.name, '') COLLATE "C"`
			case "status":
				expression = `NULLIF(r.status, '') COLLATE "C"`
			case "estimatedMinutes":
				expression = "r.estimate_minutes::numeric"
			case "allocatedMinutes":
				expression = "r.allocated_minutes::numeric"
			case panoramaMetricActualMinutes:
				expression = "r.actual_minutes::numeric"
			case panoramaMetricMemberID:
				expression = `NULLIF(r.member_id, '') COLLATE "C"`
			case panoramaMetricEntryCount:
				expression = "r.entry_count::numeric"
			default:
				return "", nil, invalidPanoramaOperationColumn()
			}
			mapped = append(mapped, expression+" AS "+columns[id].alias)
		}
		relation += " CROSS JOIN LATERAL (SELECT " + strings.Join(mapped, ", ") + ") AS mapped"
	}
	predicate, err := panoramaMetricFilter(filter, columns, query.bind)
	if err != nil {
		return "", nil, err
	}
	if predicate == "" {
		predicate = "true"
	}
	return relation + " WHERE " + predicate, query.args, nil
}

func panoramaMetricDimensionExpression(dimension PanoramaMetricDimension, columns map[string]panoramaOperationColumn) (expression, kind string) {
	if dimension.Kind == "project" {
		return `r.project_id COLLATE "C"`, "text"
	}
	column := columns[dimension.ColumnID]
	return "mapped." + column.alias, column.kind
}

func (plan panoramaMetricPlan) scanBucket(row scanner) (PanoramaMetricBucket, error) {
	var bucket PanoramaMetricBucket
	var tooLong bool
	keys := make([]*string, len(metricDimensions(plan.input)))
	cells := make([]*string, len(plan.baseMeasures))
	targets := make([]any, 0, len(keys)+len(cells)+2)
	for i := range keys {
		targets = append(targets, &keys[i])
	}
	targets = append(targets, &tooLong, &bucket.RowCount)
	for i := range cells {
		targets = append(targets, &cells[i])
	}
	if err := row.Scan(targets...); err != nil {
		return PanoramaMetricBucket{}, err
	}
	if tooLong {
		return PanoramaMetricBucket{}, invalid("panorama_metric_key_limit", "全景指标的分组值超过 4096 字节，请缩小范围或更换分组列")
	}
	if plan.input.Dimensions != nil {
		bucket.Keys = keys
	} else if len(keys) > 0 {
		bucket.Key = keys[0]
	}
	bucket.Values = make(map[string]*string, len(plan.input.Measures))
	for i, measure := range plan.baseMeasures {
		if cells[i] != nil && len(*cells[i]) > maxPanoramaMetricScalarBytes {
			return PanoramaMetricBucket{}, panoramaMetricValueLimit()
		}
		bucket.Values[measure.ID] = cells[i]
	}
	return bucket, evaluatePanoramaMetricFormulas(bucket.Values, plan.formulas)
}

func panoramaMetricValueLimit() error {
	return invalid("panorama_metric_value_limit", "全景指标的数值超过计算上限，请缩小查询范围或调整指标")
}
