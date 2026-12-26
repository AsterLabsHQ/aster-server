package configengine

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// CompiledRecordFilterNode is a topologically ordered node consumed by the
// static SQL filter evaluator.
type CompiledRecordFilterNode struct {
	Idx       int             `json:"idx"`
	Parent    int             `json:"parent"`
	Depth     int             `json:"depth"`
	Op        string          `json:"op"`
	Formula   bool            `json:"formula,omitempty"`
	FieldID   string          `json:"fieldId,omitempty"`
	Part      string          `json:"part,omitempty"`
	Zone      string          `json:"zone,omitempty"`
	FieldKind string          `json:"fieldKind,omitempty"`
	JSONKind  string          `json:"jsonKind,omitempty"`
	Operator  string          `json:"operator,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
	ValueText string          `json:"valueText,omitempty"`
}

// recordPropertyPrefix cannot occur in a field ID, so built-in properties and
// custom fields share one map and one column of the evaluator.
const recordPropertyPrefix = "record."

// EmptySprintFilterSentinel stands in for an empty resolved sprint set so
// any_of matches nothing and none_of matches everything without an empty array.
const EmptySprintFilterSentinel = "00000000-0000-0000-0000-000000000000"

func recordFilterProperty(name string) (RecordFilterField, bool) {
	switch name {
	case "title":
		return RecordFilterField{Kind: "text"}, true
	case "number", "estimate_minutes":
		return RecordFilterField{Kind: "number"}, true
	case "type", "status":
		return RecordFilterField{Kind: "select", AnyOption: true}, true
	case "state":
		return RecordFilterField{Kind: "select", Options: []string{"open", "frozen", "terminated"}}, true
	case "sprint":
		return RecordFilterField{Kind: "select", AnyOption: true}, true
	case "assignee":
		return RecordFilterField{Kind: "multi_member"}, true
	case "created_at", "updated_at", "start_date", "due_date":
		return RecordFilterField{Kind: "date"}, true
	}
	return RecordFilterField{}, false
}

// AllowRecordFilterProperties lets a filter over these fields use the built-in
// properties and the ends of date ranges. Only the queries of work items and
// views evaluate them. zone is the time zone of the space, in which times
// become days.
func AllowRecordFilterProperties(fields map[string]RecordFilterField, zone string) {
	for _, name := range []string{"title", "number", "estimate_minutes", "type", "status", "state", "sprint", "assignee", "created_at", "updated_at", "start_date", "due_date"} {
		field, _ := recordFilterProperty(name)
		field.Zone = zone
		fields[recordPropertyPrefix+name] = field
	}
}

// RecordFilterUsesSprint reports whether a filter references the built-in sprint property.
func RecordFilterUsesSprint(filter *RecordQueryFilter) bool {
	return filter != nil && (filter.Property == "sprint" ||
		slices.ContainsFunc(filter.All, func(child RecordQueryFilter) bool { return RecordFilterUsesSprint(&child) }) ||
		slices.ContainsFunc(filter.Any, func(child RecordQueryFilter) bool { return RecordFilterUsesSprint(&child) }))
}

// RecordFilterNeedsZone reports whether evaluating a filter depends on the time
// zone of the space.
func RecordFilterNeedsZone(filter *RecordQueryFilter) bool {
	return filter != nil && (filter.RelativeDate != nil || filter.Property == "created_at" || filter.Property == "updated_at" ||
		slices.ContainsFunc(filter.All, func(child RecordQueryFilter) bool { return RecordFilterNeedsZone(&child) }) ||
		slices.ContainsFunc(filter.Any, func(child RecordQueryFilter) bool { return RecordFilterNeedsZone(&child) }))
}

func recordFilterKey(filter RecordQueryFilter) string {
	if filter.Property != "" {
		return recordPropertyPrefix + filter.Property
	}
	return filter.FieldID
}

// RecordFilterIsDynamic reports whether a filter depends on the caller or date.
func RecordFilterIsDynamic(filter *RecordQueryFilter) bool {
	return filter != nil && (filter.IncludeCurrentMember || filter.RelativeDate != nil ||
		slices.ContainsFunc(filter.All, func(child RecordQueryFilter) bool { return RecordFilterIsDynamic(&child) }) ||
		slices.ContainsFunc(filter.Any, func(child RecordQueryFilter) bool { return RecordFilterIsDynamic(&child) }))
}

// ResolveRecordFilter replaces the current member and relative dates of a
// normalized filter with fixed operands. memberID is empty for applications
// and public readers.
// Compiling a filter that still has dynamic operands fails.
func ResolveRecordFilter(filter *RecordQueryFilter, fields map[string]RecordFilterField, memberID string, today time.Time) (*RecordQueryFilter, error) {
	resolved := CloneRecordFilter(filter, nil)
	if err := resolveRecordFilterNode(resolved, fields, memberID, today); err != nil {
		return nil, err
	}
	return resolved, nil
}

// ValidateRecordFilter checks a saved filter against the current fields. The
// stand-ins for the caller and the date only need to be well formed.
func ValidateRecordFilter(filter RecordQueryFilter, fields map[string]RecordFilterField) error {
	resolved, err := ResolveRecordFilter(&filter, fields, "current-member", time.Now())
	if err != nil {
		return err
	}
	_, err = CompileRecordFilter(*resolved, fields, RecordFilterCandidate)
	return err
}

func resolveRecordFilterNode(filter *RecordQueryFilter, fields map[string]RecordFilterField, memberID string, today time.Time) error {
	for _, group := range [][]RecordQueryFilter{filter.All, filter.Any} {
		for i := range group {
			if err := resolveRecordFilterNode(&group[i], fields, memberID, today); err != nil {
				return err
			}
		}
	}
	var operand any
	switch {
	case filter.IncludeCurrentMember:
		if field, ok := fields[recordFilterKey(*filter)]; ok && field.Kind != "member" && field.Kind != "multi_member" {
			return invalidRecordFilter("当前成员条件只支持成员字段")
		}
		if memberID == "" {
			return invalidRecordFilter("当前访问者不是成员，不能使用当前成员条件")
		}
		var ids []string
		if filter.Value != nil && json.Unmarshal(filter.Value, &ids) != nil {
			return invalidRecordFilter("成员条件须使用成员标识列表")
		}
		if !slices.Contains(ids, memberID) {
			ids = append(ids, memberID)
		}
		operand = ids
	case filter.RelativeDate != nil:
		start, end := relativeDates(*filter.RelativeDate, today)
		switch filter.Operator {
		case "lt", "gte":
			operand = start
		case "lte", "gt":
			operand = end
		default:
			operand = validate.FieldDateRange{StartDate: start, EndDate: end}
		}
	default:
		return nil
	}
	value, err := json.Marshal(operand)
	if err != nil {
		return err
	}
	filter.Value, filter.IncludeCurrentMember, filter.RelativeDate = value, false, nil
	return nil
}

func relativeDates(dates RelativeDateRange, today time.Time) (start, end string) {
	year, month, day := today.Date()
	// Each unit starts at its index and ends the day before the next one.
	unit := func(offset int) time.Time {
		switch dates.Unit {
		case "week":
			monday := day - (int(today.Weekday())+6)%7
			return time.Date(year, month, monday+7*offset, 0, 0, 0, 0, time.UTC)
		case "month":
			return time.Date(year, month+time.Month(offset), 1, 0, 0, 0, 0, time.UTC)
		default:
			return time.Date(year, month, day+offset, 0, 0, 0, 0, time.UTC)
		}
	}
	return unit(dates.From).Format(time.DateOnly), unit(dates.To+1).AddDate(0, 0, -1).Format(time.DateOnly)
}

// CompileRecordFilter flattens a normalized filter for static SQL evaluation.
func CompileRecordFilter(filter RecordQueryFilter, fields map[string]RecordFilterField, mode RecordFormulaQueryPredicateMode) ([]CompiledRecordFilterNode, error) {
	var nodes []CompiledRecordFilterNode
	var visit func(RecordQueryFilter, int, int) error
	visit = func(filter RecordQueryFilter, parent, depth int) error {
		node := CompiledRecordFilterNode{Idx: len(nodes), Parent: parent, Depth: depth}
		if filter.All != nil || filter.Any != nil {
			node.Op = "all"
			children := filter.All
			if filter.Any != nil {
				node.Op, children = "any", filter.Any
			}
			nodes = append(nodes, node)
			for _, child := range children {
				if err := visit(child, node.Idx, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		if _, allowed := fields[recordPropertyPrefix+"title"]; !allowed && (filter.Property != "" || filter.Part != "") {
			return invalidRecordFilter("此处不支持内置属性条件，也不支持单独比较日期范围的开始或结束")
		}
		field, ok := fields[recordFilterKey(filter)]
		if !ok {
			return invalidRecordFilter("字段不属于当前工作项类型")
		}
		node.FieldID, node.Part, node.Zone = recordFilterKey(filter), filter.Part, field.Zone
		if filter.Property != "" {
			node.Part = "property"
			if filter.Property == "assignee" && (filter.Operator == "eq" || filter.Operator == "ne") {
				return invalidRecordFilter("负责人条件须使用属于任一、都不属于或包含全部")
			}
			if filter.Property == "state" && filter.Operator != "any_of" && filter.Operator != "none_of" {
				return invalidRecordFilter("工作项状态条件须使用属于任一或都不属于")
			}
			if filter.Property == "sprint" {
				if filter.IncludeCurrentMember || filter.RelativeDate != nil || filter.AnchorFieldID != "" {
					return invalidRecordFilter("迭代条件不支持当前成员、相对日期或锚点")
				}
				switch filter.Operator {
				case "is_empty", "is_set":
					if len(filter.Value) != 0 {
						return invalidRecordFilter("为空和有值条件无需提供比较值")
					}
				case "any_of", "none_of":
					var items []string
					if json.Unmarshal(filter.Value, &items) != nil || len(items) == 0 {
						return invalidRecordFilter("迭代条件至少需要一个有效的迭代标识或 active")
					}
					for _, item := range items {
						if item != "active" && item != EmptySprintFilterSentinel && !workitemmodel.ValidWorkItemID(item) {
							return invalidRecordFilter("迭代条件须使用有效的迭代标识或 active")
						}
					}
				default:
					return invalidRecordFilter("迭代条件须使用属于任一、都不属于、为空或有值")
				}
				rawRelations, err := json.Marshal(struct {
					Src []string `json:"src,omitempty"`
					Tgt []string `json:"tgt,omitempty"`
				}{
					Src: field.SprintSourceRelationIDs,
					Tgt: field.SprintTargetRelationIDs,
				})
				if err != nil {
					return err
				}
				node.Op = "leaf"
				node.FieldKind = "select"
				node.JSONKind = "string"
				node.Operator = filter.Operator
				if filter.Operator == "any_of" || filter.Operator == "none_of" {
					node.Value = slices.Clone(filter.Value)
				}
				node.ValueText = string(rawRelations)
				nodes = append(nodes, node)
				return nil
			}
		}
		if filter.Part != "" {
			if field.Kind != "date_range" {
				return invalidRecordFilter("只有日期范围字段可以单独比较开始或结束")
			}
			field.Kind = "date"
		}
		filter.Property, filter.Part = "", ""
		if filter.AnchorFieldID != "" {
			node = CompiledRecordFilterNode{Idx: node.Idx, Parent: node.Parent, Depth: node.Depth, Op: "false"}
			nodes = append(nodes, node)
			return nil
		}
		if field.Formula && mode == RecordFilterNative {
			return invalidRecordFilter("此筛选范围不支持公式字段")
		}
		kind, value, text, err := CompileRecordFilterOperand(filter, field)
		if err != nil {
			return err
		}
		if field.Formula && mode == RecordFilterCandidate {
			node = CompiledRecordFilterNode{Idx: node.Idx, Parent: node.Parent, Depth: node.Depth, Op: "true"}
		} else {
			node.Op = "leaf"
			node.Formula, node.FieldKind = field.Formula, field.Kind
			node.JSONKind, node.Operator, node.Value, node.ValueText = kind, filter.Operator, value, text
		}
		nodes = append(nodes, node)
		return nil
	}
	if err := visit(filter, -1, 1); err != nil {
		return nil, err
	}
	return nodes, nil
}

// CompileRecordFilterOperand encodes a validated operand in the matching
// JSON or text slot of the static SQL evaluator.
func CompileRecordFilterOperand(filter RecordQueryFilter, field RecordFilterField) (string, json.RawMessage, string, error) {
	kind, value, err := RecordFilterOperand(filter, field)
	if err != nil {
		return "", nil, "", err
	}
	switch filter.Operator {
	case "is_empty", "is_set":
		return kind, nil, "", nil
	case "contains", "not_contains":
		return kind, nil, value, nil
	case "lt", "lte", "gt", "gte":
		if field.Kind == "date" {
			return kind, nil, value, nil
		}
	case "any_of", "none_of":
		if len(field.OptionParents) > 0 && (field.Kind == "select" || field.Kind == "multi_select") {
			var ids []string
			if json.Unmarshal(filter.Value, &ids) == nil {
				if expanded, added := configmodel.ExpandOptionIDsFromParents(field.Options, field.OptionParents, ids); added {
					raw, err := json.Marshal(expanded)
					if err != nil {
						return "", nil, "", err
					}
					return kind, raw, "", nil
				}
			}
		}
	case "eq", "ne":
		if len(field.OptionParents) > 0 && field.Kind == "select" {
			var id string
			if json.Unmarshal(filter.Value, &id) == nil {
				if expanded, added := configmodel.ExpandOptionIDsFromParents(field.Options, field.OptionParents, []string{id}); added {
					raw, err := json.Marshal(expanded)
					if err != nil {
						return "", nil, "", err
					}
					return kind, raw, "", nil
				}
			}
		}
	}
	return kind, slices.Clone(filter.Value), "", nil
}
