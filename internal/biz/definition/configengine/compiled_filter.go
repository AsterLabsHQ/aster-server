package configengine

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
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
	FieldKind string          `json:"fieldKind,omitempty"`
	JSONKind  string          `json:"jsonKind,omitempty"`
	Operator  string          `json:"operator,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
	ValueText string          `json:"valueText,omitempty"`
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
		if field, ok := fields[filter.FieldID]; ok && field.Kind != "member" && field.Kind != "multi_member" {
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
		field, ok := fields[filter.FieldID]
		if !ok {
			return invalidRecordFilter("字段不属于当前工作项类型")
		}
		if filter.AnchorFieldID != "" {
			node.Op = "false"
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
			node.Op = "true"
		} else {
			node.Op = "leaf"
			node.Formula, node.FieldID, node.FieldKind = field.Formula, filter.FieldID, field.Kind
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
	}
	return kind, slices.Clone(filter.Value), "", nil
}
