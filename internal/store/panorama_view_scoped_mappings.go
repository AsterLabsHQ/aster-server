package store

import (
	"maps"
	"slices"
	"strings"
)

type panoramaSettingsMappingAccess struct {
	fields panoramaSettingsVisibility
	// Complete authority must come from the source project or another
	// independent policy. It cannot depend on which mappings are stored.
	completeSources map[panoramaSettingsSourceKey]bool
}

// mergePanoramaVisibleColumns edits existing visible columns in place and
// appends new columns with system IDs. A nil request leaves columns untouched.
// The retained source list already includes the sources hidden from the editor.
// The field catalog covers both retained and submitted readable sources in
// the same locked snapshot that produced projected.
func mergePanoramaVisibleColumns(stored, projected PanoramaView, retained []PanoramaViewSource,
	requested []PanoramaViewColumn, access panoramaSettingsMappingAccess,
) ([]PanoramaViewColumn, map[string]string, error) {
	retainedKeys := make(map[panoramaSettingsSourceKey]bool, len(retained))
	for _, source := range retained {
		retainedKeys[panoramaSettingsSourceID(source)] = true
	}
	removed := make(map[panoramaSettingsSourceKey]bool)
	for _, source := range projected.Sources {
		key := panoramaSettingsSourceID(source)
		if !retainedKeys[key] {
			if !access.completeSources[key] {
				return nil, nil, invalid("panorama_view_source_removal_requires_authority", "移除来源须有该来源的完整映射管理权限")
			}
			removed[key] = true
		}
	}
	if requested == nil && len(removed) == 0 {
		return stored.Columns, stored.columnKinds, nil
	}

	visible := indexBy(projected.Columns, func(column PanoramaViewColumn) string { return column.ID })
	updates := make(map[string]PanoramaViewColumn, len(requested))
	var added []PanoramaViewColumn
	kinds := maps.Clone(stored.columnKinds)
	if kinds == nil {
		kinds = make(map[string]string)
	}
	for _, column := range requested {
		previous, known := visible[column.ID]
		if column.ID != "" && (!known || updates[column.ID].ID != "") {
			return nil, nil, invalidPanoramaScopedColumn()
		}
		if column.Mappings == nil {
			column.Mappings = previous.Mappings
		}
		if column.Name == "" {
			column.Name = previous.Name
		}
		column.Name = strings.TrimSpace(column.Name)
		column.OperationsKind = ""
		if !configText(column.Name, 120) || (column.ID == "" && len(column.Mappings) == 0) {
			return nil, nil, invalidPanoramaScopedColumn()
		}
		kind, err := access.validateScopedColumnMappings(column, previous, retainedKeys)
		if err != nil {
			return nil, nil, err
		}
		if column.ID == "" {
			column.ID, err = newSystemID()
			if err != nil {
				return nil, nil, err
			}
			added = append(added, column)
		} else {
			updates[column.ID] = column
		}
		kinds[column.ID] = kind
	}

	next := make([]PanoramaViewColumn, 0, len(stored.Columns)+len(added))
	for _, column := range stored.Columns {
		if previous, known := visible[column.ID]; requested != nil && known {
			update, keep := updates[column.ID]
			column.Mappings = mergePanoramaColumnMappings(column.Mappings, previous.Mappings, update.Mappings)
			if keep {
				column.Name = update.Name
			}
		}
		if len(removed) != 0 {
			column.Mappings = slices.DeleteFunc(slices.Clone(column.Mappings), func(mapping PanoramaViewColumnMapping) bool {
				return removed[panoramaSettingsMappingSourceID(mapping)]
			})
		}
		if len(column.Mappings) == 0 {
			delete(kinds, column.ID)
			continue
		}
		next = append(next, column)
	}
	return append(next, added...), kinds, nil
}

func invalidPanoramaScopedColumn() error {
	return invalid("invalid_panorama_view_column", "请选择可编辑的列及其可管理的来源映射")
}

func (access panoramaSettingsMappingAccess) validateScopedColumnMappings(column, prior PanoramaViewColumn,
	retained map[panoramaSettingsSourceKey]bool,
) (string, error) {
	known := make(map[panoramaSettingsSourceKey]bool, len(prior.Mappings))
	var kind string
	for _, mapping := range prior.Mappings {
		key := panoramaSettingsMappingSourceID(mapping)
		known[key] = true
		if kind == "" {
			kind = panoramaFieldKind(access.fields[key][mapping.FieldID])
		}
	}
	seen := make(map[panoramaSettingsSourceKey]bool, len(column.Mappings))
	for _, mapping := range column.Mappings {
		key := panoramaSettingsMappingSourceID(mapping)
		field := access.fields[key][mapping.FieldID]
		if !retained[key] || seen[key] || field.ID == "" ||
			(prior.ID != "" && !known[key] && !access.completeSources[key]) {
			return "", invalidPanoramaScopedColumn()
		}
		fieldKind := panoramaFieldKind(field)
		if kind != "" && kind != fieldKind {
			return "", invalidPanoramaScopedColumn()
		}
		kind = fieldKind
		seen[key] = true
	}
	return kind, nil
}

func mergePanoramaColumnMappings(stored, visible, requested []PanoramaViewColumnMapping) []PanoramaViewColumnMapping {
	known := make(map[panoramaSettingsSourceKey]bool, len(visible))
	for _, mapping := range visible {
		known[panoramaSettingsMappingSourceID(mapping)] = true
	}
	submitted := make(map[panoramaSettingsSourceKey]PanoramaViewColumnMapping, len(requested))
	for _, mapping := range requested {
		submitted[panoramaSettingsMappingSourceID(mapping)] = mapping
	}
	next := make([]PanoramaViewColumnMapping, 0, len(stored)+len(requested))
	for _, mapping := range stored {
		key := panoramaSettingsMappingSourceID(mapping)
		replacement, editing := submitted[key]
		if known[key] {
			if editing {
				next = append(next, replacement)
				delete(submitted, key)
			}
		} else if !editing {
			next = append(next, mapping)
		}
	}
	// New slots follow the request order even when one replaces a stale cell
	// that the actor has complete authority to manage.
	for _, mapping := range requested {
		if _, adding := submitted[panoramaSettingsMappingSourceID(mapping)]; adding {
			next = append(next, mapping)
		}
	}
	return next
}
