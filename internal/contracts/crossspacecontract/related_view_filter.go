package crossspacecontract

import (
	"encoding/json"
	"slices"

	"ones.local/backend/internal/platform/errs"
)

// RelatedViewFilterPolicy applies the work-item definition's scalar field and
// operand rules to cross-space filters without querying the workspace.
type RelatedViewFilterPolicy struct {
	SupportsField   func(string) bool
	SupportsAnchor  func(CrossSpaceRelatedViewFilter) bool
	NormalizeValue  func(json.RawMessage) (json.RawMessage, error)
	ValidateOperand func(CrossSpaceRelatedViewFilter) error
}

func invalidRelatedViewFilter(message string) error {
	return errs.Invalid("invalid_record_filter", message)
}

type CrossSpaceRelatedViewFilter struct {
	// Only the runtime resolver may supply identities from the pinned peer.
	BoundFieldID  string                        `json:"-"`
	BoundLabels   map[string]string             `json:"-"`
	All           []CrossSpaceRelatedViewFilter `json:"all,omitempty"`
	Any           []CrossSpaceRelatedViewFilter `json:"any,omitempty"`
	FieldKey      string                        `json:"fieldKey,omitempty"`
	FieldKind     string                        `json:"fieldKind,omitempty"`
	Operator      string                        `json:"operator,omitempty"`
	Value         json.RawMessage               `json:"value,omitempty"`
	AnchorFieldID string                        `json:"anchorFieldId,omitempty"`
}

func NormalizeRelatedViewFilter(filter *CrossSpaceRelatedViewFilter, allowAnchor bool, policy RelatedViewFilterPolicy) (*CrossSpaceRelatedViewFilter, error) {
	if filter == nil {
		return nil, nil
	}
	nodes := 0
	normalized, err := normalizeCrossSpaceRelatedFilterNode(*filter, 1, &nodes, allowAnchor, policy)
	if err != nil {
		return nil, err
	}
	return &normalized, nil
}

func normalizeCrossSpaceRelatedFilterNode(node CrossSpaceRelatedViewFilter, depth int, nodes *int, allowAnchor bool, policy RelatedViewFilterPolicy) (CrossSpaceRelatedViewFilter, error) {
	(*nodes)++
	if depth > 4 || *nodes > 32 {
		return CrossSpaceRelatedViewFilter{}, invalidRelatedViewFilter("跨空间筛选条件最多 4 层、32 个节点")
	}
	if node.All != nil || node.Any != nil {
		if (node.All != nil && node.Any != nil) || node.FieldKey != "" || node.FieldKind != "" || node.Operator != "" || node.Value != nil || node.AnchorFieldID != "" {
			return CrossSpaceRelatedViewFilter{}, invalidRelatedViewFilter("每个跨空间筛选节点只能是一个条件组或字段条件")
		}
		children, target := node.All, &node.All
		if node.Any != nil {
			children, target = node.Any, &node.Any
		}
		if len(children) == 0 || len(children) > 32-*nodes {
			return CrossSpaceRelatedViewFilter{}, invalidRelatedViewFilter("跨空间筛选条件组不能为空或超出节点数量上限")
		}
		group := make([]CrossSpaceRelatedViewFilter, len(children))
		for i, child := range children {
			var err error
			group[i], err = normalizeCrossSpaceRelatedFilterNode(child, depth+1, nodes, allowAnchor, policy)
			if err != nil {
				return CrossSpaceRelatedViewFilter{}, err
			}
		}
		*target = group
		return node, nil
	}
	if !ValidIdentifier(node.FieldKey) || !policy.SupportsField(node.FieldKind) {
		return CrossSpaceRelatedViewFilter{}, invalidRelatedViewFilter("跨空间筛选条件须使用有效字段标识符和摘要字段类型")
	}
	if node.AnchorFieldID != "" {
		if !allowAnchor || !policy.SupportsAnchor(node) {
			return CrossSpaceRelatedViewFilter{}, invalidRelatedViewFilter("当前工作项字段仅可用于同类型标量字段的相等比较，并且不能同时指定固定值")
		}
		return node, nil
	}
	switch node.Operator {
	case "is_empty", "is_set":
		if node.Value != nil {
			return CrossSpaceRelatedViewFilter{}, invalidRelatedViewFilter("为空和有值条件无需提供比较值")
		}
	case "eq", "ne", "lt", "lte", "gt", "gte", "contains":
		var err error
		node.Value, err = policy.NormalizeValue(node.Value)
		if err != nil {
			return CrossSpaceRelatedViewFilter{}, err
		}
	default:
		return CrossSpaceRelatedViewFilter{}, invalidRelatedViewFilter("筛选运算符不受支持")
	}
	if err := policy.ValidateOperand(node); err != nil {
		return CrossSpaceRelatedViewFilter{}, err
	}
	return node, nil
}

func CloneRelatedViewFilter(input *CrossSpaceRelatedViewFilter) *CrossSpaceRelatedViewFilter {
	if input == nil {
		return nil
	}
	filter := *input
	filter.Value = slices.Clone(filter.Value)
	filter.All = slices.Clone(filter.All)
	for i := range filter.All {
		filter.All[i] = *CloneRelatedViewFilter(&filter.All[i])
	}
	filter.Any = slices.Clone(filter.Any)
	for i := range filter.Any {
		filter.Any[i] = *CloneRelatedViewFilter(&filter.Any[i])
	}
	return &filter
}
