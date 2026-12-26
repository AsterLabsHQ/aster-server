package configengine

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	ViewScopeCondition = "condition"
	ViewScopeFixed     = "fixed"

	ProjectViewModeTree        = "tree"
	ProjectViewCriteriaReaders = "view_readers"
	ProjectViewCriteriaAdmins  = "project_administrators"

	MaxProjectViewScheduleAssignees = 100
	MaxBusinessLineFilterSelectors  = 40
	maxRelativeDate                 = 999

	RecordQueryCreatedDesc = "created_desc"
	RecordQueryCreatedAsc  = "created_asc"
	RecordQueryTitleAsc    = "title_asc"
	RecordQueryTitleDesc   = "title_desc"
)

type RecordQueryInput struct {
	TypeIDs               []string            `json:"typeIds,omitempty"`
	StatusIDs             []string            `json:"statusIds,omitempty"`
	Search                string              `json:"search,omitempty"`
	DisplayCode           string              `json:"displayCode,omitempty"`
	AssigneeID            string              `json:"assigneeId,omitempty"`
	BusinessLineID        string              `json:"businessLineId,omitempty"`
	BusinessLineFilter    *BusinessLineFilter `json:"businessLineFilter,omitempty"`
	HasNewWorkflowVersion *bool               `json:"hasNewWorkflowVersion,omitempty"`
	ViewID                string              `json:"viewId,omitempty"`
	Filter                *RecordQueryFilter  `json:"filter,omitempty"`
	FieldIDs              *[]string           `json:"fieldIds,omitempty"`
	Sort                  string              `json:"sort,omitempty"`
	FormulaSort           *RecordFormulaSort  `json:"formulaSort,omitempty"`
	Limit                 int                 `json:"limit,omitempty"`
	Cursor                string              `json:"cursor,omitempty"`
}

func ParseRecordDisplayCode(code string) (prefix string, number int64, ok bool) {
	return validate.ParseRecordDisplayCode(code)
}

func NormalizeRecordQuerySearch(value string) (string, bool) {
	search := strings.TrimSpace(value)
	return search, utf8.ValidString(search) && utf8.RuneCountInString(search) <= 200 && !strings.ContainsRune(search, 0)
}

func NormalizeRecordQuery(input *RecordQueryInput) error {
	search, ok := NormalizeRecordQuerySearch(input.Search)
	if !ok {
		return invalid("invalid_record_query", "搜索词最多 200 字")
	}
	input.Search = search
	if input.DisplayCode != "" {
		if _, _, ok := ParseRecordDisplayCode(input.DisplayCode); !ok {
			return invalid("invalid_record_query", "展示编号须为大写前缀加正整数，例如 REQ-1042")
		}
	}
	for _, id := range []string{input.ViewID, input.AssigneeID, input.BusinessLineID} {
		if id != "" && !configIdentifier.MatchString(id) {
			return invalid("invalid_record_query", "查询标识无效")
		}
	}
	var err error
	input.TypeIDs, err = NormalizeRecordQueryIDs(input.TypeIDs, 80)
	if err != nil {
		return err
	}
	input.StatusIDs, err = NormalizeRecordQueryIDs(input.StatusIDs, 80)
	if err != nil {
		return err
	}
	input.BusinessLineFilter, err = NormalizeBusinessLineFilter(input.BusinessLineFilter)
	if err != nil {
		return err
	}
	if input.FieldIDs != nil {
		fields, err := NormalizeRecordQueryIDs(*input.FieldIDs, 84)
		if err != nil {
			return err
		}
		if fields == nil {
			fields = []string{}
		}
		input.FieldIDs = &fields
	}
	if input.FormulaSort != nil && input.Sort != "" {
		return invalid("invalid_record_query", "公式排序和常规排序须单独使用")
	}
	if err := NormalizeRecordFormulaSort(input.FormulaSort); err != nil {
		return err
	}
	switch input.Sort {
	case "":
		if input.ViewID == "" && input.FormulaSort == nil {
			input.Sort = RecordQueryCreatedDesc
		}
	case RecordQueryCreatedDesc, RecordQueryCreatedAsc, RecordQueryTitleAsc, RecordQueryTitleDesc:
	default:
		return invalid("invalid_record_query", "查询排序无效")
	}
	if input.Limit == 0 {
		input.Limit = 50
	}
	if input.Limit < 1 || input.Limit > 100 {
		return invalid("invalid_record_query", "每页须查询 1 至 100 条工作项")
	}
	input.Filter, err = NormalizeRecordQueryFilter(input.Filter)
	return err
}

func NormalizeRecordFormulaSort(sort *RecordFormulaSort) error {
	if sort != nil && (!configIdentifier.MatchString(sort.FieldID) || (sort.Direction != "asc" && sort.Direction != "desc")) {
		return invalid("invalid_record_query", "公式排序须指定有效字段和方向")
	}
	return nil
}

const maxRecordFieldSorts = 3

// NormalizeRecordFieldSorts checks the shape of the ordering keys. An empty
// list means that no ordering was chosen.
func NormalizeRecordFieldSorts(sorts []RecordFieldSort) ([]RecordFieldSort, error) {
	if len(sorts) == 0 {
		return nil, nil
	}
	if len(sorts) > maxRecordFieldSorts {
		return nil, invalid("invalid_record_query", "最多按 3 个字段排序")
	}
	seen := make(map[RecordFieldSort]bool, len(sorts))
	for _, sort := range sorts {
		valid := configIdentifier.MatchString(sort.FieldID) && sort.Property == ""
		if sort.FieldID == "" {
			switch sort.Property {
			case "title", "number", "status", "created_at", "updated_at", "start_date", "due_date", "manual":
				valid = true
			}
		}
		if !valid || (sort.Direction != "asc" && sort.Direction != "desc") {
			return nil, invalid("invalid_record_query", "排序须指定一个有效字段或内置属性，以及排序方向")
		}
		key := RecordFieldSort{FieldID: sort.FieldID, Property: sort.Property}
		if seen[key] {
			return nil, invalid("invalid_record_query", "同一字段只能排序一次")
		}
		seen[key] = true
	}
	return slices.Clone(sorts), nil
}

// RecordFieldSortFields lists the custom fields among the ordering keys.
func RecordFieldSortFields(sorts []RecordFieldSort) []string {
	var ids []string
	for _, sort := range sorts {
		if sort.FieldID != "" {
			ids = append(ids, sort.FieldID)
		}
	}
	return ids
}

// ValidateRecordFieldSorts checks custom ordering keys against the fields of
// the single effective work item type.
func ValidateRecordFieldSorts(sorts []RecordFieldSort, fields map[string]RecordFilterField) error {
	for _, id := range RecordFieldSortFields(sorts) {
		field := fields[id]
		valid := false
		switch field.Kind {
		case "text", "url", "number", "percentage", "date", "date_range", "boolean", "select", "member":
			valid = !field.Formula
		}
		if !valid {
			return invalid("invalid_record_field_sort", "排序字段须属于当前工作项类型，并且支持排序")
		}
	}
	return nil
}

// NormalizeViewFieldSorts checks the saved ordering keys of a view before its
// fields are known.
func NormalizeViewFieldSorts(input ViewInput) ([]RecordFieldSort, error) {
	if len(input.FieldSorts) == 0 {
		return nil, nil
	}
	if input.FormulaSort != nil {
		return nil, invalid("invalid_record_query", "公式排序和字段排序须单独使用")
	}
	if input.Mode == ProjectViewModeTree {
		return nil, invalid("invalid_tree_view_settings", "树形视图须使用各层级的排序设置")
	}
	if input.TypeID == "" && len(RecordFieldSortFields(input.FieldSorts)) != 0 {
		return nil, invalid("record_field_sort_requires_type", "按字段排序时请为视图选择一个工作项类型")
	}
	return NormalizeRecordFieldSorts(input.FieldSorts)
}

func NormalizeRecordQueryIDs(input []string, maxItems int) ([]string, error) {
	if len(input) > maxItems {
		return nil, invalid("invalid_record_query", "查询的类型、状态或字段数量超出限制")
	}
	if len(input) == 0 {
		return nil, nil
	}
	for _, id := range input {
		if !configIdentifier.MatchString(id) {
			return nil, invalid("invalid_record_query", "查询标识无效")
		}
	}
	ids := slices.Clone(input)
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func NormalizeBusinessLineFilter(input *BusinessLineFilter) (*BusinessLineFilter, error) {
	if input == nil {
		return nil, nil
	}
	lineIDs, err := NormalizeRecordQueryIDs(input.LineIDs, MaxBusinessLineFilterSelectors)
	if err != nil {
		return nil, invalid("invalid_business_line_filter", "请选择至多 40 条有效的业务线")
	}
	keys, err := NormalizeRecordQueryIDs(input.RoutingKeys, MaxBusinessLineFilterSelectors)
	if err != nil {
		return nil, invalid("invalid_business_line_filter", "请选择至多 40 个有效的路由键")
	}
	hasSelectors := len(lineIDs) != 0 || len(keys) != 0
	if len(lineIDs) != 0 && len(keys) != 0 || !hasSelectors && (!input.IncludeUnassigned || input.IncludeDescendants) {
		return nil, invalid("invalid_business_line_filter", "业务线条件须使用业务线或路由键，或仅选择未分配")
	}
	return &BusinessLineFilter{
		LineIDs: lineIDs, RoutingKeys: keys, IncludeDescendants: input.IncludeDescendants, IncludeUnassigned: input.IncludeUnassigned,
	}, nil
}

func invalidRecordFilter(message string) error { return invalid("invalid_record_filter", message) }

func NormalizeRecordQueryFilter(input *RecordQueryFilter) (*RecordQueryFilter, error) {
	return NormalizeRecordQueryFilterWithAnchor(input, false)
}

// NormalizeBasicRecordQueryFilter also rejects the operators that only the shared
// record filter SQL evaluates. Detail forms, metric measures and panorama column
// filters compare mapped values with their own SQL.
func NormalizeBasicRecordQueryFilter(input *RecordQueryFilter) (*RecordQueryFilter, error) {
	if err := requireBasicRecordFilter(input); err != nil {
		return nil, err
	}
	return NormalizeRecordQueryFilterForRead(input)
}

func requireBasicRecordFilter(filter *RecordQueryFilter) error {
	if filter == nil {
		return nil
	}
	for _, group := range [][]RecordQueryFilter{filter.All, filter.Any} {
		for i := range group {
			if err := requireBasicRecordFilter(&group[i]); err != nil {
				return err
			}
		}
	}
	switch filter.Operator {
	case "any_of", "none_of", "all_of", "not_contains", "within":
		return invalidRecordFilter("此处不支持该筛选运算符")
	}
	if filter.IncludeCurrentMember || filter.RelativeDate != nil {
		return invalidRecordFilter("此处不支持当前成员和相对日期条件")
	}
	if filter.Property != "" || filter.Part != "" {
		return invalidRecordFilter("此处不支持内置属性条件，也不支持单独比较日期范围的开始或结束")
	}
	return nil
}

// NormalizeRecordQueryFilterForRead validates a work-item, saved-view, or
// panorama query. Query filters reject anchors with the read API's error code.
func NormalizeRecordQueryFilterForRead(input *RecordQueryFilter) (*RecordQueryFilter, error) {
	return normalizeRecordQueryFilter(input, false, func() error {
		return invalid("invalid_related_view_filter", "关联视图锚点筛选条件无效")
	})
}

func NormalizeRecordQueryFilterWithAnchor(input *RecordQueryFilter, allowAnchor bool) (*RecordQueryFilter, error) {
	return normalizeRecordQueryFilter(input, allowAnchor, invalidRelatedViewAnchorOperand)
}

func normalizeRecordQueryFilter(input *RecordQueryFilter, allowAnchor bool, anchorError func() error) (*RecordQueryFilter, error) {
	if input == nil {
		return nil, nil
	}
	nodes := 0
	result, err := normalizeRecordFilterNode(*input, 1, &nodes, allowAnchor, anchorError)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func normalizeRecordFilterNode(input RecordQueryFilter, depth int, nodes *int, allowAnchor bool, anchorError func() error) (RecordQueryFilter, error) {
	(*nodes)++
	if depth > 4 || *nodes > viewsmodel.MaxRecordFilterNodes {
		return RecordQueryFilter{}, invalidRecordFilter("筛选条件最多 4 层、64 个节点")
	}
	if input.All != nil || input.Any != nil {
		if (input.All != nil && input.Any != nil) || input.FieldID != "" || input.Property != "" || input.Part != "" || input.Operator != "" || input.Value != nil || input.AnchorFieldID != "" ||
			input.IncludeCurrentMember || input.RelativeDate != nil {
			return RecordQueryFilter{}, invalidRecordFilter("每个筛选节点只能是一个条件组或字段条件")
		}
		children, target := input.All, &input.All
		if input.Any != nil {
			children, target = input.Any, &input.Any
		}
		if len(children) == 0 || len(children) > viewsmodel.MaxRecordFilterNodes-*nodes {
			return RecordQueryFilter{}, invalidRecordFilter("筛选条件组不能为空或超出节点数量上限")
		}
		group := make([]RecordQueryFilter, len(children))
		for i, child := range children {
			var err error
			group[i], err = normalizeRecordFilterNode(child, depth+1, nodes, allowAnchor, anchorError)
			if err != nil {
				return RecordQueryFilter{}, err
			}
		}
		*target = group
		return input, nil
	}
	if input.Property != "" {
		if _, ok := recordFilterProperty(input.Property); !ok || input.FieldID != "" || input.Part != "" || input.AnchorFieldID != "" {
			return RecordQueryFilter{}, invalidRecordFilter("每个条件须指定一个字段或一个有效的内置属性")
		}
		if input.Property == "state" && input.Operator != "any_of" && input.Operator != "none_of" {
			return RecordQueryFilter{}, invalidRecordFilter("工作项状态条件须使用属于任一或都不属于")
		}
		if input.Property == "sprint" {
			switch input.Operator {
			case "any_of", "none_of", "is_empty", "is_set":
			default:
				return RecordQueryFilter{}, invalidRecordFilter("迭代条件须使用属于任一、都不属于、为空或有值")
			}
			if input.IncludeCurrentMember {
				return RecordQueryFilter{}, invalidRecordFilter("迭代条件不支持当前成员")
			}
		}
	} else if !configIdentifier.MatchString(input.FieldID) {
		return RecordQueryFilter{}, invalidRecordFilter("字段筛选条件需要有效的字段标识")
	}
	if input.Part != "" && (input.Part != "start" && input.Part != "end" || input.AnchorFieldID != "") {
		return RecordQueryFilter{}, invalidRecordFilter("日期范围只能单独比较 start 或 end")
	}
	if input.AnchorFieldID != "" {
		if !allowAnchor || input.IncludeCurrentMember || input.RelativeDate != nil ||
			!ValidRelatedViewAnchorOperand(input.AnchorFieldID, input.Operator, input.Value) {
			return RecordQueryFilter{}, anchorError()
		}
		return input, nil
	}
	if err := checkDynamicOperand(input); err != nil {
		return RecordQueryFilter{}, err
	}
	switch input.Operator {
	case "is_empty", "is_set":
		if input.Value != nil {
			return RecordQueryFilter{}, invalidRecordFilter("为空和有值条件无需提供比较值")
		}
	case "eq", "ne", "lt", "lte", "gt", "gte", "contains", "not_contains", "any_of", "none_of", "all_of", "within":
		if input.Value == nil && (input.IncludeCurrentMember || input.RelativeDate != nil) {
			return input, nil
		}
		var err error
		input.Value, err = NormalizeRecordFilterValue(input.Value)
		if err != nil {
			return RecordQueryFilter{}, err
		}
		if input.Property == "sprint" {
			var items []string
			if json.Unmarshal(input.Value, &items) != nil || len(items) == 0 {
				return RecordQueryFilter{}, invalidRecordFilter("迭代条件至少需要一个有效的迭代标识或 active")
			}
			for _, item := range items {
				if item != "active" && !workitemmodel.ValidWorkItemID(item) {
					return RecordQueryFilter{}, invalidRecordFilter("迭代条件须使用有效的迭代标识或 active")
				}
			}
		}
	default:
		return RecordQueryFilter{}, invalidRecordFilter("筛选运算符不受支持")
	}
	return input, nil
}

func checkDynamicOperand(filter RecordQueryFilter) error {
	if filter.IncludeCurrentMember {
		switch filter.Operator {
		case "any_of", "none_of", "all_of":
		default:
			return invalidRecordFilter("当前成员只能用于属于任一、都不属于和包含全部条件")
		}
	}
	dates := filter.RelativeDate
	if dates == nil {
		return nil
	}
	switch filter.Operator {
	case "lt", "lte", "gt", "gte", "within":
	default:
		return invalidRecordFilter("相对日期只能用于日期的先后和区间条件")
	}
	if filter.Value != nil {
		return invalidRecordFilter("相对日期不能与比较值同时使用")
	}
	if dates.Unit != "day" && dates.Unit != "week" && dates.Unit != "month" {
		return invalidRecordFilter("相对日期的单位须为 day、week 或 month")
	}
	if dates.From > dates.To || dates.From < -maxRelativeDate || dates.To > maxRelativeDate {
		return invalidRecordFilter("相对日期须为 -999 至 999，且结束不早于开始")
	}
	return nil
}

func NormalizeRecordFilterValue(raw json.RawMessage) (json.RawMessage, error) {
	value := bytes.TrimSpace(raw)
	if !validate.ValidFieldJSON(value) {
		return nil, invalidRecordFilter("筛选比较值必须是有效的 JSON")
	}
	switch value[0] {
	case '"':
		var str string
		if err := json.Unmarshal(value, &str); err != nil || strings.ContainsRune(str, 0) {
			return nil, invalidRecordFilter("筛选文本值无效")
		}
		return json.Marshal(str)
	case 't', 'f':
		return bytes.Clone(value), nil
	case '[':
		var entries []*string
		if json.Unmarshal(value, &entries) != nil || len(entries) > 100 {
			return nil, invalidRecordFilter("多值筛选须使用最多 100 项的文本列表")
		}
		items := make([]string, 0, len(entries))
		for _, item := range entries {
			if item == nil || strings.ContainsRune(*item, 0) {
				return nil, invalidRecordFilter("多值筛选须使用有效文本")
			}
			items = append(items, *item)
		}
		return json.Marshal(items)
	case '{':
		dates, err := validate.ParseFieldDateRange(value)
		if err != nil {
			return nil, invalidRecordFilter("日期区间筛选需要有效的开始和结束日期")
		}
		return json.Marshal(dates)
	case 'n':
		return nil, invalidRecordFilter("筛选比较值不能为 null")
	default:
		return validate.NormalizeFilterNumberRaw(string(value))
	}
}

type RecordFilterField struct {
	Kind          string
	Formula       bool
	Options       []string
	OptionParents map[string]string
	MaxTagValues  int
	// AnyOption accepts IDs that are no longer among the options.
	AnyOption               bool
	Zone                    string
	SprintSourceRelationIDs []string
	SprintTargetRelationIDs []string
}

// Equality on a parent option includes descendants and cannot select one lane.
func (field RecordFilterField) ValidSwimlane() bool {
	return field.Kind == "select" && !field.Formula && len(field.OptionParents) == 0
}

type RecordFormulaQueryPredicateMode uint8

const (
	RecordFilterNative RecordFormulaQueryPredicateMode = iota
	RecordFilterCandidate
	RecordFilterComputed
)

// CollectRecordFilterFields lists the custom fields that a filter compares.
func CollectRecordFilterFields(filter RecordQueryFilter, fields []string) []string {
	for _, child := range filter.All {
		fields = CollectRecordFilterFields(child, fields)
	}
	for _, child := range filter.Any {
		fields = CollectRecordFilterFields(child, fields)
	}
	if filter.FieldID != "" && !slices.Contains(fields, filter.FieldID) {
		fields = append(fields, filter.FieldID)
	}
	return fields
}

func CloneRecordFilter(filter *RecordQueryFilter, rewriteField func(string) string) *RecordQueryFilter {
	if filter == nil {
		return nil
	}
	copied := *filter
	if rewriteField != nil {
		if copied.FieldID != "" {
			copied.FieldID = rewriteField(copied.FieldID)
		}
		if copied.AnchorFieldID != "" {
			copied.AnchorFieldID = rewriteField(copied.AnchorFieldID)
		}
	}
	copied.Value = slices.Clone(copied.Value)
	if copied.RelativeDate != nil {
		dates := *copied.RelativeDate
		copied.RelativeDate = &dates
	}
	copied.All = slices.Clone(copied.All)
	for i := range copied.All {
		copied.All[i] = *CloneRecordFilter(&copied.All[i], rewriteField)
	}
	copied.Any = slices.Clone(copied.Any)
	for i := range copied.Any {
		copied.Any[i] = *CloneRecordFilter(&copied.Any[i], rewriteField)
	}
	return &copied
}

// rewriteRecordFilterTypes gives the work item types of a cloned filter their
// IDs in another project.
func rewriteRecordFilterTypes(filter *RecordQueryFilter, rewrite func(string) string) {
	if filter == nil {
		return
	}
	for i := range filter.All {
		rewriteRecordFilterTypes(&filter.All[i], rewrite)
	}
	for i := range filter.Any {
		rewriteRecordFilterTypes(&filter.Any[i], rewrite)
	}
	if filter.Property != "type" {
		return
	}
	var id string
	var ids []string
	var value any
	switch {
	case json.Unmarshal(filter.Value, &id) == nil:
		value = rewrite(id)
	case json.Unmarshal(filter.Value, &ids) == nil:
		for i := range ids {
			ids[i] = rewrite(ids[i])
		}
		value = ids
	default:
		return
	}
	if raw, err := json.Marshal(value); err == nil {
		filter.Value = raw
	}
}

func RecordFilterOperand(filter RecordQueryFilter, field RecordFilterField) (kind, value string, err error) {
	if filter.IncludeCurrentMember || filter.RelativeDate != nil {
		return "", "", invalidRecordFilter("此处不支持当前成员和相对日期条件")
	}
	if filter.Property != "" || filter.Part != "" {
		return "", "", invalidRecordFilter("此处不支持内置属性条件，也不支持单独比较日期范围的开始或结束")
	}
	switch field.Kind {
	case "text", "rich_text", "select", "date", "url", "member":
		kind = "string"
	case "number", "boolean":
		kind = field.Kind
	case "percentage":
		kind = "number"
	case "multi_select", "multi_member", "tags":
		kind = "array"
	case AttachmentFieldKind:
		if filter.Operator == "is_empty" || filter.Operator == "is_set" {
			return "array", "", nil
		}
		return "", "", invalidRecordFilter("附件字段支持为空和有值条件")
	case CompoundFieldKind:
		if filter.Operator == "is_empty" || filter.Operator == "is_set" {
			return "array", "", nil
		}
		return "", "", invalidRecordFilter("复合字段支持为空和有值条件")
	case FormulaFieldKind:
		return "", "", invalidRecordFilter("公式字段目前不支持服务端筛选")
	case "date_range":
		kind = "object"
	default:
		return "", "", invalidRecordFilter("字段类型不支持筛选")
	}
	comparisonKind := field.Kind
	textOperand := false
	switch filter.Operator {
	case "is_empty", "is_set":
		return kind, "", nil
	case "any_of", "none_of", "all_of":
		switch field.Kind {
		case "select", "member":
			if filter.Operator == "all_of" {
				return "", "", invalidRecordFilter("包含全部条件只支持多值字段")
			}
			comparisonKind = "multi_" + field.Kind
		case "multi_select", "multi_member", "tags":
		default:
			return "", "", invalidRecordFilter("属于和包含全部条件只支持选项、成员和标签字段")
		}
		var items []string
		if json.Unmarshal(filter.Value, &items) != nil || len(items) == 0 {
			return "", "", invalidRecordFilter("属于和包含全部条件至少需要一个值")
		}
	case "within":
		if field.Kind != "date" && field.Kind != "date_range" {
			return "", "", invalidRecordFilter("日期区间条件只支持日期和日期区间字段")
		}
		comparisonKind = "date_range"
	case "contains", "not_contains":
		textOperand = true
		switch field.Kind {
		case "text", "url":
			comparisonKind = "text"
		case "rich_text":
			comparisonKind = "rich_text"
		case "multi_select":
			comparisonKind = "select"
		case "multi_member":
			comparisonKind = "member"
		case "tags":
			var label string
			if json.Unmarshal(filter.Value, &label) != nil || !validate.ValidTagLabel(label) {
				return "", "", invalidRecordFilter("标签包含条件须使用一个有效标签")
			}
			return kind, label, nil
		default:
			return "", "", invalidRecordFilter("包含条件只支持文本、网址和多值字段")
		}
	case "lt", "lte", "gt", "gte":
		if field.Kind != "number" && field.Kind != "percentage" && field.Kind != "date" {
			return "", "", invalidRecordFilter("大小比较只支持数字、百分比和日期字段")
		}
		textOperand = field.Kind == "date"
	case "eq", "ne":
	default:
		return "", "", invalidRecordFilter("筛选运算符不受支持")
	}
	if len(filter.Value) == 0 {
		return "", "", invalidRecordFilter("筛选比较值不能为空")
	}
	if field.AnyOption {
		comparisonKind = strings.Replace(comparisonKind, "select", "member", 1)
	}
	value = string(filter.Value)
	if comparisonKind == "number" {
		if value[0] != '-' && (value[0] < '0' || value[0] > '9') {
			return "", "", invalidRecordFilter("筛选比较值须为数字")
		}
	} else if comparisonKind == "tags" && field.MaxTagValues > 0 {
		tags, err := workitemmodel.ParseTagList(filter.Value)
		if err != nil || len(tags) > field.MaxTagValues {
			return "", "", invalidRecordFilter("筛选比较值与字段类型或当前选项不匹配")
		}
	} else {
		definition := Field{Kind: comparisonKind}
		for _, id := range field.Options {
			definition.Options = append(definition.Options, Option{ID: id})
		}
		if err := workitemmodel.ValidateSnapshotFieldValue(definition, filter.Value); err != nil {
			return "", "", invalidRecordFilter("筛选比较值与字段类型或当前选项不匹配")
		}
	}
	if textOperand {
		if err := json.Unmarshal(filter.Value, &value); err != nil {
			return "", "", invalidRecordFilter("筛选比较值须为文本或标识")
		}
	}
	return kind, value, nil
}

func NormalizeViewScope(input *ViewInput) error {
	switch input.Scope {
	case "", ViewScopeCondition:
		input.Scope = ""
	case ViewScopeFixed:
		if input.TypeID == "" {
			return invalid("invalid_fixed_view_type", "请为固定范围视图选择工作项类型")
		}
	default:
		return invalid("invalid_view_scope", "请选择条件范围或固定范围视图")
	}
	return nil
}

type StoredProjectViewSettings struct {
	ViewInput
	TreeBinding string `json:"treeBinding,omitempty"`
}

func MarshalProjectViewSettings(input ViewInput, treeBinding string) ([]byte, error) {
	return json.Marshal(StoredProjectViewSettings{ViewInput: input, TreeBinding: treeBinding})
}

func BindProjectTreeView(definition *ProjectDefinition, input ViewInput) (string, error) {
	if input.Mode != ProjectViewModeTree {
		return "", nil
	}
	_, binding, err := ProjectTreeViewDefinition(definition, input)
	return binding, err
}

func NormalizeProjectTreeViewSettings(settings *ProjectTreeViewSettings, rootFormulaSort *RecordFormulaSort) (*ProjectTreeViewSettings, error) {
	if settings == nil {
		return nil, nil
	}
	if !configIdentifier.MatchString(settings.TreeID) || settings.Depth < 1 || settings.Depth > MaxProjectHierarchyTreeLevels+1 {
		return nil, invalid("invalid_tree_view_settings", "树形视图须选择层级树并显示 1 至 10 层")
	}
	if !ValidProjectTreeViewSort(settings.RootSort, rootFormulaSort) {
		return nil, invalid("invalid_tree_view_sort", "根层的常规排序和公式排序只能选择一种")
	}
	if len(settings.Levels) > settings.Depth-1 {
		return nil, invalid("invalid_tree_view_level", "子层设置必须位于已选择的显示层级内")
	}
	result := *settings
	result.Levels = slices.Clone(settings.Levels)
	seen := make(map[int]bool, len(result.Levels))
	for i := range result.Levels {
		level := &result.Levels[i]
		if level.Level < 2 || level.Level > settings.Depth || seen[level.Level] {
			return nil, invalid("invalid_tree_view_level", "子层设置必须引用不重复的已显示子层")
		}
		seen[level.Level] = true
		if !ValidProjectTreeViewSort(level.Sort, level.FormulaSort) {
			return nil, invalid("invalid_tree_view_sort", "子层的常规排序和公式排序只能选择一种")
		}
		if err := NormalizeRecordFormulaSort(level.FormulaSort); err != nil {
			return nil, err
		}
		var err error
		level.Filter, err = NormalizeRecordQueryFilter(level.Filter)
		if err != nil {
			return nil, err
		}
		level.Columns, err = NormalizeProjectViewColumns(level.Columns)
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(result.Levels, func(left, right ProjectTreeViewLevel) int { return cmp.Compare(left.Level, right.Level) })
	return &result, nil
}

func ValidProjectTreeViewSort(sort string, formulaSort *RecordFormulaSort) bool {
	switch sort {
	case "":
		return true
	case RecordQueryCreatedDesc, RecordQueryCreatedAsc, RecordQueryTitleAsc, RecordQueryTitleDesc:
		return formulaSort == nil
	default:
		return false
	}
}

func ProjectTreeViewDefinition(definition *ProjectDefinition, input ViewInput) (ProjectHierarchyTree, string, error) {
	settings := input.Tree
	if definition == nil || settings == nil || input.Scope == ViewScopeFixed || settings.Depth < 1 {
		return ProjectHierarchyTree{}, "", invalid("invalid_tree_view_reference", "树形视图须使用条件范围并选择有效的层级树")
	}
	index := slices.IndexFunc(definition.HierarchyTrees, func(tree ProjectHierarchyTree) bool { return tree.ID == settings.TreeID })
	if index < 0 {
		return ProjectHierarchyTree{}, "", invalid("invalid_tree_view_reference", "所选层级树不存在")
	}
	tree := definition.HierarchyTrees[index]
	if tree.RootTypeID != input.TypeID || settings.Depth-1 > len(tree.Levels) {
		return ProjectHierarchyTree{}, "", invalid("invalid_tree_view_reference", "所选层级树须与视图根类型和显示深度相符")
	}
	tree.Levels = tree.Levels[:settings.Depth-1]
	binding, err := ProjectTreeBinding(tree)
	return tree, binding, err
}

// ProjectTreeBinding fingerprints a tree's selected levels for both saved-view
// writes and query validation.
func ProjectTreeBinding(tree ProjectHierarchyTree) (string, error) {
	encoded, err := json.Marshal(struct {
		ID, RootTypeID string
		Levels         []ProjectHierarchyTreeLevel
	}{tree.ID, tree.RootTypeID, sliceOrEmpty(tree.Levels)})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return base64.RawURLEncoding.EncodeToString(digest[:]), nil
}

func ResolveProjectTreeView(definition *ProjectDefinition, view SavedView) (ProjectHierarchyTree, error) {
	tree, binding, err := ProjectTreeViewDefinition(definition, view.ViewInput)
	if err != nil || binding != view.TreeBinding {
		return ProjectHierarchyTree{}, conflict("stale_tree_view", "视图使用的层级结构已变化，请重新配置")
	}
	return tree, nil
}

func IsStaleProjectTreeView(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Code == "stale_tree_view"
}

func ProjectTreeLevelType(tree ProjectHierarchyTree, number int) string {
	if number == 1 {
		return tree.RootTypeID
	}
	if number < 2 || number-2 >= len(tree.Levels) {
		return ""
	}
	return tree.Levels[number-2].TypeID
}

func RewriteProjectTreeViewSettings(settings *ProjectTreeViewSettings, rewrite func(kind, id string) string) *ProjectTreeViewSettings {
	if settings == nil {
		return nil
	}
	result := *settings
	if rewrite == nil {
		rewrite = func(_, id string) string { return id }
	}
	result.TreeID = rewrite(ProjectDefinitionHierarchyTree, result.TreeID)
	result.Levels = slices.Clone(settings.Levels)
	rewriteField := func(id string) string { return rewrite(ProjectDefinitionField, id) }
	for i := range result.Levels {
		level := &result.Levels[i]
		level.Filter = CloneRecordFilter(level.Filter, rewriteField)
		rewriteRecordFilterTypes(level.Filter, func(id string) string { return rewrite(ProjectDefinitionType, id) })
		if level.FormulaSort != nil {
			sort := *level.FormulaSort
			sort.FieldID = rewriteField(sort.FieldID)
			level.FormulaSort = &sort
		}
		level.Columns = RewriteProjectViewColumns(level.Columns, rewrite)
	}
	return &result
}

func NormalizeProjectViewCriteriaAudience(input *ViewInput) error {
	if input.Visibility == "shared" && input.CriteriaAudience == "" {
		input.CriteriaAudience = ProjectViewCriteriaReaders
	}
	if validProjectViewCriteriaAudience(*input) {
		return nil
	}
	return invalid("invalid_project_view_criteria_audience", "请选择有效的共享视图查询范围")
}

func validProjectViewCriteriaAudience(input ViewInput) bool {
	switch input.Visibility {
	case "private":
		return input.CriteriaAudience == ""
	case "shared":
		return input.CriteriaAudience == ProjectViewCriteriaReaders || input.CriteriaAudience == ProjectViewCriteriaAdmins
	default:
		return false
	}
}

func ProjectViewExplicitCriteria(input ViewInput) []string {
	var ids []string
	if input.Filter != nil {
		ids = CollectRecordFilterFields(*input.Filter, ids)
	}
	for _, quickFilter := range input.QuickFilters {
		if quickFilter.Filter != nil {
			ids = CollectRecordFilterFields(*quickFilter.Filter, ids)
		}
	}
	if input.FormulaSort != nil {
		ids = append(ids, input.FormulaSort.FieldID)
	}
	ids = append(ids, RecordFieldSortFields(input.FieldSorts)...)
	if input.GroupFieldID != "" {
		ids = append(ids, input.GroupFieldID)
	}
	if id := input.GroupBy.Field(); id != "" {
		ids = append(ids, id)
	}
	if id := input.Board.SwimlaneFieldID(); id != "" {
		ids = append(ids, id)
	}
	return ids
}

func RequireProjectViewCriteriaPolicyChange(projectRole string, prior, target *ProjectDefinition) error {
	if projectRole == "admin" {
		return nil
	}
	previous := ViewCatalog{Definition: prior, Types: indexBy(MaterializeProjectDefinition(*prior).Types, func(kind Type) string { return kind.ID })}
	next := ViewCatalog{Definition: target, Types: indexBy(MaterializeProjectDefinition(*target).Types, func(kind Type) string { return kind.ID })}
	for typeID, kind := range previous.Types {
		wasReadable, nowReadable := previous.SharedCriteriaReadability(typeID), next.SharedCriteriaReadability(typeID)
		if slices.ContainsFunc(kind.Fields, func(field Field) bool { return wasReadable(field.ID) && !nowReadable(field.ID) }) {
			return forbidden("project_admin_required", "缩小共享查询字段的可用范围需要项目管理员权限")
		}
	}
	return nil
}

func ProjectViewSystemColumn(id string) bool {
	switch id {
	case "__status", "__assignees", "__schedule", "__type":
		return true
	default:
		return false
	}
}

func NormalizeProjectViewScheduleSettings(settings *ProjectViewScheduleSettings, mode string) (*ProjectViewScheduleSettings, error) {
	if settings == nil {
		return nil, nil
	}
	if mode != "list" && mode != ProjectViewModeTree || mode != ProjectViewModeTree && len(settings.Levels) != 0 {
		return nil, invalid("invalid_view_schedule", "只有列表和树形视图可配置排期显示，只有树形视图可按层配置")
	}
	if len(settings.Levels) > MaxProjectHierarchyTreeLevels {
		return nil, invalidViewScheduleLevel()
	}
	switch settings.Layout {
	case "", "table", "gantt", "calendar":
	default:
		return nil, invalid("invalid_view_schedule", "布局须为 table、gantt 或 calendar")
	}
	if calendar := settings.Calendar; calendar != nil && (!configIdentifier.MatchString(calendar.StartFieldID) ||
		calendar.EndFieldID == calendar.StartFieldID || calendar.EndFieldID != "" && !configIdentifier.MatchString(calendar.EndFieldID)) {
		return nil, invalidViewCalendar()
	}
	if err := CheckScheduleAppearance(settings.Zoom, settings.ColorBy); err != nil {
		return nil, err
	}
	result := *settings
	var err error
	result.Columns, err = NormalizeProjectViewColumns(settings.Columns)
	if err != nil {
		return nil, err
	}
	result.Levels = slices.Clone(settings.Levels)
	seen := make(map[int]bool, len(result.Levels))
	for i := range result.Levels {
		level := &result.Levels[i]
		if level.Level < 2 || level.Level > MaxProjectHierarchyTreeLevels+1 || seen[level.Level] || level.Columns == nil {
			return nil, invalidViewScheduleLevel()
		}
		seen[level.Level] = true
		level.Columns, err = NormalizeProjectViewColumns(level.Columns)
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(result.Levels, func(a, b ProjectViewScheduleLevel) int { return cmp.Compare(a.Level, b.Level) })
	result.NodeFilter, err = normalizeProjectViewScheduleNodeFilter(settings.NodeFilter)
	return &result, err
}

func normalizeProjectViewScheduleNodeFilter(filter *ProjectViewScheduleNodeFilter) (*ProjectViewScheduleNodeFilter, error) {
	if filter == nil {
		return nil, nil
	}
	result := *filter
	result.Name = strings.TrimSpace(result.Name)
	if result.Name != "" && !configText(result.Name, 120) || !validDefinitionIDs(result.AssigneeIDs, MaxProjectViewScheduleAssignees) ||
		!validDefinitionIDs(result.Statuses, 5) || slices.ContainsFunc(result.Statuses, func(status string) bool {
		return status != NodeInactive && status != NodeWaiting && status != NodeActive && status != NodeCompleted && status != NodeSkipped
	}) {
		return nil, invalid("invalid_view_schedule_node_filter", "节点筛选须使用有效节点名称、状态及不重复的成员标识")
	}
	if result.ScheduleRequired == nil && result.Scheduled == nil && result.Name == "" && len(result.Statuses)+len(result.AssigneeIDs) == 0 {
		return nil, nil
	}
	result.Statuses = slices.Sorted(slices.Values(result.Statuses))
	result.AssigneeIDs = slices.Sorted(slices.Values(result.AssigneeIDs))
	return &result, nil
}

// CheckScheduleAppearance checks the time scale and the choice of colors. The
// project resolves the field.
func CheckScheduleAppearance(zoom string, colorBy *viewsmodel.ViewGroupBy) error {
	switch zoom {
	case "", "day", "week", "month", "quarter", "year":
	default:
		return invalid("invalid_view_schedule", "时间刻度须为 day、week、month、quarter 或 year")
	}
	if colorBy != nil && !validViewGroupBy(*colorBy) {
		return invalidViewColor()
	}
	return nil
}

// ValidateScheduleColor takes the kind of the field that colorBy names.
func ValidateScheduleColor(colorBy *viewsmodel.ViewGroupBy, kind string, formula bool) error {
	if colorBy.Field() != "" && (kind != "select" || formula) {
		return invalidViewColor()
	}
	return nil
}

func invalidViewColor() error {
	return invalid("invalid_view_schedule_color", "颜色须按状态、类型、负责人或所选工作项类型的单选字段区分")
}

func validViewGroupBy(by viewsmodel.ViewGroupBy) bool {
	return by.Valid() && (by.FieldID == "" || configIdentifier.MatchString(by.FieldID))
}

func normalizeViewGroupBy(input *ViewInput) error {
	if input.GroupBy == nil {
		return nil
	}
	if !viewModeGroups(input.Mode) || input.GroupFieldID != "" || !validViewGroupBy(*input.GroupBy) || input.GroupBy.FieldID != "" && input.TypeID == "" {
		return invalid("invalid_view_grouping", "列表和看板可按状态、类型、负责人或所选工作项类型的一个字段分组，且不能同时设置两种分组")
	}
	return nil
}

func viewModeGroups(mode string) bool { return mode == "list" || mode == "board" }

// KeptViewGroupBy returns the saved grouping for an edit that may not replace it.
func KeptViewGroupBy(stored ViewInput, mode string) *viewsmodel.ViewGroupBy {
	if !viewModeGroups(mode) {
		return nil
	}
	return stored.GroupBy
}

// ValidateViewGroupBy takes the kind of the field that groupBy names.
func ValidateViewGroupBy(by *viewsmodel.ViewGroupBy, kind string, formula bool) error {
	if by.Field() == "" {
		return nil
	}
	switch kind {
	case "select", "multi_select", "member", "multi_member", "boolean", "tags":
		if !formula {
			return nil
		}
	}
	return invalid("unknown_view_group", "分组字段须属于所选工作项类型，并且是选项、成员、标签或布尔字段")
}

func invalidViewCalendar() error {
	return invalid("invalid_view_schedule_calendar", "日历须使用所选工作项类型的一个日期区间字段，或一至两个日期字段")
}

func invalidViewScheduleLevel() error {
	return invalid("invalid_view_schedule_level", "每组排期列须引用一个不重复的已显示子层")
}

func RewriteProjectViewScheduleSettings(settings *ProjectViewScheduleSettings, rewrite func(kind, id string) string) *ProjectViewScheduleSettings {
	if settings == nil {
		return nil
	}
	result := *settings
	result.Columns = RewriteProjectViewColumns(result.Columns, rewrite)
	if result.Calendar != nil {
		calendar := *result.Calendar
		if rewrite != nil {
			calendar.StartFieldID = rewrite(ProjectDefinitionField, calendar.StartFieldID)
			if calendar.EndFieldID != "" {
				calendar.EndFieldID = rewrite(ProjectDefinitionField, calendar.EndFieldID)
			}
		}
		result.Calendar = &calendar
	}
	result.ColorBy = RewriteViewGroupBy(result.ColorBy, rewrite)
	result.Levels = slices.Clone(result.Levels)
	for i := range result.Levels {
		result.Levels[i].Columns = RewriteProjectViewColumns(result.Levels[i].Columns, rewrite)
	}
	if result.NodeFilter != nil {
		filter := *result.NodeFilter
		filter.Statuses, filter.AssigneeIDs = slices.Clone(filter.Statuses), slices.Clone(filter.AssigneeIDs)
		if filter.Scheduled != nil {
			value := *filter.Scheduled
			filter.Scheduled = &value
		}
		if filter.ScheduleRequired != nil {
			value := *filter.ScheduleRequired
			filter.ScheduleRequired = &value
		}
		result.NodeFilter = &filter
	}
	return &result
}

func RewriteViewGroupBy(by *viewsmodel.ViewGroupBy, rewrite func(kind, id string) string) *viewsmodel.ViewGroupBy {
	if by == nil {
		return nil
	}
	result := *by
	if rewrite != nil && result.FieldID != "" {
		result.FieldID = rewrite(ProjectDefinitionField, result.FieldID)
	}
	return &result
}

func RewriteProjectViewColumns(input *[]string, rewrite func(kind, id string) string) *[]string {
	if input == nil {
		return nil
	}
	result := slices.Clone(*input)
	for i, id := range result {
		if rewrite != nil && !ProjectViewSystemColumn(id) {
			result[i] = rewrite(ProjectDefinitionField, id)
		}
	}
	return &result
}

func NormalizeStoredProjectView(item *SavedView) {
	if filter, err := NormalizeRecordQueryFilter(item.Filter); err == nil {
		item.Filter = filter
	}
	if len(item.QuickFilters) == 0 {
		item.QuickFilters = nil
	} else {
		quickFilters := slices.Clone(item.QuickFilters)
		for i := range quickFilters {
			if filter, err := NormalizeRecordQueryFilter(quickFilters[i].Filter); err == nil {
				quickFilters[i].Filter = filter
			}
		}
		item.QuickFilters = quickFilters
	}
	if tree, err := NormalizeProjectTreeViewSettings(item.Tree, item.FormulaSort); err == nil {
		item.Tree = tree
	}
	if schedule, err := NormalizeProjectViewScheduleSettings(item.Schedule, item.Mode); err == nil {
		item.Schedule = schedule
	}
}

func NormalizeView(input *ViewInput) error {
	input.Name, input.Search = strings.TrimSpace(input.Name), strings.TrimSpace(input.Search)
	if !configText(input.Name, 120) {
		return invalid("invalid_view_name", "视图名称须为 1 至 120 字")
	}
	if strings.ContainsRune(input.Search, 0) || utf8.RuneCountInString(input.Search) > 200 {
		return invalid("invalid_view_search", "搜索词最多 200 字")
	}
	if input.Visibility != "private" && input.Visibility != "shared" {
		return invalid("invalid_view_visibility", "请选择个人视图或共享视图")
	}
	if input.Mode != "list" && input.Mode != "board" && input.Mode != "metrics" && input.Mode != ProjectViewModeTree {
		return invalid("invalid_view_mode", "请选择列表、看板、树形或度量模式")
	}
	for _, id := range []string{input.TypeID, input.StatusID, input.AssigneeID, input.GroupFieldID} {
		if id != "" && !configIdentifier.MatchString(id) {
			return invalid("invalid_view_filter", "视图筛选标识无效")
		}
	}
	if err := NormalizeProjectViewCriteriaAudience(input); err != nil {
		return err
	}
	if err := NormalizeViewScope(input); err != nil {
		return err
	}
	if input.GroupFieldID != "" && ((input.Mode != "board" && input.Mode != ProjectViewModeTree) || input.TypeID == "") {
		return invalid("invalid_view_grouping", "看板和树形视图须先选择工作项类型才能分组")
	}
	if err := normalizeViewGroupBy(input); err != nil {
		return err
	}
	if err := normalizeBoardSettings(input); err != nil {
		return err
	}
	var err error
	input.Columns, err = NormalizeProjectViewColumns(input.Columns)
	if err != nil {
		return err
	}
	if input.Mode != ProjectViewModeTree && input.Tree != nil || input.Mode == ProjectViewModeTree && input.Scope == ViewScopeFixed {
		return invalid("invalid_tree_view_settings", "树形设置只能用于条件范围的树形视图")
	}
	input.Tree, err = NormalizeProjectTreeViewSettings(input.Tree, input.FormulaSort)
	if err != nil {
		return err
	}
	input.Schedule, err = NormalizeProjectViewScheduleSettings(input.Schedule, input.Mode)
	if err != nil {
		return err
	}
	input.BusinessLineFilter, err = NormalizeBusinessLineFilter(input.BusinessLineFilter)
	if err != nil {
		return err
	}
	return NormalizeViewFieldCriteria(input)
}

func normalizeBoardSettings(input *ViewInput) error {
	if input.Board == nil {
		return nil
	}
	board := *input.Board
	if board.SwimlaneBy == nil && len(board.ColumnLimits) == 0 {
		input.Board = nil
		return nil
	}
	if !statusBoard(*input) {
		return invalid("invalid_view_board", "泳道和在制品上限仅适用于按状态分列的看板")
	}
	if by := board.SwimlaneBy; by != nil && (!by.Valid() || by.FieldID != "" && (input.TypeID == "" || !configIdentifier.MatchString(by.FieldID))) {
		return invalid("invalid_view_swimlane", "泳道须按负责人或所选工作项类型的单选字段划分")
	}
	if len(board.ColumnLimits) > viewsmodel.MaxBoardColumnLimits {
		return invalid("invalid_view_column_limit", "看板最多可设置 1000 个状态的在制品上限")
	}
	seen := make(map[string]bool, len(board.ColumnLimits))
	for _, column := range board.ColumnLimits {
		if !configIdentifier.MatchString(column.StatusID) || seen[column.StatusID] || column.Limit < 1 || column.Limit > 2147483647 {
			return invalid("invalid_view_column_limit", "状态标识须有效且不重复，在制品上限须为 1 至 2147483647 的整数")
		}
		seen[column.StatusID] = true
	}
	// Limits do not determine the workflow order or change a revision when reordered.
	board.ColumnLimits = slices.SortedFunc(slices.Values(board.ColumnLimits), func(a, b viewsmodel.BoardColumnLimit) int {
		return cmp.Compare(a.StatusID, b.StatusID)
	})
	input.Board = &board
	return nil
}

func statusBoard(input ViewInput) bool {
	return input.Mode == "board" && input.GroupFieldID == "" && (input.GroupBy == nil || input.GroupBy.Property == "status")
}

// Older clients omit the board, so it goes when the edit leaves the board that it describes.
// Scoped editors may only echo their projection.
func ResolveBoardEdit(stored, visible SavedView, edit viewsmodel.ProjectViewEditInput, fullCriteria bool) (*viewsmodel.ProjectBoardViewSettings, error) {
	kept := statusBoard(edit.ViewInput) && edit.TypeID == stored.TypeID
	if !edit.BoardSpecified && (kept || stored.Board == nil) {
		return stored.Board, nil
	}
	if fullCriteria && (stored.CriteriaAudience != ProjectViewCriteriaAdmins || edit.ReplaceCriteria) {
		return edit.Board, nil
	}
	if !edit.BoardSpecified || !reflect.DeepEqual(edit.Board, visible.Board) {
		return nil, forbidden("project_view_criteria_forbidden", "当前成员不能替换此视图的部分设置")
	}
	return stored.Board, nil
}

// ProjectSavedViewBoard hides settings without mutating the saved criteria.
func (catalog ViewCatalog) ProjectSavedViewBoard(board *viewsmodel.ProjectBoardViewSettings, typeID string, fields map[string]bool) *viewsmodel.ProjectBoardViewSettings {
	if board == nil {
		return nil
	}
	result := *board
	if id := board.SwimlaneFieldID(); id != "" && !fields[id] {
		result.SwimlaneBy = nil
	}
	if typeID == "" && board.HasLimits() {
		statuses := catalog.boardStatuses("")
		result.ColumnLimits = slices.DeleteFunc(slices.Clone(board.ColumnLimits), func(column viewsmodel.BoardColumnLimit) bool {
			return !statuses[column.StatusID]
		})
		if len(result.ColumnLimits) == 0 {
			result.ColumnLimits = nil
		}
	}
	if result.SwimlaneBy == nil && len(result.ColumnLimits) == 0 {
		return nil
	}
	return &result
}

func NormalizeProjectViewColumns(input *[]string) (*[]string, error) {
	if input == nil {
		return nil, nil
	}
	if !validDefinitionIDs(*input, 84) {
		return nil, invalid("invalid_view_columns", "显示列最多 84 项，标识须有效且不重复")
	}
	columns := sliceOrEmpty(*input)
	return &columns, nil
}

// NormalizeViewQuickFilters validates and normalizes quick filters on a saved project view.
func NormalizeViewQuickFilters(input []ViewQuickFilter) ([]ViewQuickFilter, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > viewsmodel.MaxViewQuickFilters {
		return nil, invalid("invalid_view_quick_filters", "快捷筛选最多设置 10 项")
	}
	seenIDs := make(map[string]bool, len(input))
	seenNames := make(map[string]bool, len(input))
	result := make([]ViewQuickFilter, len(input))
	for i, item := range input {
		if !configIdentifier.MatchString(item.ID) || seenIDs[item.ID] {
			return nil, invalid("invalid_view_quick_filters", "快捷筛选须使用有效且不重复的标识")
		}
		seenIDs[item.ID] = true
		name := strings.TrimSpace(item.Name)
		if !configText(name, viewsmodel.MaxViewQuickFilterNameRunes) || seenNames[name] {
			return nil, invalid("invalid_view_quick_filters", "快捷筛选名称须为 1 至 60 字且不重复")
		}
		seenNames[name] = true
		if item.Filter == nil {
			return nil, invalid("invalid_view_quick_filters", "每项快捷筛选至少须包含一个筛选条件")
		}
		filter, err := NormalizeRecordQueryFilter(item.Filter)
		if err != nil {
			return nil, err
		}
		result[i] = ViewQuickFilter{ID: item.ID, Name: name, Filter: filter}
	}
	return result, nil
}

// NormalizeQuickFilterIDs validates quick filter selections passed on a view query.
func NormalizeQuickFilterIDs(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > viewsmodel.MaxViewQuickFilters {
		return nil, invalid("invalid_record_query", "最多同时选择 10 个快捷筛选")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !configIdentifier.MatchString(id) || seen[id] {
			return nil, invalid("invalid_record_query", "快捷筛选标识无效或重复")
		}
		seen[id] = true
	}
	return slices.Clone(ids), nil
}

// ResolveViewQuickFilters looks up each requested quick filter ID on a saved view.
func ResolveViewQuickFilters(quickFilters []ViewQuickFilter, ids []string) ([]*RecordQueryFilter, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	byID := make(map[string]*RecordQueryFilter, len(quickFilters))
	for _, item := range quickFilters {
		if item.Filter != nil {
			byID[item.ID] = item.Filter
		}
	}
	resolved := make([]*RecordQueryFilter, 0, len(ids))
	for _, id := range ids {
		filter, ok := byID[id]
		if !ok {
			return nil, invalid("view_quick_filter_not_found", "所选快捷筛选不存在")
		}
		resolved = append(resolved, filter)
	}
	return resolved, nil
}

// CombineRecordQueryFilters joins non-nil filters with logical AND, flattening
// top-level All groups so query execution avoids unnecessary nesting depth.
func CombineRecordQueryFilters(filters ...*RecordQueryFilter) *RecordQueryFilter {
	var parts []RecordQueryFilter
	for _, filter := range filters {
		if filter == nil {
			continue
		}
		if len(filter.All) != 0 {
			parts = append(parts, filter.All...)
		} else {
			parts = append(parts, *filter)
		}
	}
	switch len(parts) {
	case 0:
		return nil
	case 1:
		return &parts[0]
	default:
		return &RecordQueryFilter{All: parts}
	}
}

func filterPropertyStringValues(raw json.RawMessage) []string {
	var single string
	if json.Unmarshal(raw, &single) == nil && single != "" {
		return []string{single}
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	return nil
}

// CollectRecordFilterPropertyTypes collects work-item type IDs referenced by
// built-in "type" property leaves so non-admin view projection can hide restricted types.
func CollectRecordFilterPropertyTypes(filter *RecordQueryFilter, dst []string) []string {
	if filter == nil {
		return dst
	}
	for i := range filter.All {
		dst = CollectRecordFilterPropertyTypes(&filter.All[i], dst)
	}
	for i := range filter.Any {
		dst = CollectRecordFilterPropertyTypes(&filter.Any[i], dst)
	}
	if filter.Property == "type" {
		for _, id := range filterPropertyStringValues(filter.Value) {
			if !slices.Contains(dst, id) {
				dst = append(dst, id)
			}
		}
	}
	return dst
}

// CollectRecordFilterSprintIDs collects explicit sprint UUIDs referenced by
// built-in "sprint" property leaves so non-admin view projection can hide unreadable sprints.
func CollectRecordFilterSprintIDs(filter *RecordQueryFilter, dst []string) []string {
	if filter == nil {
		return dst
	}
	for i := range filter.All {
		dst = CollectRecordFilterSprintIDs(&filter.All[i], dst)
	}
	for i := range filter.Any {
		dst = CollectRecordFilterSprintIDs(&filter.Any[i], dst)
	}
	if filter.Property == "sprint" {
		for _, id := range filterPropertyStringValues(filter.Value) {
			if workitemmodel.ValidWorkItemID(id) && !slices.Contains(dst, id) {
				dst = append(dst, id)
			}
		}
	}
	return dst
}

// ProjectSavedViewFilter removes unreadable custom fields and built-in type or
// sprint leaves that name hidden types or sprints from a saved view filter.
func ProjectSavedViewFilter(filter *RecordQueryFilter, fields, readableTypes, readableSprints map[string]bool) *RecordQueryFilter {
	if filter == nil {
		return nil
	}
	if filter.FieldID != "" {
		if !fields[filter.FieldID] {
			return nil
		}
		return filter
	}
	if filter.Property != "" {
		if filter.Property == "type" {
			for _, id := range filterPropertyStringValues(filter.Value) {
				if !readableTypes[id] {
					return nil
				}
			}
		} else if filter.Property == "sprint" {
			for _, id := range filterPropertyStringValues(filter.Value) {
				if workitemmodel.ValidWorkItemID(id) && !readableSprints[id] {
					return nil
				}
			}
		}
		return filter
	}
	children := filter.All
	if filter.Any != nil {
		children = filter.Any
	}
	visible := make([]RecordQueryFilter, 0, len(children))
	for i := range children {
		if child := ProjectSavedViewFilter(&children[i], fields, readableTypes, readableSprints); child != nil {
			visible = append(visible, *child)
		}
	}
	switch len(visible) {
	case 0:
		return nil
	case 1:
		return &visible[0]
	default:
		if filter.Any != nil {
			return &RecordQueryFilter{Any: visible}
		}
		return &RecordQueryFilter{All: visible}
	}
}

// ProjectSavedViewQuickFilters projects each quick filter for a non-admin caller,
// omitting entries whose projected filter becomes empty.
func ProjectSavedViewQuickFilters(quickFilters []ViewQuickFilter, fields, readableTypes, readableSprints map[string]bool) []ViewQuickFilter {
	if len(quickFilters) == 0 {
		return nil
	}
	visible := make([]ViewQuickFilter, 0, len(quickFilters))
	for _, item := range quickFilters {
		filter := ProjectSavedViewFilter(item.Filter, fields, readableTypes, readableSprints)
		if filter == nil {
			continue
		}
		item.Filter = filter
		visible = append(visible, item)
	}
	if len(visible) == 0 {
		return nil
	}
	return visible
}

func NormalizeViewFieldCriteria(input *ViewInput) error {
	if input.TypeID == "" {
		if input.Filter != nil && len(CollectRecordFilterFields(*input.Filter, nil)) != 0 {
			return invalid("record_filter_requires_type", "按字段筛选时请为视图选择一个工作项类型")
		}
		for _, quickFilter := range input.QuickFilters {
			if quickFilter.Filter != nil && len(CollectRecordFilterFields(*quickFilter.Filter, nil)) != 0 {
				return invalid("record_filter_requires_type", "按字段筛选时请为视图选择一个工作项类型")
			}
		}
		if input.FormulaSort != nil {
			return invalid("record_formula_sort_requires_type", "按公式排序时请为视图选择一个工作项类型")
		}
	}
	filter, err := NormalizeRecordQueryFilter(input.Filter)
	if err != nil {
		return err
	}
	input.Filter = filter
	input.QuickFilters, err = NormalizeViewQuickFilters(input.QuickFilters)
	if err != nil {
		return err
	}
	input.FieldSorts, err = NormalizeViewFieldSorts(*input)
	if err != nil {
		return err
	}
	return NormalizeRecordFormulaSort(input.FormulaSort)
}

type ViewCatalog struct {
	Definition       *ProjectDefinition
	Types            map[string]Type
	Members          map[string]bool
	BusinessLineIDs  map[string]bool
	WorkflowStatuses map[string]map[string]bool
	Historical       map[string]map[string]bool
	BoardHistorical  map[string]map[string]bool
	BoardTypes       map[string]bool
}

func ViewWorkflowStatuses(definition *ProjectDefinition) map[string]map[string]bool {
	if definition == nil {
		return nil
	}
	workflows := indexBy(definition.Workflows, func(workflow ProjectWorkflow) string { return workflow.ID })
	result := make(map[string]map[string]bool, len(definition.Types))
	for _, kind := range definition.Types {
		statusIDs := map[string]bool{}
		for _, id := range kind.WorkflowIDs {
			for _, status := range workflows[id].Statuses {
				statusIDs[status.ID] = true
			}
		}
		result[kind.ID] = statusIDs
	}
	return result
}

func WorkflowHasStatus(workflow *Workflow, id string) bool {
	if workflow == nil {
		return false
	}
	for _, status := range workflow.Statuses {
		if status.ID == id {
			return true
		}
	}
	return false
}

// A column groups the same status ID across the selected types.
func (catalog ViewCatalog) boardStatuses(typeID string) map[string]bool {
	statuses := make(map[string]bool)
	add := func(id string) {
		for status := range catalog.WorkflowStatuses[id] {
			statuses[status] = true
		}
		for status := range catalog.BoardHistorical[id] {
			statuses[status] = true
		}
		if workflow := catalog.Types[id].Workflow; catalog.WorkflowStatuses == nil && workflow != nil {
			for _, status := range workflow.Statuses {
				statuses[status.ID] = true
			}
		}
	}
	if typeID != "" {
		add(typeID)
	} else {
		for id := range catalog.WorkflowStatuses {
			if catalog.BoardTypes == nil || catalog.BoardTypes[id] {
				add(id)
			}
		}
	}
	return statuses
}

// Only an unresolved limit needs a lookup of pinned workflows.
func (catalog ViewCatalog) BoardHistoryTypes(typeID string, board *viewsmodel.ProjectBoardViewSettings) []string {
	if !board.HasLimits() {
		return nil
	}
	current := catalog.boardStatuses(typeID)
	for _, column := range board.ColumnLimits {
		if current[column.StatusID] {
			continue
		}
		if typeID != "" {
			return []string{typeID}
		}
		ids := make([]string, 0, len(catalog.WorkflowStatuses))
		for id := range catalog.WorkflowStatuses {
			if catalog.BoardTypes == nil || catalog.BoardTypes[id] {
				ids = append(ids, id)
			}
		}
		return ids
	}
	return nil
}

func (catalog ViewCatalog) ValidateBoard(input ViewInput, field RecordFilterField) error {
	if input.Board == nil {
		return nil
	}
	if err := normalizeBoardSettings(&input); err != nil || input.Board == nil {
		return err
	}
	if input.Board.SwimlaneFieldID() != "" && !field.ValidSwimlane() {
		return invalid("invalid_view_swimlane", "泳道须使用所选工作项类型中无层级的单选字段")
	}
	if input.Board.HasLimits() {
		statuses := catalog.boardStatuses(input.TypeID)
		for _, column := range input.Board.ColumnLimits {
			if !statuses[column.StatusID] {
				return invalid("unknown_view_status", "请选择看板对应工作流中的状态")
			}
		}
	}
	return nil
}

func (catalog ViewCatalog) Validate(input ViewInput) error {
	return catalog.validateView(input, nil)
}

func (catalog ViewCatalog) ValidateSaved(view SavedView) error {
	return catalog.validateView(view.ViewInput, &view.TreeBinding)
}

func (catalog ViewCatalog) validateView(input ViewInput, treeBinding *string) error {
	var fields map[string]Field
	if input.TypeID != "" {
		kind, ok := catalog.Types[input.TypeID]
		if !ok {
			return invalid("unknown_view_type", "请选择当前项目的工作项类型")
		}
		fields = indexBy(kind.Fields, func(field Field) string { return field.ID })
		if input.StatusID != "" && !WorkflowHasStatus(kind.Workflow, input.StatusID) &&
			!catalog.WorkflowStatuses[input.TypeID][input.StatusID] && !catalog.Historical[input.TypeID][input.StatusID] {
			return invalid("unknown_view_status", "请选择该工作项类型中的状态")
		}
	} else if input.StatusID != "" && input.StatusID != "todo" && input.StatusID != "in_progress" && input.StatusID != "done" {
		return invalid("unknown_view_status", "全部工作项视图请使用状态分类")
	}
	if input.AssigneeID != "" && !catalog.Members[input.AssigneeID] {
		return invalid("unknown_view_assignee", "请选择当前项目的执行人员")
	}
	if input.BusinessLineFilter != nil && slices.ContainsFunc(input.BusinessLineFilter.LineIDs, func(id string) bool {
		return !catalog.BusinessLineIDs[id]
	}) {
		return invalid("unknown_view_business_line", "请选择项目所在空间中的业务线")
	}
	if input.GroupFieldID != "" && fields[input.GroupFieldID].Kind != "select" {
		return invalid("unknown_view_group", "视图分组须使用根类型的单选字段")
	}
	group := fields[input.GroupBy.Field()]
	if err := ValidateViewGroupBy(input.GroupBy, group.Kind, group.Formula != nil); err != nil {
		return err
	}
	if input.Board != nil {
		field := fields[input.Board.SwimlaneFieldID()]
		if err := catalog.ValidateBoard(input, RecordFilterField{Kind: field.Kind, Formula: field.Formula != nil, OptionParents: configmodel.OptionParentMap(field.Options)}); err != nil {
			return err
		}
	}
	if err := validateViewColumns(input.Columns, fields); err != nil {
		return err
	}
	if err := validateViewFieldCriteria(input, fields); err != nil {
		return err
	}
	if err := catalog.ValidateCriteriaAudience(input); err != nil {
		return err
	}
	if input.Mode != ProjectViewModeTree {
		return catalog.ValidateSchedule(input.Schedule, ProjectHierarchyTree{}, fields)
	}
	if input.Tree != nil && !ValidProjectTreeViewSort(input.Tree.RootSort, input.FormulaSort) {
		return invalid("invalid_tree_view_sort", "根层的常规排序和公式排序只能选择一种")
	}
	var tree ProjectHierarchyTree
	var err error
	if treeBinding == nil {
		tree, _, err = ProjectTreeViewDefinition(catalog.Definition, input)
	} else {
		tree, err = ResolveProjectTreeView(catalog.Definition, SavedView{ViewInput: input, TreeBinding: *treeBinding})
	}
	if err != nil {
		return err
	}
	if err := catalog.validateTreeLevels(tree, input.Tree); err != nil {
		return err
	}
	if err := catalog.ValidateSchedule(input.Schedule, tree, fields); err != nil {
		return err
	}
	return catalog.ValidateTreeCriteriaAudience(tree, input)
}

func (catalog ViewCatalog) ValidateTreeCriteriaAudience(tree ProjectHierarchyTree, input ViewInput) error {
	for _, level := range input.Tree.Levels {
		criteria := ViewInput{TypeID: ProjectTreeLevelType(tree, level.Level), Visibility: input.Visibility,
			CriteriaAudience: input.CriteriaAudience, Filter: level.Filter, FormulaSort: level.FormulaSort}
		if err := catalog.ValidateCriteriaAudience(criteria); err != nil {
			return err
		}
	}
	return nil
}

func (catalog ViewCatalog) ValidateCriteriaAudience(input ViewInput) error {
	if input.Visibility != "shared" {
		return nil
	}
	if !validProjectViewCriteriaAudience(input) {
		return invalid("invalid_project_view_criteria_audience", "请选择有效的共享视图查询范围")
	}
	ids := ProjectViewExplicitCriteria(input)
	if input.CriteriaAudience != ProjectViewCriteriaReaders || len(ids) == 0 {
		return nil
	}
	readable := catalog.SharedCriteriaReadability(input.TypeID)
	if slices.ContainsFunc(ids, func(id string) bool { return !readable(id) }) {
		return invalid("project_view_criteria_audience_conflict", "共享视图查询使用的字段及依赖必须对视图读者可读")
	}
	return nil
}

func (catalog ViewCatalog) SharedCriteriaReadability(typeID string) func(string) bool {
	fields := indexBy(catalog.Types[typeID].Fields, func(field Field) string { return field.ID })
	rollups := catalog.SharedCriteriaRollups(typeID)
	return formulaexpr.ReadabilityWithRollups(formulaFieldSpecs(fields), func(id string) bool {
		return !fields[id].HasReadRestrictions()
	}, func(ref formulaexpr.RollupRef) bool { return rollups[ref.ID] })
}

func (catalog ViewCatalog) SharedCriteriaRollups(sourceTypeID string) map[string]bool {
	if catalog.Definition == nil || len(catalog.Definition.Rollups) == 0 {
		return nil
	}
	types := make(map[string]ProjectWorkItemType, len(catalog.Definition.Types))
	for _, kind := range catalog.Definition.Types {
		if resolved, found := catalog.Types[kind.ID]; found && EntityTypeUnrestricted(resolved) {
			types[kind.ID] = kind
		}
	}
	relations := indexBy(catalog.Definition.Relations, func(relation Relation) string { return relation.ID })
	readable := make(map[string]bool)
	for _, rollup := range catalog.Definition.Rollups {
		if rollup.SourceTypeID != sourceTypeID {
			continue
		}
		terminals, err := RollupTerminalTypes(rollup, types, relations)
		if err != nil || slices.ContainsFunc(rollup.Path, func(hop ProjectRollupHop) bool {
			if hop.Kind == RollupDescendantsHop {
				return false
			}
			relation := relations[hop.RelationID]
			return hop.Kind == RollupChildrenHop || !catalog.publicCriteriaField(relation.TargetTypeID, relation.TargetFieldID)
		}) {
			continue
		}
		readable[rollup.ID] = true
		for terminal := range terminals {
			if !catalog.publicCriteriaField(terminal, rollup.FieldID) {
				readable[rollup.ID] = false
				break
			}
		}
	}
	return readable
}

func (catalog ViewCatalog) publicCriteriaField(typeID, fieldID string) bool {
	if fieldID == "" {
		return true
	}
	return slices.ContainsFunc(catalog.Types[typeID].Fields, func(field Field) bool {
		return field.ID == fieldID && !field.HasReadRestrictions()
	})
}

func (catalog ViewCatalog) ValidateSchedule(settings *ProjectViewScheduleSettings, tree ProjectHierarchyTree, rootFields map[string]Field) error {
	if settings == nil {
		return nil
	}
	if err := validateViewColumns(settings.Columns, rootFields); err != nil {
		return err
	}
	if calendar := settings.Calendar; calendar != nil {
		start := rootFields[calendar.StartFieldID].Kind
		if start != "date" && (start != "date_range" || calendar.EndFieldID != "") ||
			calendar.EndFieldID != "" && rootFields[calendar.EndFieldID].Kind != "date" {
			return invalidViewCalendar()
		}
	}
	color := rootFields[settings.ColorBy.Field()]
	if err := ValidateScheduleColor(settings.ColorBy, color.Kind, color.Formula != nil); err != nil {
		return err
	}
	for _, id := range settings.Assignees() {
		if !catalog.Members[id] {
			return invalid("unknown_view_schedule_assignee", "请选择当前项目的节点负责人")
		}
	}
	for _, level := range settings.Levels {
		kind, exists := catalog.Types[ProjectTreeLevelType(tree, level.Level)]
		if !exists || level.Level > len(tree.Levels)+1 {
			return invalidViewScheduleLevel()
		}
		if err := validateViewColumns(level.Columns, indexBy(kind.Fields, func(field Field) string { return field.ID })); err != nil {
			return err
		}
	}
	return nil
}

func (catalog ViewCatalog) validateTreeLevels(tree ProjectHierarchyTree, settings *ProjectTreeViewSettings) error {
	for _, level := range settings.Levels {
		typeID := ProjectTreeLevelType(tree, level.Level)
		kind, exists := catalog.Types[typeID]
		if !exists {
			return invalid("invalid_tree_view_level", "子层须引用当前项目的工作项类型")
		}
		fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
		if err := validateViewColumns(level.Columns, fields); err != nil {
			return err
		}
		if err := validateViewFieldCriteria(ViewInput{TypeID: typeID, Filter: level.Filter, FormulaSort: level.FormulaSort}, fields); err != nil {
			return err
		}
	}
	return nil
}

func validateViewColumns(columns *[]string, fields map[string]Field) error {
	if columns == nil {
		return nil
	}
	for _, id := range *columns {
		if !ProjectViewSystemColumn(id) && fields[id].ID == "" {
			return invalid("unknown_view_column", "显示列必须属于所选工作项类型")
		}
	}
	return nil
}

func validateViewFieldCriteria(input ViewInput, fields map[string]Field) error {
	if err := NormalizeViewFieldCriteria(&input); err != nil {
		return err
	}
	if sort := input.FormulaSort; sort != nil {
		field := fields[sort.FieldID]
		if field.Kind != FormulaFieldKind || field.Formula == nil || !formulaexpr.IsResultKind(field.Formula.ResultKind) {
			return invalid("invalid_record_formula_sort", "排序字段须为当前工作项类型的公式字段")
		}
	}
	ids := RecordFieldSortFields(input.FieldSorts)
	if input.Filter != nil {
		ids = CollectRecordFilterFields(*input.Filter, ids)
	}
	for _, quickFilter := range input.QuickFilters {
		if quickFilter.Filter != nil {
			ids = CollectRecordFilterFields(*quickFilter.Filter, ids)
		}
	}
	if len(ids) == 0 && input.Filter == nil && len(input.QuickFilters) == 0 {
		return nil
	}
	filterFields := make(map[string]RecordFilterField, len(ids))
	AllowRecordFilterProperties(filterFields, "")
	for _, id := range ids {
		field, exists := fields[id]
		if !exists {
			continue
		}
		definition := RecordFilterField{Kind: field.Kind, Formula: field.Kind == FormulaFieldKind}
		if definition.Formula && field.Formula != nil && formulaexpr.IsResultKind(field.Formula.ResultKind) {
			definition.Kind = field.Formula.ResultKind
		}
		for _, option := range field.Options {
			definition.Options = append(definition.Options, option.ID)
		}
		definition.OptionParents = configmodel.OptionParentMap(field.Options)
		filterFields[id] = definition
	}
	if err := ValidateRecordFieldSorts(input.FieldSorts, filterFields); err != nil {
		return err
	}
	if input.Filter != nil {
		if err := ValidateRecordFilter(*input.Filter, filterFields); err != nil {
			return err
		}
	}
	for _, quickFilter := range input.QuickFilters {
		if err := ValidateRecordFilter(*quickFilter.Filter, filterFields); err != nil {
			return err
		}
	}
	return nil
}
