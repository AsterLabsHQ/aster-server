package panorama

import (
	"context"
	"database/sql"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// CaptureColumnBindings reads only the authorized mappings of an already
// validated query. Prior identities take precedence for surviving operands.
func CaptureColumnBindings(sources []MetricSource, ids []string, labels map[string]map[string]bool, previous viewsmodel.ColumnBindings) viewsmodel.ColumnBindings {
	bindings := viewsmodel.ColumnBindings{}
	for _, src := range sources {
		for _, column := range ids {
			field, kind, options := src.ColumnFieldSpec(column)
			if field != "" {
				bindings.Set(src.ProjectID(), src.TypeID(), column, viewsmodel.BindColumn(field, kind, options, labels[column]))
			}
		}
	}
	bindings.Retain(previous, ids, labels)
	return bindings
}

// ValidColumnBindings checks only the authorized projection. A field that
// disappears due to permission filtering must not become an existence oracle.
func ValidColumnBindings(sources []MetricSource, ids []string, bindings viewsmodel.ColumnBindings, labels map[string]map[string]bool) bool {
	if bindings == nil {
		return true
	}
	for _, src := range sources {
		for _, id := range ids {
			bound, known := bindings[src.ProjectID()][src.TypeID()][id]
			field, kind, options := src.ColumnFieldSpec(id)
			if field == "" {
				if known && src.Admin() {
					return false
				}
				continue
			}
			if !known || field != bound.FieldID || kind != bound.Kind {
				return false
			}
			if kind == "select" {
				for operand := range labels[id] {
					if _, captured := bound.Options[operand]; !captured {
						return false
					}
				}
			}
			for _, optionIDs := range bound.Options {
				for _, option := range optionIDs {
					if _, ok := options[option]; !ok {
						return false
					}
				}
			}
		}
	}
	return true
}

// FilterOptionLabels returns the operands satisfied by each existing option
// ID. After a rename an old operand and an added one can refer to the same
// ID. An empty array still represents a set value for ne and is_set.
func FilterOptionLabels(options map[string]string, bindings viewsmodel.ColumnBindings, projectID, typeID, column string) map[string][]string {
	return FilterOptionLabelsWithParents(options, nil, bindings, projectID, typeID, column)
}

// FilterOptionLabelsWithParents includes ancestor option operands on every
// descendant so filtering by a parent option matches items holding its descendants.
func FilterOptionLabelsWithParents(options map[string]string, parents map[string]string, bindings viewsmodel.ColumnBindings, projectID, typeID, column string) map[string][]string {
	bound, saved := bindings[projectID][typeID][column]
	labels := make(map[string][]string, len(options))
	for id, current := range options {
		if !saved {
			labels[id] = []string{current}
			continue
		}
		labels[id] = []string{}
	}
	for operand, ids := range bound.Options {
		for _, id := range ids {
			if _, ok := labels[id]; ok {
				labels[id] = append(labels[id], operand)
			}
		}
	}
	if len(parents) > 0 {
		base := make(map[string][]string, len(labels))
		for id, operands := range labels {
			base[id] = slices.Clone(operands)
		}
		for id := range options {
			seen := map[string]bool{id: true}
			for parentID := parents[id]; parentID != "" && !seen[parentID]; parentID = parents[parentID] {
				seen[parentID] = true
				labels[id] = append(labels[id], base[parentID]...)
			}
		}
	}
	for id, operands := range labels {
		slices.Sort(operands)
		labels[id] = slices.Compact(operands)
	}
	return labels
}

func visibleColumnBindings(bindings viewsmodel.ColumnBindings, columns []PanoramaViewColumn) viewsmodel.ColumnBindings {
	if bindings == nil {
		return nil
	}
	result := viewsmodel.ColumnBindings{}
	for _, column := range columns {
		for _, mapping := range column.Mappings {
			p, k := mapping.ProjectID, mapping.TypeID
			b, ok := bindings[p][k][column.ID]
			if !ok || b.FieldID != mapping.FieldID {
				continue
			}
			result.Set(p, k, column.ID, b)
		}
	}
	return result
}

type readColumnBinding struct {
	Project, Type, Column string
	Binding               viewsmodel.ColumnBinding
}

// Sources and mappings in read stamps already have deterministic order.
func readColumnBindings(bindings viewsmodel.ColumnBindings, sources []ReadSourceStamp) []readColumnBinding {
	if bindings == nil {
		return nil
	}
	var out []readColumnBinding
	for _, src := range sources {
		for _, m := range src.Mappings {
			if b, ok := bindings[src.ProjectID][src.TypeID][m.ColumnID]; ok && b.FieldID == m.FieldID {
				out = append(out, readColumnBinding{src.ProjectID, src.TypeID, m.ColumnID, b})
			}
		}
	}
	return out
}

func bindPanoramaDefaults(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view *PanoramaView, rebind bool) error {
	stored := commandStoredView(*view)
	sources, err := loadPanoramaQuerySources(ctx, tx, actor.Subject, stored, false)
	if err != nil {
		return err
	}
	_, projected, kinds, err := panoramaRecordReadProjection(ctx, tx, actor.Subject, stored, sources)
	if err != nil {
		return err
	}
	operations := *stored.DefaultOperations
	if !validPanoramaDefaultOperations(operations, kinds) {
		if operations.Bindings != nil {
			// An editor may add columns without seeing all saved defaults.
			return nil
		}
		return errs.Invalid("invalid_panorama_view_defaults", "默认筛选、排序或分组须使用当前可用的聚合列和匹配的比较值")
	}
	ids, labels := panoramaOperationColumnIDs(operations), viewsmodel.FilterLabels(operations.Filter)
	fresh := CaptureColumnBindings(wrapMetricSources(projected), ids, labels, nil)
	previous := operations.Bindings
	if rebind {
		// Explicit rebind applies only to the editor's authorized projection.
		previous = viewsmodel.ColumnBindings{}
		for _, column := range stored.Columns {
			for _, m := range column.Mappings {
				prior, known := operations.Bindings[m.ProjectID][m.TypeID][column.ID]
				if _, visible := fresh[m.ProjectID][m.TypeID][column.ID]; known && !visible {
					previous.Set(m.ProjectID, m.TypeID, column.ID, prior)
				}
			}
		}
	}
	fresh.Retain(previous, ids, labels)
	// For a new sort or grouping the saved mapping already supplies the
	// field identity. Never resolve option labels in a hidden source.
	for _, column := range stored.Columns {
		if !slices.Contains(ids, column.ID) {
			continue
		}
		for _, m := range column.Mappings {
			if _, ok := fresh[m.ProjectID][m.TypeID][column.ID]; !ok {
				fresh.Set(m.ProjectID, m.TypeID, column.ID, viewsmodel.ColumnBinding{FieldID: m.FieldID, Kind: stored.ColumnKinds[column.ID]})
			}
		}
	}
	operations.Bindings = fresh
	view.DefaultOperations = (*PanoramaViewOperations)(&operations)
	return nil
}

// Only editors who also administer the source can see that a column has
// lost a mapping. Expose the logical column as a repair target, never the
// missing field ID, and keep the normal projection for every other reader.
func markUnavailableColumns(visible *PanoramaView, stored PanoramaView, sources []panoramaQuerySource) {
	if !visible.CanEdit {
		return
	}
	admin := map[panoramaSettingsSourceKey]panoramaQuerySource{}
	for _, src := range sources {
		if src.access.admin {
			admin[panoramaSettingsSourceID(src.source)] = src
		}
	}
	var ids []string
	var labels map[string]map[string]bool
	if stored.DefaultOperations != nil {
		labels = viewsmodel.FilterLabels(stored.DefaultOperations.Filter)
		ids = panoramaOperationColumnIDs(ViewOperations(*stored.DefaultOperations))
	}
	for _, column := range stored.Columns {
		for _, mapping := range column.Mappings {
			source, ok := admin[panoramaSettingsMappingSourceID(mapping)]
			if !ok {
				continue
			}
			if slices.ContainsFunc(source.mappings, func(m panoramaQueryColumn) bool { return m.id == column.ID }) &&
				(!slices.Contains(ids, column.ID) || ValidColumnBindings([]MetricSource{{raw: source}}, []string{column.ID}, stored.DefaultOperations.Bindings, labels)) {
				continue
			}
			i := slices.IndexFunc(visible.Columns, func(c PanoramaViewColumn) bool { return c.ID == column.ID })
			if i < 0 {
				visible.Columns = append(visible.Columns, PanoramaViewColumn{ID: column.ID, Name: column.Name, Unavailable: true})
			} else {
				visible.Columns[i].Unavailable = true
			}
			break
		}
	}
}
