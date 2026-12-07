package store

import "slices"

type panoramaSettingsSourceKey struct {
	projectID string
	typeID    string
}

func panoramaSettingsSourceID(source PanoramaViewSource) panoramaSettingsSourceKey {
	return panoramaSettingsSourceKey{projectID: source.ProjectID, typeID: source.TypeID}
}

func panoramaSettingsMappingSourceID(mapping PanoramaViewColumnMapping) panoramaSettingsSourceKey {
	return panoramaSettingsSourceKey{projectID: mapping.ProjectID, typeID: mapping.TypeID}
}

// The ability to read a source and the ability to read a mapping on that
// source are independent. A protected cell cannot remove a readable donor
// from the caller's settings or revision.
type panoramaSettingsVisibility map[panoramaSettingsSourceKey]map[string]Field

func (visibility panoramaSettingsVisibility) viewProjection(view PanoramaView) PanoramaView {
	view.Sources = slices.DeleteFunc(slices.Clone(view.Sources), func(source PanoramaViewSource) bool {
		_, visible := visibility[panoramaSettingsSourceID(source)]
		return !visible
	})
	view.Columns = slices.Clone(view.Columns)
	for i := range view.Columns {
		column := &view.Columns[i]
		column.Mappings = slices.DeleteFunc(slices.Clone(column.Mappings), func(mapping PanoramaViewColumnMapping) bool {
			field := visibility[panoramaSettingsMappingSourceID(mapping)][mapping.FieldID]
			return field.ID == "" || (view.ColumnKinds[column.ID] != "" && view.ColumnKinds[column.ID] != panoramaFieldKind(field))
		})
	}
	view.Columns = slices.DeleteFunc(view.Columns, func(column PanoramaViewColumn) bool {
		return len(column.Mappings) == 0
	})
	return view
}

// Replace only the previously visible source entries. Protected entries
// keep their stored value and relative order. All submitted source keys
// must already have passed the current source authorization check.
func mergePanoramaVisibleSources(stored, visible, submitted []PanoramaViewSource) []PanoramaViewSource {
	known := make(map[panoramaSettingsSourceKey]bool, len(visible))
	for _, source := range visible {
		known[panoramaSettingsSourceID(source)] = true
	}
	next := make([]PanoramaViewSource, 0, len(stored)+len(submitted))
	for _, source := range stored {
		if !known[panoramaSettingsSourceID(source)] {
			next = append(next, source)
			continue
		}
		if len(submitted) != 0 {
			next = append(next, submitted[0])
			submitted = submitted[1:]
		}
	}
	return append(next, submitted...)
}
