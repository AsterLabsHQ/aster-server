package metrics

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
)

type metricPlan struct {
	projectViewCriteriaAudience string
	projectView                 *viewsquery.SavedView
	publicOnly                  bool
	publicCapture               *metricPublicCapture
	input                       metricsquery.PanoramaMetricQueryInput
	sources                     []querypanorama.MetricSource
	displaySources              []querypanorama.MetricSource
	panoramaReadSources         []querypanorama.ReadSourceStamp
	columnIDs                   []string
	kinds                       map[string]string
	baseMeasures                []PanoramaMetricMeasure
	formulas                    []panoramaMetricFormulaStep
	teamMembers                 map[string]map[string]bool
	teamRosterFingerprint       string
	permissionFiltered          bool
	sourceState                 string
	boardScope                  *metricBoardDrilldownScope
	boardPanoramaSource         bool
	detailScope                 *recordDetailMetricScope
	snapshotProjectIDs          []string
	timeZone                    string
}

type metricBoardDrilldownScope struct {
	SpaceID, ProjectID string
	Filters            MetricBoardFilters
}

type recordDetailMetricScope struct {
	ProjectID, RecordID, TypeID string
	Source                      ProjectDetailMetricSource
	FlowRevision, WorkflowEpoch int64
}

// ProjectDetailMetricSource describes the relative source of a published detail metric chart.
type ProjectDetailMetricSource struct {
	Kind       string `json:"kind"`
	TypeID     string `json:"typeId,omitempty"`
	RelationID string `json:"relationId,omitempty"`
	Direction  string `json:"direction,omitempty"`
	WorkflowID string `json:"workflowId,omitempty"`
	NodeID     string `json:"nodeId,omitempty"`
}

func indexBy[T any](items []T, key func(T) string) map[string]T {
	return validate.IndexBy(items, key)
}

func sliceOrEmpty[T any](items []T) []T {
	return validate.SliceOrEmpty(items)
}

func recordQueryChecksum(raw []byte) string {
	sum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func applicationOperationForbidden() error {
	return errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
}

func metricChartNotFound() error {
	return errs.Concealed("metric_chart_not_found", "指标图表不存在或无法访问")
}

func staleMetricChartRevision() error {
	return errs.Conflict("stale_metric_chart_revision", "指标图表已变更，请刷新后再编辑")
}

func metricChartSnapshotMissing() error {
	return errs.Conflict("metric_chart_snapshot_missing", "当前图表配置暂无快照，请先手动刷新")
}

func metricChartSnapshotNotFound() error {
	return errs.Concealed("metric_chart_snapshot_not_found", "图表快照不存在或无法访问")
}

func metricChartSnapshotDrilldownUnsupported() error {
	return errs.Conflict("metric_chart_snapshot_drilldown_unsupported", "快照图表不支持下钻，请切换到实时查询")
}

func normalizeSearch(value string) (string, bool) {
	search := strings.TrimSpace(value)
	return search, utf8.ValidString(search) && utf8.RuneCountInString(search) <= 200 && !strings.ContainsRune(search, 0)
}

func validScheduleDate(value string) bool {
	return validate.ValidRequiredDate(value)
}

func panoramaMetricAllocationDates(start, end string) (int64, int64, bool) {
	from, fromErr := time.Parse(time.DateOnly, start)
	until, untilErr := time.Parse(time.DateOnly, end)
	if fromErr != nil || untilErr != nil || from.Year() < 1 || until.Year() < 1 || from.After(until) ||
		from.Format(time.DateOnly) != start || until.Format(time.DateOnly) != end {
		return 0, 0, false
	}
	return planningbiz.WorkCalendarDayNumber(from), planningbiz.WorkCalendarDayNumber(until), true
}

func validPanoramaMetricDateSpan(dateRange PanoramaMetricDateRange) bool {
	start, end, valid := panoramaMetricAllocationDates(dateRange.StartDate, dateRange.EndDate)
	return valid && end-start+1 <= maxPanoramaMetricAllocationDays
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

func validMetricDateProperty(property string) bool {
	switch property {
	case "created_at", "updated_at", "start_date", "due_date":
		return true
	default:
		return false
	}
}

func validMetricDateGranularity(granularity string) bool {
	switch granularity {
	case "day", "week", "month", "quarter":
		return true
	default:
		return false
	}
}

func metricNeedsTimeZone(input metricsquery.PanoramaMetricQueryInput) bool {
	for _, dimension := range metricDimensions(input) {
		if dimension.Kind == "property" && (dimension.Property == "created_at" || dimension.Property == "updated_at") {
			return true
		}
	}
	return false
}

// dateBucketKey returns the YYYY-MM-DD start of the bucket containing day.
// Weeks start on Monday to match PostgreSQL date_trunc('week', ...).
func dateBucketKey(day time.Time, granularity string) string {
	year, month, date := day.Date()
	base := time.Date(year, month, date, 0, 0, 0, 0, time.UTC)
	switch granularity {
	case "week":
		return base.AddDate(0, 0, -((int(base.Weekday()) + 6) % 7)).Format(time.DateOnly)
	case "month":
		return time.Date(year, month, 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	case "quarter":
		qMonth := ((month-1)/3)*3 + 1
		return time.Date(year, qMonth, 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	default:
		return base.Format(time.DateOnly)
	}
}

// dateBucketKeyInZone converts instant into location's civil date before bucketing.
func dateBucketKeyInZone(instant time.Time, location *time.Location, granularity string) string {
	return dateBucketKey(instant.In(location), granularity)
}

// dateBucketRange validates that key is the canonical first day of a bucket
// for granularity and returns its inclusive [start, end] YYYY-MM-DD bounds.
func dateBucketRange(key, granularity string) (start, end string, ok bool) {
	parsed, err := time.Parse(time.DateOnly, key)
	if err != nil || parsed.Year() < 1 || parsed.Format(time.DateOnly) != key {
		return "", "", false
	}
	switch granularity {
	case "", "day":
		return key, key, true
	case "week":
		if parsed.Weekday() != time.Monday {
			return "", "", false
		}
		last := parsed.AddDate(0, 0, 6)
		if last.Year() > 9999 {
			return key, "9999-12-31", true
		}
		return key, last.Format(time.DateOnly), true
	case "month":
		if parsed.Day() != 1 {
			return "", "", false
		}
		last := time.Date(parsed.Year(), parsed.Month()+1, 0, 0, 0, 0, 0, time.UTC)
		return key, last.Format(time.DateOnly), true
	case "quarter":
		if parsed.Day() != 1 || (parsed.Month()-1)%3 != 0 {
			return "", "", false
		}
		last := time.Date(parsed.Year(), parsed.Month()+3, 0, 0, 0, 0, 0, time.UTC)
		return key, last.Format(time.DateOnly), true
	default:
		return "", "", false
	}
}

func metricDimensions(input metricsquery.PanoramaMetricQueryInput) []metricsquery.PanoramaMetricDimension {
	if input.Dimension != nil {
		return []metricsquery.PanoramaMetricDimension{*input.Dimension}
	}
	return input.Dimensions
}

func collectFilterFields(filter RecordQueryFilter, existing []string) []string {
	ids := existing
	var visit func(RecordQueryFilter)
	visit = func(node RecordQueryFilter) {
		if node.FieldID != "" && !slices.Contains(ids, node.FieldID) {
			ids = append(ids, node.FieldID)
		}
		for _, child := range node.All {
			visit(child)
		}
		for _, child := range node.Any {
			visit(child)
		}
	}
	visit(filter)
	return ids
}

func panoramaMetricColumnIDs(input metricsquery.PanoramaMetricQueryInput) []string {
	var ids []string
	if input.Filter != nil {
		ids = collectFilterFields(*input.Filter, nil)
	}
	for _, dimension := range metricDimensions(input) {
		if dimension.Kind == "column" && !slices.Contains(ids, dimension.ColumnID) {
			ids = append(ids, dimension.ColumnID)
		}
	}
	for _, measure := range input.Measures {
		if measure.Filter != nil {
			ids = collectFilterFields(*measure.Filter, ids)
		}
		if measure.ColumnID != "" && !slices.Contains(ids, measure.ColumnID) {
			ids = append(ids, measure.ColumnID)
		}
	}
	return ids
}

func normalizePanoramaMetricQueryShape(input metricsquery.PanoramaMetricQueryInput) (metricsquery.PanoramaMetricQueryInput, error) {
	switch input.Object {
	case "", "work_item":
		input.Object = ""
	case panoramaMetricObjectNode, panoramaMetricObjectSubtask, panoramaMetricObjectNodePersonalPlan,
		panoramaMetricObjectNodePersonalWorkload, panoramaMetricObjectNodeTeamWorkload,
		panoramaMetricObjectNodeContributor, panoramaMetricObjectSubtaskContributor,
		panoramaMetricObjectWorkItemPersonalWorkload, panoramaMetricObjectWorkItemTeamWorkload:
	default:
		return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "请选择有效的工作项、节点、子任务、个人排期、个人工作量或贡献人指标对象")
	}
	if input.IncludeDirectSubtasks && !panoramaMetricIsWorkItemWorkload(input.Object) {
		return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "仅工作项个人或团队工作量可纳入直接子任务")
	}
	if input.TeamIDs != nil {
		if !panoramaMetricIsTeamWorkload(input.Object) || len(input.TeamIDs) == 0 || !validDefinitionIDs(input.TeamIDs, maxPanoramaMetricTeams) ||
			slices.ContainsFunc(input.TeamIDs, func(id string) bool { return !validPlanningTeamID(id) }) {
			return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "团队工作量须使用 1 至 20 个不同且有效的团队标识")
		}
		input.TeamIDs = slices.Sorted(slices.Values(input.TeamIDs))
	}
	if input.DateRange != nil {
		dateRange, err := normalizePanoramaMetricDateRange(input.Object, *input.DateRange)
		if err != nil {
			return metricsquery.PanoramaMetricQueryInput{}, err
		}
		input.DateRange = &dateRange
	}
	search, ok := normalizeSearch(input.Search)
	if !ok {
		return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_record_query", "搜索词最多 200 字")
	}
	filter, err := querypanorama.NormalizeRecordQueryFilter(input.Filter)
	if err != nil {
		return metricsquery.PanoramaMetricQueryInput{}, err
	}
	input.Search, input.Filter = search, filter
	if input.Dimensions != nil && (input.Dimension != nil || len(input.Dimensions) < 1 || len(input.Dimensions) > maxPanoramaMetricDimensions) {
		return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "请使用单个分组维度，或单独选择 1 至 4 个有序分组维度")
	}
	dimensions := metricDimensions(input)
	seenDimensions := make(map[metricsquery.PanoramaMetricDimension]bool, len(dimensions))
	for _, dimension := range dimensions {
		if dimension.Granularity != "" && !validMetricDateGranularity(dimension.Granularity) {
			return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "日期分组粒度须为天、周、月或季度")
		}
		isProject := dimension.Kind == "project" && dimension.ColumnID == "" && dimension.Property == "" && dimension.Granularity == ""
		isMappedColumn := dimension.Kind == "column" && configIdentifier.MatchString(dimension.ColumnID) && dimension.Property == ""
		isDateProperty := dimension.Kind == "property" && input.Object == "" && dimension.ColumnID == "" && validMetricDateProperty(dimension.Property)
		if !isProject && !isMappedColumn && !isDateProperty {
			return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "分组维度须选择项目、有效的聚合列或内置日期属性")
		}
		if seenDimensions[dimension] {
			return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "分组维度不能重复")
		}
		seenDimensions[dimension] = true
	}
	if input.Dimension != nil {
		dimension := *input.Dimension
		input.Dimension = &dimension
	}
	input.Dimensions = slices.Clone(input.Dimensions)
	if len(input.Measures) < 1 || len(input.Measures) > maxPanoramaMetricMeasures {
		return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "请选择 1 至 8 个指标")
	}
	input.Measures = slices.Clone(input.Measures)
	seen := make(map[string]bool, len(input.Measures))
	for i, measure := range input.Measures {
		if !configIdentifier.MatchString(measure.ID) || seen[measure.ID] {
			return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "指标须使用不同且有效的标识")
		}
		seen[measure.ID] = true
		if measure.Operation == panoramaMetricFormulaOperation {
			formula, err := normalizePanoramaMetricFormula(measure)
			if err != nil {
				return metricsquery.PanoramaMetricQueryInput{}, err
			}
			input.Measures[i].Formula = formula
			continue
		}
		if measure.Formula != nil {
			return metricsquery.PanoramaMetricQueryInput{}, invalidPanoramaMetricFormula("只有公式指标可以提供公式")
		}
		switch measure.Operation {
		case "count":
			if measure.ColumnID != "" {
				return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "工作项计数无需指定聚合列")
			}
		case "sum", "avg", "min", "max":
			if !configIdentifier.MatchString(measure.ColumnID) {
				return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "数值指标须指定有效的聚合列")
			}
		default:
			return metricsquery.PanoramaMetricQueryInput{}, errs.Invalid("invalid_panorama_metric_query", "指标类型无效")
		}
		mFilter, err := querypanorama.NormalizeRecordQueryFilter(measure.Filter)
		if err != nil {
			return metricsquery.PanoramaMetricQueryInput{}, err
		}
		input.Measures[i].Filter = mFilter
	}
	if input.ActualDateRange != nil {
		dateRange, err := normalizePanoramaMetricActualDateRange(input, *input.ActualDateRange)
		if err != nil {
			return metricsquery.PanoramaMetricQueryInput{}, err
		}
		input.ActualDateRange = &dateRange
	}
	return input, nil
}

func normalizePanoramaMetricDateRange(object string, dateRange PanoramaMetricDateRange) (PanoramaMetricDateRange, error) {
	if object != panoramaMetricObjectNode && object != panoramaMetricObjectSubtask && !panoramaMetricUsesMemberSchedule(object) {
		return PanoramaMetricDateRange{}, errs.Invalid("invalid_panorama_metric_date_range", "日期区间仅用于流程节点、子任务、节点个人排期或个人工作量的工时分摊")
	}
	if validPanoramaMetricDateSpan(dateRange) {
		return dateRange, nil
	}
	return PanoramaMetricDateRange{}, errs.Invalid("invalid_panorama_metric_date_range", "请输入有效的起止日期，区间须按先后顺序且最多包含 3660 天")
}

func normalizePanoramaMetricActualDateRange(input metricsquery.PanoramaMetricQueryInput, dateRange PanoramaMetricDateRange) (PanoramaMetricDateRange, error) {
	regularActualTime := (input.Object == panoramaMetricObjectNode || input.Object == panoramaMetricObjectSubtask) &&
		slices.Contains(panoramaMetricColumnIDs(input), panoramaMetricActualMinutes)
	if !regularActualTime && !panoramaMetricByContributor(input.Object) {
		return PanoramaMetricDateRange{}, errs.Invalid("invalid_panorama_metric_actual_date_range", "实际工时日期区间仅用于贡献人指标，或引用实际分钟数的节点和子任务指标")
	}
	if !validPanoramaMetricDateSpan(dateRange) {
		return PanoramaMetricDateRange{}, errs.Invalid("invalid_panorama_metric_actual_date_range", "实际工时起止日期须有效并按先后顺序填写，最多包含 3660 天")
	}
	return dateRange, nil
}

func newMetricPlan(input metricsquery.PanoramaMetricQueryInput) (metricPlan, error) {
	input, err := normalizePanoramaMetricQueryShape(input)
	if err != nil {
		return metricPlan{}, err
	}
	orderedFormulas, err := orderPanoramaMetricFormulas(input.Measures)
	if err != nil {
		return metricPlan{}, err
	}
	formulas, err := planPanoramaMetricFormulas(orderedFormulas)
	if err != nil {
		return metricPlan{}, err
	}
	plan := metricPlan{input: input, formulas: formulas}
	for _, measure := range input.Measures {
		if measure.Formula == nil {
			plan.baseMeasures = append(plan.baseMeasures, measure)
		}
	}
	return plan, nil
}

func objectMetricKinds(object string) map[string]string {
	switch object {
	case panoramaMetricObjectNode, panoramaMetricObjectSubtask:
		return map[string]string{
			"name": "text", "status": "text",
			"estimatedMinutes": "number", "allocatedMinutes": "number",
			panoramaMetricActualMinutes: "number",
		}
	case panoramaMetricObjectNodePersonalPlan, panoramaMetricObjectNodePersonalWorkload, panoramaMetricObjectNodeTeamWorkload,
		panoramaMetricObjectWorkItemPersonalWorkload, panoramaMetricObjectWorkItemTeamWorkload:
		return map[string]string{
			"name": "text", "status": "text", panoramaMetricMemberID: "text",
			"estimatedMinutes": "number", "allocatedMinutes": "number",
		}
	case panoramaMetricObjectNodeContributor, panoramaMetricObjectSubtaskContributor:
		return map[string]string{
			"name": "text", "status": "text", panoramaMetricMemberID: "text",
			panoramaMetricActualMinutes: "number", panoramaMetricEntryCount: "number",
		}
	default:
		return nil
	}
}

func resolvePanoramaMetricColumns(input metricsquery.PanoramaMetricQueryInput, kinds map[string]string) ([]string, map[string]string, error) {
	ids := panoramaMetricColumnIDs(input)
	for _, measure := range input.Measures {
		if measure.ColumnID == "" {
			continue
		}
		if kind := kinds[measure.ColumnID]; kind != "number" && kind != "percentage" {
			return nil, nil, errs.Invalid("invalid_panorama_view_column", "数值指标须使用当前可用于聚合的数字或百分比列")
		}
	}
	resolved := make(map[string]string, len(ids))
	for _, id := range ids {
		kind := kinds[id]
		switch kind {
		case "text", "number", "percentage", "date", "boolean", "select":
			resolved[id] = kind
		default:
			return nil, nil, errs.Invalid("invalid_panorama_view_column", "聚合列不存在或当前不支持筛选、排序和分组")
		}
	}
	// Check date granularity only after confirming column readability so hidden fields never leak their type.
	for _, dimension := range metricDimensions(input) {
		if dimension.Kind == "column" && dimension.Granularity != "" && resolved[dimension.ColumnID] != "date" {
			return nil, nil, errs.Invalid("invalid_panorama_metric_query", "只有日期维度支持按时间粒度分组")
		}
	}
	if input.Filter != nil {
		if _, err := querypanorama.CompileOperationFilter(*input.Filter, resolved); err != nil {
			return nil, nil, err
		}
	}
	for _, measure := range input.Measures {
		if measure.Filter != nil {
			if _, err := querypanorama.CompileOperationFilter(*measure.Filter, resolved); err != nil {
				return nil, nil, err
			}
		}
	}
	return ids, resolved, nil
}

func staleChartBinding() error {
	return errs.Conflict("metric_chart_unavailable", "图表字段或选项的绑定已失效，请重新绑定")
}

func (plan *metricPlan) resolveSources(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	spaceID string,
	sources []querypanorama.MetricSource,
	kinds map[string]string,
) error {
	ids, resolvedKinds, err := resolvePanoramaMetricColumns(plan.input, kinds)
	if err != nil {
		return err
	}
	if !querypanorama.ValidColumnBindings(sources, ids, plan.input.Bindings, viewsmodel.MetricFilterLabels(plan.input)) {
		return staleChartBinding()
	}
	plan.sources, plan.columnIDs, plan.kinds = sources, ids, resolvedKinds
	if metricNeedsTimeZone(plan.input) {
		var zone string
		if err := tx.QueryRowContext(ctx, `SELECT base_time_zone FROM spaces WHERE (tenant_id, id) = ($1, $2)`,
			caller.tenantID(), spaceID).Scan(&zone); err != nil {
			return err
		}
		plan.timeZone = zone
	}
	if len(plan.input.TeamIDs) != 0 {
		projectIDs := make([]string, 0, len(sources))
		for _, source := range sources {
			projectIDs = append(projectIDs, source.ProjectID())
		}
		slices.Sort(projectIDs)
		plan.teamMembers, plan.teamRosterFingerprint, err = querypanorama.ResolvePlanningTeamMembersTx(
			ctx, tx, caller.Subject, spaceID, slices.Compact(projectIDs), plan.input.TeamIDs,
		)
		if err != nil {
			return err
		}
		if plan.teamMembers == nil {
			plan.teamMembers = make(map[string]map[string]bool)
		}
	}
	return nil
}

func validateMetricPlanApplicationAccess(plan metricPlan, caller queryCaller) error {
	if caller.isApplication() && plan.input.Object != "" {
		_, usesActualMinutes := plan.kinds[panoramaMetricActualMinutes]
		if usesActualMinutes || panoramaMetricByContributor(plan.input.Object) || panoramaMetricUsesMemberSchedule(plan.input.Object) {
			return applicationOperationForbidden()
		}
	}
	return nil
}

func hashPanoramaMetricReadRevision(parts ...any) (metricsquery.PanoramaReadRevision, error) {
	raw, err := json.Marshal(parts)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return metricsquery.PanoramaReadRevision(hex.EncodeToString(sum[:])), nil
}

func panoramaMetricReadRevision(
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	view querypanorama.MetricPanoramaView,
	chartID string,
	chartRevision int64,
	plan metricPlan,
) (metricsquery.PanoramaReadRevision, querypanorama.WorkCalendar, error) {
	fixedMembers, err := querypanorama.VisibleFixedMembersTx(ctx, tx, caller.Subject, plan.sources)
	if err != nil {
		return "", querypanorama.WorkCalendar{}, err
	}
	var calendar querypanorama.WorkCalendar
	if plan.input.DateRange != nil {
		calendar, err = querypanorama.LoadWorkCalendarTx(ctx, tx, caller.tenantID())
		if err != nil {
			return "", querypanorama.WorkCalendar{}, err
		}
	}
	sources := slices.Clone(plan.panoramaReadSources)
	for i := range sources {
		sources[i].SpaceName = ""
		sources[i].Mappings = slices.DeleteFunc(slices.Clone(sources[i].Mappings), func(mapping querypanorama.ReadSourceMapping) bool {
			return !slices.Contains(plan.columnIDs, mapping.ColumnID)
		})
	}
	parts := []any{
		"panorama_metric_live_v1", caller.tenantID(), caller.memberID(), caller.appID(),
		caller.installationID(), view.ID, chartID, chartRevision, view.Sort, view.Scope,
		plan.input, sources, fixedMembers, calendar.Revision(),
	}
	if plan.timeZone != "" {
		parts = append(parts, plan.timeZone)
	}
	revision, err := hashPanoramaMetricReadRevision(parts...)
	return revision, calendar, err
}

func panoramaSnapshotReadRevision(caller queryCaller, viewID string, chart storedMetricChart, snapshot metricsquery.MetricChartSnapshot) (metricsquery.PanoramaReadRevision, error) {
	return hashPanoramaMetricReadRevision(
		"panorama_metric_snapshot_v1", caller.tenantID(), caller.memberID(), caller.appID(),
		caller.installationID(), viewID, chart.ID, chart.Revision, snapshot.ID,
	)
}

func metricDrilldownSourceState[V metricsquery.MetricViewRevision](
	ctx context.Context,
	tx *sql.Tx,
	caller queryCaller,
	revision V,
	sort string,
	plan metricPlan,
) (string, querypanorama.WorkCalendar, error) {
	type sourceRevision struct {
		ProjectID, TypeID string
		Revision          int64
	}
	revisions := make([]sourceRevision, 0, len(plan.sources))
	for _, source := range plan.sources {
		if !plan.boardPanoramaSource {
			revisions = append(revisions, sourceRevision{source.ProjectID(), source.TypeID(), source.ConfigRevision()})
		}
	}
	slices.SortFunc(revisions, func(a, b sourceRevision) int {
		if compared := cmp.Compare(a.ProjectID, b.ProjectID); compared != 0 {
			return compared
		}
		return cmp.Compare(a.TypeID, b.TypeID)
	})
	raw, err := json.Marshal([]any{revision, sort, revisions})
	if err != nil {
		return "", querypanorama.WorkCalendar{}, err
	}
	state := recordQueryChecksum(raw)
	if plan.teamMembers != nil {
		state = recordQueryChecksum([]byte(state + ":team_roster:" + plan.teamRosterFingerprint))
	}
	if plan.sourceState != "" {
		state = recordQueryChecksum([]byte(state + ":source:" + plan.sourceState))
	}
	if plan.timeZone != "" {
		state = recordQueryChecksum([]byte(state + ":tz:" + plan.timeZone))
	}
	var calendar querypanorama.WorkCalendar
	if plan.input.DateRange != nil {
		calendar, err = querypanorama.LoadWorkCalendarTx(ctx, tx, caller.tenantID())
		if err != nil {
			return "", querypanorama.WorkCalendar{}, err
		}
		state = recordQueryChecksum([]byte(state + ":" + strconv.FormatInt(calendar.Revision(), 10)))
	}
	return state, calendar, nil
}

func normalizeMetricBoardFilters(input MetricBoardFilters) (MetricBoardFilters, error) {
	if len(input.AssigneeMemberIDs) > MaxPanoramaSources || len(input.WorkItemTypes) > MaxPanoramaSources {
		return MetricBoardFilters{}, errs.Invalid("invalid_metric_board_filters", "看板筛选最多选择 200 个成员及 200 个工作项类型")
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
		return MetricBoardFilters{}, errs.Invalid("invalid_metric_board_filters", "创建时间的起点须早于截止时间")
	}
	input.AssigneeMemberIDs = slices.Clone(input.AssigneeMemberIDs)
	slices.Sort(input.AssigneeMemberIDs)
	for i, id := range input.AssigneeMemberIDs {
		if !configIdentifier.MatchString(id) || (i > 0 && id == input.AssigneeMemberIDs[i-1]) {
			return MetricBoardFilters{}, errs.Invalid("invalid_metric_board_filters", "看板成员筛选须使用有效且唯一的成员标识")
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
			(i > 0 && kind == input.WorkItemTypes[i-1]) {
			return MetricBoardFilters{}, errs.Invalid("invalid_metric_board_filters", "工作项类型筛选须指定有效且唯一的项目和类型组合")
		}
	}
	return input, nil
}

func panoramaMetricChartQueryError(err error) error {
	if problem, ok := errs.As(err); ok {
		switch problem.Code {
		case "invalid_panorama_metric_query", "invalid_panorama_metric_formula", "invalid_panorama_metric_date_range",
			"invalid_panorama_metric_actual_date_range", "invalid_panorama_view_column", "invalid_record_filter", "invalid_metric_chart_display":
			return errs.Conflict("metric_chart_unavailable", "全景图表的部分查询配置已不可用")
		}
	}
	return err
}

func projectViewMetricChartQueryError(err error) error {
	if issue, ok := errs.As(err); ok {
		switch issue.Code {
		case "invalid_record_query", "record_filter_requires_type", "invalid_business_line_filter", "planning_team_unavailable":
			return errs.Conflict("metric_chart_unavailable", "图表的部分查询配置已不可用")
		}
	}
	return panoramaMetricChartQueryError(err)
}

func metricBoardSourceUnavailable() error {
	return errs.Conflict("metric_chart_unavailable", "图表的数据源不存在、不可访问或超出看板范围")
}

func metricBoardSourceError(err error) error {
	if domain, ok := errs.As(err); ok {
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
	if domain, ok := errs.As(err); ok && domain.Code == "metric_chart_unavailable" {
		return errs.Conflict("metric_chart_unavailable", "图表的部分查询配置已不可用")
	}
	return err
}

func recordDetailMetricUnavailable() error {
	return errs.Conflict("metric_chart_unavailable", "工作项详情图表的部分查询配置已不可用")
}

func recordDetailMetricChartQueryError(err error) error {
	err = panoramaMetricChartQueryError(err)
	if domain, ok := errs.As(err); ok && domain.Code == "metric_chart_unavailable" {
		return recordDetailMetricUnavailable()
	}
	return err
}

func validateMetricChartRef(ref metricsquery.MetricChartRef) error {
	if metricsquery.ValidMetricChartID(ref.ChartID) {
		switch ref.Kind {
		case metricChartPanoramaViewOwner:
			if configIdentifier.MatchString(ref.ViewID) && ref.ProjectID == "" && ref.BoardID == "" && ref.RecordID == "" {
				return nil
			}
		case metricChartProjectViewOwner:
			if configIdentifier.MatchString(ref.ViewID) && configIdentifier.MatchString(ref.ProjectID) && ref.BoardID == "" && ref.RecordID == "" {
				return nil
			}
		case metricChartBoardOwner:
			if metricsquery.ValidMetricBoardID(ref.BoardID) && ref.ProjectID == "" && ref.ViewID == "" && ref.RecordID == "" {
				return nil
			}
		case metricChartDetailOwner:
			if metricsquery.ValidWorkItemID(ref.RecordID) && configIdentifier.MatchString(ref.ProjectID) && ref.ViewID == "" && ref.BoardID == "" {
				return nil
			}
		}
	}
	return errs.Invalid("invalid_metric_chart_ref", "请选择有效的图表及其归属")
}
