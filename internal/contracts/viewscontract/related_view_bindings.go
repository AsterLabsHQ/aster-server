package viewscontract

import "encoding/json"

// RelatedViewBindings indexes cross-space choices by source and logical
// column. Two sources can use the same portable key with different meanings.
type RelatedViewBindings map[string]map[string]RelatedViewBinding

type RelatedViewBinding struct {
	ProjectID string              `json:"projectId"`
	TypeID    string              `json:"typeId"`
	Revision  int64               `json:"revision"`
	FieldID   string              `json:"fieldId"`
	Options   map[string][]string `json:"options"`
}

// StoredRelatedViewOperations keeps private identities out of both the API
// and the editable definition, including when a client echoes its settings.
type StoredRelatedViewOperations struct {
	RecordRelatedViewOperations
	Choices RelatedViewBindings `json:"choiceBindings,omitempty"`
}

// Capture only the operands used by the filter. Preserve each surviving
// operand even when another condition, the sort or the grouping is edited.
func (current RelatedViewBindings) Capture(filter *RecordQueryFilter, previous RelatedViewBindings) RelatedViewBindings {
	if filter == nil || len(current) == 0 {
		return nil
	}
	result := RelatedViewBindings{}
	var visit func(RecordQueryFilter)
	visit = func(node RecordQueryFilter) {
		for _, child := range node.All {
			visit(child)
		}
		for _, child := range node.Any {
			visit(child)
		}
		if node.Operator != "eq" && node.Operator != "ne" && node.Operator != "contains" {
			return
		}
		var labels []string
		var label string
		if json.Unmarshal(node.Value, &label) == nil {
			labels = []string{label}
		} else if json.Unmarshal(node.Value, &labels) != nil {
			return
		}
		for source, columns := range current {
			id := node.FieldID
			choices, ok := columns[id]
			if !ok {
				continue
			}
			if result[source] == nil {
				result[source] = map[string]RelatedViewBinding{}
			}
			bound, exists := result[source][id]
			if !exists {
				bound = choices
				bound.Options = map[string][]string{}
				result[source][id] = bound
			}
			prior := previous[source][id]
			for _, operand := range labels {
				ids, saved := prior.Options[operand]
				if !saved || prior.ProjectID != choices.ProjectID || prior.TypeID != choices.TypeID ||
					prior.FieldID != choices.FieldID || prior.Revision != choices.Revision {
					ids = choices.Options[operand]
				}
				bound.Options[operand] = ids
			}
		}
	}
	visit(*filter)
	return result
}
