package viewscontract

import (
	"encoding/json"
	"slices"
)

func (b ColumnBindings) Set(project, typeID, column string, binding ColumnBinding) {
	if b[project] == nil {
		b[project] = map[string]map[string]ColumnBinding{}
	}
	if b[project][typeID] == nil {
		b[project][typeID] = map[string]ColumnBinding{}
	}
	b[project][typeID][column] = binding
}

// FilterLabels collects select operands by logical column. The same operand
// may occur in a query filter and several independent conditional measures.
func FilterLabels(filters ...*RecordQueryFilter) map[string]map[string]bool {
	labels := map[string]map[string]bool{}
	var collect func(RecordQueryFilter)
	collect = func(f RecordQueryFilter) {
		for _, child := range f.All {
			collect(child)
		}
		for _, child := range f.Any {
			collect(child)
		}
		if f.Operator != "eq" && f.Operator != "ne" {
			return
		}
		var label string
		if json.Unmarshal(f.Value, &label) != nil {
			return
		}
		if labels[f.FieldID] == nil {
			labels[f.FieldID] = map[string]bool{}
		}
		labels[f.FieldID][label] = true
	}
	for _, filter := range filters {
		if filter != nil {
			collect(*filter)
		}
	}
	return labels
}

func MetricFilterLabels(input PanoramaMetricQueryInput) map[string]map[string]bool {
	filters := []*RecordQueryFilter{input.Filter}
	for _, m := range input.Measures {
		filters = append(filters, m.Filter)
	}
	return FilterLabels(filters...)
}

func BindColumn(fieldID, kind string, options map[string]string, labels map[string]bool) ColumnBinding {
	b := ColumnBinding{FieldID: fieldID, Kind: kind}
	if kind == "select" && len(labels) > 0 {
		b.Options = map[string][]string{}
		for label := range labels {
			b.Options[label] = []string{}
		}
		for id, label := range options {
			if labels[label] {
				b.Options[label] = append(b.Options[label], id)
			}
		}
		for _, ids := range b.Options {
			slices.Sort(ids)
		}
	}
	return b
}

// Retain overlays previous identities on a fresh capture. Editing a sort,
// search or measure must not silently rebind any surviving column or operand.
// Keep hidden mappings too, without resolving them under the editor's access.
func (b ColumnBindings) Retain(previous ColumnBindings, ids []string, labels map[string]map[string]bool) {
	for project, types := range previous {
		for kind, columns := range types {
			for id, prior := range columns {
				if !slices.Contains(ids, id) {
					continue
				}
				next := b[project][kind][id]
				next.FieldID, next.Kind = prior.FieldID, prior.Kind
				for label, options := range prior.Options {
					if !labels[id][label] {
						continue
					}
					if next.Options == nil {
						next.Options = map[string][]string{}
					}
					next.Options[label] = options
				}
				b.Set(project, kind, id, next)
			}
		}
	}
}
