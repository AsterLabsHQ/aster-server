package configengine

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	kernelformula "ones.local/backend/internal/kernel/formula"
)

const (
	MaxProjectDetailMetricCharts         = 50
	ProjectDetailMetricHierarchyChildren = "hierarchy_children"
	ProjectDetailMetricRelation          = "relation"
	ProjectDetailMetricNodeSubtasks      = "node_subtasks"

	MetricChartDetailOwner       = "work_item_type_detail"
	MetricChartPanoramaViewOwner = "panorama_view"
	MetricChartProjectViewOwner  = "project_view"
	MetricChartBoardOwner        = "metric_board"
	MetricChartLiveMode          = "live"
	MetricChartSnapshotMode      = "snapshot"

	MaxPanoramaMetricMeasures                    = 8
	MaxPanoramaMetricDimensions                  = 4
	MaxPanoramaMetricBuckets                     = 200
	MaxPanoramaMetricTeams                       = 20
	MaxPanoramaMetricAllocationDays              = 3660
	PanoramaMetricObjectNode                     = "node"
	PanoramaMetricObjectSubtask                  = "subtask"
	PanoramaMetricObjectNodePersonalPlan         = "node_personal_plan"
	PanoramaMetricObjectNodePersonalWorkload     = "node_personal_workload"
	PanoramaMetricObjectNodeTeamWorkload         = "node_team_workload"
	PanoramaMetricObjectWorkItemPersonalWorkload = "work_item_personal_workload"
	PanoramaMetricObjectWorkItemTeamWorkload     = "work_item_team_workload"
	PanoramaMetricObjectNodeContributor          = "node_contributor"
	PanoramaMetricObjectSubtaskContributor       = "subtask_contributor"
	PanoramaMetricActualMinutes                  = "actualMinutes"
)

func InvalidMetricChartDisplay(message string) error {
	return invalid("invalid_metric_chart_display", message)
}

func CloneMetricChartDisplay(display MetricChartDisplay) MetricChartDisplay {
	display.Dimensions = slices.Clone(display.Dimensions)
	display.MeasureIDs = slices.Clone(display.MeasureIDs)
	if display.Sort != nil {
		sort := *display.Sort
		if sort.Dimension != nil {
			dimension := *sort.Dimension
			sort.Dimension = &dimension
		}
		display.Sort = &sort
	}
	if display.Pivot != nil {
		display.Pivot = &MetricChartPivot{RowDimensions: slices.Clone(display.Pivot.RowDimensions),
			ColumnDimensions: slices.Clone(display.Pivot.ColumnDimensions)}
	}
	return display
}

func NormalizeMetricChartDisplay(display MetricChartDisplay, query PanoramaMetricQueryInput) (MetricChartDisplay, error) {
	dimensionCount := len(MetricDimensions(query))
	display = CloneMetricChartDisplay(display)
	if len(display.Dimensions) == 0 {
		for index := range dimensionCount {
			display.Dimensions = append(display.Dimensions, index)
		}
	}
	dimensions := make(map[int]bool, len(display.Dimensions))
	for _, dimension := range display.Dimensions {
		if dimension < 0 || dimension >= dimensionCount || dimensions[dimension] {
			return MetricChartDisplay{}, InvalidMetricChartDisplay("图表维度须引用不同的查询分组位置")
		}
		dimensions[dimension] = true
	}

	queryMeasures := make(map[string]bool, len(query.Measures))
	for _, measure := range query.Measures {
		queryMeasures[measure.ID] = true
	}
	if len(display.MeasureIDs) == 0 {
		for _, measure := range query.Measures {
			display.MeasureIDs = append(display.MeasureIDs, measure.ID)
		}
	}
	measures := make(map[string]bool, len(display.MeasureIDs))
	for _, id := range display.MeasureIDs {
		if !queryMeasures[id] || measures[id] {
			return MetricChartDisplay{}, InvalidMetricChartDisplay("图表度量须引用不同的查询指标")
		}
		measures[id] = true
	}
	if len(measures) < 1 || len(measures) > MaxPanoramaMetricMeasures {
		return MetricChartDisplay{}, InvalidMetricChartDisplay("请选择 1 至 8 个图表度量")
	}

	if err := validateMetricChartDisplayType(display, dimensionCount); err != nil {
		return MetricChartDisplay{}, err
	}
	if display.TopN < 0 || display.TopN > MaxPanoramaMetricBuckets || (display.TopN > 0 && len(dimensions) == 0) {
		return MetricChartDisplay{}, InvalidMetricChartDisplay("有分组的图表可设置 1 至 200 的 TopN")
	}
	if display.Sort != nil {
		sort := display.Sort
		switch {
		case sort.Direction != "asc" && sort.Direction != "desc", display.Type == "indicator":
			return MetricChartDisplay{}, InvalidMetricChartDisplay("图表排序须使用有效的升序或降序")
		case sort.Dimension != nil && sort.MeasureID == "" && dimensions[*sort.Dimension]:
		case sort.Dimension == nil && measures[sort.MeasureID]:
		default:
			return MetricChartDisplay{}, InvalidMetricChartDisplay("图表排序须选择一个已显示的维度或度量")
		}
	}
	return display, nil
}

func validateMetricChartDisplayType(display MetricChartDisplay, queryDimensionCount int) error {
	if display.Type != "pivot" && display.Pivot != nil {
		return InvalidMetricChartDisplay("只有透视表可以配置行和列维度")
	}
	dimensions, measures := len(display.Dimensions), len(display.MeasureIDs)
	switch display.Type {
	case "bar", "line", "horizontal_bar", "area":
		if dimensions != queryDimensionCount || dimensions < 1 || dimensions > 2 {
			return InvalidMetricChartDisplay("柱状图、条形图、折线图和面积图须显示查询的全部维度，查询须按 1 至 2 个维度分组")
		}
	case "donut", "funnel":
		if dimensions != 1 || queryDimensionCount != 1 || measures != 1 {
			return InvalidMetricChartDisplay("环形图和漏斗图须使用一个查询分组维度并显示一个度量")
		}
	case "indicator":
		if queryDimensionCount != 0 || measures != 1 {
			return InvalidMetricChartDisplay("指标卡须使用无分组查询并选择一个度量")
		}
	case "table":
		if dimensions > MaxPanoramaMetricDimensions {
			return InvalidMetricChartDisplay("表格最多显示 4 个分组维度")
		}
	case "pivot":
		if dimensions != queryDimensionCount || !ValidMetricChartPivotAxes(display.Pivot, queryDimensionCount) {
			return InvalidMetricChartDisplay("透视表须用不重叠的行和列轴覆盖全部查询维度")
		}
	default:
		return InvalidMetricChartDisplay("请选择有效的指标图表类型")
	}
	return nil
}

func ValidMetricChartPivotAxes(pivot *MetricChartPivot, dimensionCount int) bool {
	if pivot == nil || len(pivot.RowDimensions) == 0 || len(pivot.ColumnDimensions) == 0 ||
		len(pivot.RowDimensions)+len(pivot.ColumnDimensions) != dimensionCount || dimensionCount > MaxPanoramaMetricDimensions {
		return false
	}
	seen := make([]bool, dimensionCount)
	for _, axis := range [][]int{pivot.RowDimensions, pivot.ColumnDimensions} {
		for _, dimension := range axis {
			if dimension < 0 || dimension >= dimensionCount || seen[dimension] {
				return false
			}
			seen[dimension] = true
		}
	}
	return true
}

func ValidateMetricChartRef(ref MetricChartRef) error {
	if viewscontract.ValidMetricChartID(ref.ChartID) {
		switch ref.Kind {
		case MetricChartPanoramaViewOwner:
			if configIdentifier.MatchString(ref.ViewID) && ref.ProjectID == "" && ref.BoardID == "" && ref.RecordID == "" {
				return nil
			}
		case MetricChartProjectViewOwner:
			if configIdentifier.MatchString(ref.ViewID) && configIdentifier.MatchString(ref.ProjectID) && ref.BoardID == "" && ref.RecordID == "" {
				return nil
			}
		case MetricChartBoardOwner:
			if viewscontract.ValidMetricBoardID(ref.BoardID) && ref.ProjectID == "" && ref.ViewID == "" && ref.RecordID == "" {
				return nil
			}
		case MetricChartDetailOwner:
			if workitemcontract.ValidWorkItemID(ref.RecordID) && configIdentifier.MatchString(ref.ProjectID) && ref.ViewID == "" && ref.BoardID == "" {
				return nil
			}
		}
	}
	return invalid("invalid_metric_chart_ref", "请选择有效的图表及其归属")
}

func NormalizeMetricChartUpdateMode(mode string) (string, error) {
	switch mode {
	case "", MetricChartLiveMode:
		return MetricChartLiveMode, nil
	case MetricChartSnapshotMode:
		return MetricChartSnapshotMode, nil
	default:
		return "", invalid("invalid_metric_chart_update_mode", "图表更新方式须为实时或快照")
	}
}

func NormalizeProjectDetailMetricCharts(charts []ProjectDetailMetricChart) ([]ProjectDetailMetricChart, error) {
	if len(charts) > MaxProjectDetailMetricCharts {
		return nil, invalid("invalid_project_detail_metric_chart", "每个工作项类型最多配置 50 张详情图表")
	}
	if len(charts) == 0 {
		return nil, nil
	}
	charts = slices.Clone(charts)
	keys := make(map[string]bool, len(charts))
	for i := range charts {
		chart := &charts[i]
		chart.Name = strings.TrimSpace(chart.Name)
		if !configIdentifier.MatchString(chart.Key) || keys[chart.Key] || !configText(chart.Name, 120) {
			return nil, invalid("invalid_project_detail_metric_chart", "详情图表须使用有效且不重复的键和 1 至 120 字的名称")
		}
		keys[chart.Key] = true
		if err := validateProjectDetailMetricSourceShape(chart.Source); err != nil {
			return nil, err
		}
		query, err := NormalizePanoramaMetricQuery(chart.Query)
		if err != nil {
			return nil, err
		}
		if query.Object != "" {
			return nil, invalid("invalid_project_detail_metric_chart", "详情图表只能统计所选范围的工作项记录")
		}
		display, err := NormalizeMetricChartDisplay(chart.Display, query)
		if err != nil {
			return nil, err
		}
		chart.Query, chart.Display = query, display
		chart.UpdateMode, err = NormalizeMetricChartUpdateMode(chart.UpdateMode)
		if err != nil {
			return nil, err
		}
	}
	return charts, nil
}

func validateProjectDetailMetricSourceShape(source ProjectDetailMetricSource) error {
	optionalType := source.TypeID == "" || configIdentifier.MatchString(source.TypeID)
	switch source.Kind {
	case ProjectDetailMetricHierarchyChildren:
		if optionalType && source.RelationID == "" && source.Direction == "" && source.WorkflowID == "" && source.NodeID == "" {
			return nil
		}
	case ProjectDetailMetricRelation:
		if source.TypeID == "" && configIdentifier.MatchString(source.RelationID) &&
			(source.Direction == "forward" || source.Direction == "reverse") && source.WorkflowID == "" && source.NodeID == "" {
			return nil
		}
	case ProjectDetailMetricNodeSubtasks:
		if optionalType && configIdentifier.MatchString(source.WorkflowID) && configIdentifier.MatchString(source.NodeID) &&
			source.RelationID == "" && source.Direction == "" {
			return nil
		}
	}
	return invalid("invalid_project_detail_metric_source", "详情图表须选择直接子项、关联关系及方向，或所属流程的节点子任务")
}

func ProjectDetailMetricSourceTypeIDs(definition ProjectDefinition, anchorType ProjectWorkItemType, source ProjectDetailMetricSource) ([]string, error) {
	if err := validateProjectDetailMetricSourceShape(source); err != nil {
		return nil, err
	}
	types := indexBy(definition.Types, func(kind ProjectWorkItemType) string { return kind.ID })
	switch source.Kind {
	case ProjectDetailMetricHierarchyChildren:
		if source.TypeID != "" {
			if _, ok := types[source.TypeID]; !ok {
				return nil, invalid("invalid_project_detail_metric_source", "请选择已定义的子工作项类型")
			}
			return []string{source.TypeID}, nil
		}
		children := make(map[string]bool)
		for _, relation := range definition.Relations {
			if relation.Hierarchy && relation.SourceTypeID == anchorType.ID {
				if _, ok := types[relation.TargetTypeID]; ok {
					children[relation.TargetTypeID] = true
				}
			}
		}
		return slices.Sorted(maps.Keys(children)), nil
	case ProjectDetailMetricRelation:
		for _, relation := range definition.Relations {
			if relation.ID != source.RelationID {
				continue
			}
			from, to := relation.SourceTypeID, relation.TargetTypeID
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
		return nil, invalid("invalid_project_detail_metric_source", "关联关系及方向须由当前工作项类型指向已定义的工作项类型")
	case ProjectDetailMetricNodeSubtasks:
		if !projectDetailMetricTaskNodeExists(definition.Workflows, anchorType.WorkflowIDs, source.WorkflowID, source.NodeID) {
			return nil, invalid("invalid_project_detail_metric_source", "节点须属于当前工作项类型已绑定的流程，且不可自动完成")
		}
		if source.TypeID != "" {
			if !types[source.TypeID].IsTask {
				return nil, invalid("invalid_project_detail_metric_source", "请选择已定义的任务类型")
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
		return nil, invalid("invalid_project_detail_metric_source", "度量图表的数据源无效")
	}
}

func projectDetailMetricTaskNodeExists(workflows []ProjectWorkflow, bound []string, workflowID, nodeID string) bool {
	if !slices.Contains(bound, workflowID) {
		return false
	}
	for _, workflow := range workflows {
		if workflow.ID == workflowID && workflow.NodeFlow != nil {
			return slices.ContainsFunc(workflow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
				return node.ID == nodeID && node.Completion != AutomaticNodeCompletion
			})
		}
	}
	return false
}

func ValidatePublishedProjectDetailMetricChart(definition ProjectDefinition, anchorType ProjectWorkItemType, chart ProjectDetailMetricChart) error {
	targets, err := ProjectDetailMetricSourceTypeIDs(definition, anchorType, chart.Source)
	if err != nil {
		return err
	}
	requested := PanoramaMetricColumnIDs(chart.Query)
	if len(requested) != 0 && ((chart.Source.TypeID == "" && chart.Source.Kind != ProjectDetailMetricRelation) || len(targets) != 1) {
		return invalid("invalid_project_detail_metric_field", "使用字段的详情图表须选择一个确定的来源工作项类型")
	}
	kinds := make(map[string]string, len(requested))
	if len(requested) != 0 {
		fields := indexBy(definition.Fields, func(field ProjectField) string { return field.ID })
		for _, kind := range definition.Types {
			if kind.ID != targets[0] {
				continue
			}
			for _, binding := range kind.FieldBindings {
				if field, ok := fields[binding.FieldID]; ok && slices.Contains(requested, binding.FieldID) {
					kinds[field.ID] = PanoramaFieldKind(binding.AsProjectField(field))
				}
			}
			break
		}
	}
	if _, _, err := ResolvePanoramaMetricColumns(chart.Query, kinds); err != nil {
		return invalid("invalid_project_detail_metric_field", "详情图表的分组、统计和筛选须引用来源类型支持的已绑定字段")
	}
	return nil
}

func PanoramaFieldKind(field Field) string {
	if field.Formula != nil {
		return "formula:" + field.Formula.ResultKind
	}
	return field.Kind
}

func WorkCalendarDayNumber(day time.Time) int64 {
	year, month, date := day.Date()
	return time.Date(year, month, date, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

func PanoramaMetricAllocationDates(start, end string) (int64, int64, bool) {
	from, fromErr := time.Parse(time.DateOnly, start)
	until, untilErr := time.Parse(time.DateOnly, end)
	if fromErr != nil || untilErr != nil || from.Year() < 1 || until.Year() < 1 || from.After(until) ||
		from.Format(time.DateOnly) != start || until.Format(time.DateOnly) != end {
		return 0, 0, false
	}
	return WorkCalendarDayNumber(from), WorkCalendarDayNumber(until), true
}

func InvalidPanoramaOperationColumn() error {
	return invalid("invalid_panorama_view_column", "聚合列不存在或当前不支持筛选、排序和分组")
}

type PanoramaOperationColumn struct {
	Alias string
	Kind  string
}

func (column PanoramaOperationColumn) SQLType() string {
	switch column.Kind {
	case "number", "percentage":
		return "numeric"
	case "boolean":
		return "boolean"
	default:
		return "text"
	}
}

func (column PanoramaOperationColumn) Operand(bind func(any) string, value string) string {
	switch column.SQLType() {
	case "text":
		return bind(value) + `::text COLLATE "C"`
	default:
		return bind(value) + "::text::" + column.SQLType()
	}
}

func PanoramaOperationColumns(ids []string, kinds map[string]string) (map[string]PanoramaOperationColumn, error) {
	columns := make(map[string]PanoramaOperationColumn, len(ids))
	for i, id := range ids {
		kind := kinds[id]
		if kind == "" {
			return nil, InvalidPanoramaOperationColumn()
		}
		columns[id] = PanoramaOperationColumn{Alias: "column_" + strconv.Itoa(i), Kind: kind}
	}
	return columns, nil
}

func PanoramaOperationFilter(filter RecordQueryFilter, columns map[string]PanoramaOperationColumn, bind func(any) string) (string, error) {
	if filter.All != nil || filter.Any != nil {
		children, join := filter.All, " AND "
		if filter.Any != nil {
			children, join = filter.Any, " OR "
		}
		predicates := make([]string, 0, len(children))
		for _, child := range children {
			predicate, err := PanoramaOperationFilter(child, columns, bind)
			if err != nil {
				return "", err
			}
			predicates = append(predicates, predicate)
		}
		return "(" + strings.Join(predicates, join) + ")", nil
	}
	column := columns[filter.FieldID]
	value := "mapped." + column.Alias
	switch filter.Operator {
	case "is_empty":
		return value + " IS NULL", nil
	case "is_set":
		return value + " IS NOT NULL", nil
	}
	kind := column.Kind
	if kind == "select" {
		if filter.Operator != "eq" && filter.Operator != "ne" {
			return "", invalidRecordFilter("单选聚合列按选项名称比较，支持等于和不等于")
		}
		kind = "text"
	}
	_, operand, err := RecordFilterOperand(filter, RecordFilterField{Kind: kind})
	if err != nil {
		return "", err
	}
	if filter.Operator == "contains" {
		return "strpos(lower(" + value + ` COLLATE "default"), lower(` + bind(operand) + "::text)) > 0", nil
	}
	operator := map[string]string{"eq": "=", "ne": "<>", "lt": "<", "lte": "<=", "gt": ">", "gte": ">="}[filter.Operator]
	if column.SQLType() == "text" && (filter.Operator == "eq" || filter.Operator == "ne") {
		if err := json.Unmarshal(filter.Value, &operand); err != nil {
			return "", invalidRecordFilter("筛选比较值须为文本")
		}
	}
	return value + " " + operator + " (" + column.Operand(bind, operand) + ")", nil
}

func NormalizePanoramaMetricQuery(input PanoramaMetricQueryInput) (PanoramaMetricQueryInput, error) {
	input, err := NormalizePanoramaMetricQueryShape(input)
	if err != nil {
		return PanoramaMetricQueryInput{}, err
	}
	if _, err := kernelformula.OrderPanoramaMetricFormulas(input.Measures); err != nil {
		return PanoramaMetricQueryInput{}, err
	}
	return input, nil
}

func NormalizePanoramaMetricQueryShape(input PanoramaMetricQueryInput) (PanoramaMetricQueryInput, error) {
	switch input.Object {
	case "", "work_item":
		input.Object = ""
	case PanoramaMetricObjectNode, PanoramaMetricObjectSubtask, PanoramaMetricObjectNodePersonalPlan, PanoramaMetricObjectNodePersonalWorkload, PanoramaMetricObjectNodeTeamWorkload,
		PanoramaMetricObjectNodeContributor, PanoramaMetricObjectSubtaskContributor,
		PanoramaMetricObjectWorkItemPersonalWorkload, PanoramaMetricObjectWorkItemTeamWorkload:
	default:
		return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "请选择有效的工作项、节点、子任务、个人排期、个人工作量或贡献人指标对象")
	}
	if input.IncludeDirectSubtasks && !PanoramaMetricIsWorkItemWorkload(input.Object) {
		return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "仅工作项个人或团队工作量可纳入直接子任务")
	}
	if input.TeamIDs != nil {
		if !PanoramaMetricIsTeamWorkload(input.Object) || len(input.TeamIDs) == 0 || !validDefinitionIDs(input.TeamIDs, MaxPanoramaMetricTeams) ||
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
	if err := NormalizeRecordQuery(&query); err != nil {
		return PanoramaMetricQueryInput{}, err
	}
	input.Search, input.Filter = query.Search, query.Filter
	if input.Dimensions != nil && (input.Dimension != nil || len(input.Dimensions) < 1 || len(input.Dimensions) > MaxPanoramaMetricDimensions) {
		return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "请使用单个分组维度，或单独选择 1 至 4 个有序分组维度")
	}
	dimensions := MetricDimensions(input)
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
	if len(input.Measures) < 1 || len(input.Measures) > MaxPanoramaMetricMeasures {
		return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "请选择 1 至 8 个指标")
	}
	input.Measures = slices.Clone(input.Measures)
	seen := make(map[string]bool, len(input.Measures))
	for i, measure := range input.Measures {
		if !configIdentifier.MatchString(measure.ID) || seen[measure.ID] {
			return PanoramaMetricQueryInput{}, invalid("invalid_panorama_metric_query", "指标须使用不同且有效的标识")
		}
		seen[measure.ID] = true
		if measure.Operation == kernelformula.PanoramaMetricFormulaOperation {
			formula, err := kernelformula.NormalizePanoramaMetricFormula(measure)
			if err != nil {
				return PanoramaMetricQueryInput{}, err
			}
			input.Measures[i].Formula = formula
			continue
		}
		if measure.Formula != nil {
			return PanoramaMetricQueryInput{}, kernelformula.InvalidPanoramaMetricFormula("只有公式指标可以提供公式")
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
		filter, err := NormalizeRecordQueryFilter(measure.Filter)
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
	if object != PanoramaMetricObjectNode && object != PanoramaMetricObjectSubtask && !PanoramaMetricUsesMemberSchedule(object) {
		return PanoramaMetricDateRange{}, invalid("invalid_panorama_metric_date_range", "日期区间仅用于流程节点、子任务、节点个人排期或个人工作量的工时分摊")
	}
	if validPanoramaMetricDateSpan(dateRange) {
		return dateRange, nil
	}
	return PanoramaMetricDateRange{}, invalid("invalid_panorama_metric_date_range", "请输入有效的起止日期，区间须按先后顺序且最多包含 3660 天")
}

func normalizePanoramaMetricActualDateRange(input PanoramaMetricQueryInput, dateRange PanoramaMetricDateRange) (PanoramaMetricDateRange, error) {
	regularActualTime := (input.Object == PanoramaMetricObjectNode || input.Object == PanoramaMetricObjectSubtask) &&
		slices.Contains(PanoramaMetricColumnIDs(input), PanoramaMetricActualMinutes)
	if !regularActualTime && !PanoramaMetricByContributor(input.Object) {
		return PanoramaMetricDateRange{}, invalid("invalid_panorama_metric_actual_date_range", "实际工时日期区间仅用于贡献人指标，或引用实际分钟数的节点和子任务指标")
	}
	if !validPanoramaMetricDateSpan(dateRange) {
		return PanoramaMetricDateRange{}, invalid("invalid_panorama_metric_actual_date_range", "实际工时起止日期须有效并按先后顺序填写，最多包含 3660 天")
	}
	return dateRange, nil
}

func PanoramaMetricByContributor(object string) bool {
	return object == PanoramaMetricObjectNodeContributor || object == PanoramaMetricObjectSubtaskContributor
}

func PanoramaMetricUsesMemberSchedule(object string) bool {
	return object == PanoramaMetricObjectNodePersonalPlan || panoramaMetricIsNodeWorkload(object) || PanoramaMetricIsWorkItemWorkload(object)
}

func panoramaMetricIsNodeWorkload(object string) bool {
	return object == PanoramaMetricObjectNodePersonalWorkload || object == PanoramaMetricObjectNodeTeamWorkload
}

func PanoramaMetricIsWorkItemWorkload(object string) bool {
	return object == PanoramaMetricObjectWorkItemPersonalWorkload || object == PanoramaMetricObjectWorkItemTeamWorkload
}

func PanoramaMetricIsTeamWorkload(object string) bool {
	return object == PanoramaMetricObjectNodeTeamWorkload || object == PanoramaMetricObjectWorkItemTeamWorkload
}

func validPanoramaMetricDateSpan(dateRange PanoramaMetricDateRange) bool {
	start, end, valid := PanoramaMetricAllocationDates(dateRange.StartDate, dateRange.EndDate)
	return valid && end-start+1 <= MaxPanoramaMetricAllocationDays
}

func MetricDimensions(input PanoramaMetricQueryInput) []PanoramaMetricDimension {
	if input.Dimension != nil {
		return []PanoramaMetricDimension{*input.Dimension}
	}
	return input.Dimensions
}

func PanoramaMetricColumnIDs(input PanoramaMetricQueryInput) []string {
	var ids []string
	if input.Filter != nil {
		ids = CollectRecordFilterFields(*input.Filter, nil)
	}
	for _, dimension := range MetricDimensions(input) {
		if dimension.Kind == "column" && !slices.Contains(ids, dimension.ColumnID) {
			ids = append(ids, dimension.ColumnID)
		}
	}
	for _, measure := range input.Measures {
		if measure.Filter != nil {
			ids = CollectRecordFilterFields(*measure.Filter, ids)
		}
		if measure.ColumnID != "" && !slices.Contains(ids, measure.ColumnID) {
			ids = append(ids, measure.ColumnID)
		}
	}
	return ids
}

func ResolvePanoramaMetricColumns(input PanoramaMetricQueryInput, kinds map[string]string) ([]string, map[string]PanoramaOperationColumn, error) {
	ids := PanoramaMetricColumnIDs(input)
	for _, measure := range input.Measures {
		if measure.ColumnID == "" {
			continue
		}
		if kind := kinds[measure.ColumnID]; kind != "number" && kind != "percentage" {
			return nil, nil, invalid("invalid_panorama_view_column", "数值指标须使用当前可用于聚合的数字或百分比列")
		}
	}
	columns, err := PanoramaOperationColumns(ids, kinds)
	if err != nil {
		return nil, nil, err
	}
	validateOperand := func(any) string { return "$1" }
	if _, err := PanoramaMetricFilter(input.Filter, columns, validateOperand); err != nil {
		return nil, nil, err
	}
	for _, measure := range input.Measures {
		if _, err := PanoramaMetricFilter(measure.Filter, columns, validateOperand); err != nil {
			return nil, nil, err
		}
	}
	return ids, columns, nil
}

func PanoramaMetricFilter(filter *RecordQueryFilter, columns map[string]PanoramaOperationColumn, bind func(any) string) (string, error) {
	if filter == nil {
		return "", nil
	}
	return PanoramaOperationFilter(*filter, columns, bind)
}
