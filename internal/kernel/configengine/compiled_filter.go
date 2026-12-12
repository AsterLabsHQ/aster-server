package configengine

import (
	"encoding/json"
	"slices"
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
	case "contains":
		return kind, nil, value, nil
	case "lt", "lte", "gt", "gte":
		if field.Kind == "date" {
			return kind, nil, value, nil
		}
	}
	return kind, slices.Clone(filter.Value), "", nil
}
