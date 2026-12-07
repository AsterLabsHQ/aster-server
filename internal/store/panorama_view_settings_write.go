package store

import (
	"context"
	"database/sql"
	"slices"
)

func applyPanoramaSourceAndColumnEdit(ctx context.Context, tx *sql.Tx, actor Principal,
	stored, visible PanoramaView, edit PanoramaViewEditInput,
) (PanoramaView, error) {
	known := make(map[panoramaSettingsSourceKey]bool, len(visible.Sources))
	for _, source := range visible.Sources {
		known[panoramaSettingsSourceID(source)] = true
	}
	candidates := visible.Sources
	if edit.Sources != nil {
		candidates = append(slices.Clone(candidates), *edit.Sources...)
	}
	// Resolve the submitted filter for each source that appears on both sides.
	requested := make(map[panoramaSettingsSourceKey]PanoramaViewSource, len(candidates))
	var normalized []PanoramaViewSource
	for _, source := range candidates {
		key := panoramaSettingsSourceID(source)
		if _, exists := requested[key]; !exists {
			normalized = append(normalized, source)
		}
		requested[key] = source
	}
	for i, source := range normalized {
		normalized[i] = requested[panoramaSettingsSourceID(source)]
	}
	catalog, err := loadPanoramaSourceCatalog(ctx, tx, actor, normalized, false)
	if err != nil {
		return PanoramaView{}, err
	}
	access := panoramaSettingsMappingAccess{
		fields: make(panoramaSettingsVisibility, len(catalog)), completeSources: make(map[panoramaSettingsSourceKey]bool),
	}
	for _, entry := range catalog {
		fields, err := panoramaAuthorFields(ctx, entry.access, entry.kind)
		if panoramaSourceUnavailable(err) {
			continue
		}
		if err != nil {
			return PanoramaView{}, err
		}
		key := panoramaSettingsSourceID(entry.source)
		access.fields[key], access.completeSources[key] = fields, entry.access.admin
	}
	if edit.Sources != nil {
		replaced := make(map[panoramaSettingsSourceKey]bool, len(known))
		for key := range known {
			replaced[key] = true
		}
		for _, source := range *edit.Sources {
			key := panoramaSettingsSourceID(source)
			if _, allowed := access.fields[key]; !allowed {
				return PanoramaView{}, invalidPanoramaSource()
			}
			// Adding a slot with no visible prior value requires authority to
			// replace a stale stored value in that source's namespace.
			if !known[key] {
				if !access.completeSources[key] {
					return PanoramaView{}, invalidPanoramaSource()
				}
				replaced[key] = true
			}
		}
		prior := make([]PanoramaViewSource, 0, len(replaced))
		for _, source := range stored.Sources {
			if replaced[panoramaSettingsSourceID(source)] {
				prior = append(prior, source)
			}
		}
		stored.Sources = mergePanoramaVisibleSources(stored.Sources, prior, *edit.Sources)
	}
	var columns []PanoramaViewColumn
	if edit.Columns != nil {
		columns = *edit.Columns
	}
	stored.Columns, stored.ColumnKinds, err = mergePanoramaVisibleColumns(stored, visible, stored.Sources, columns, access)
	if err != nil {
		return PanoramaView{}, err
	}
	return stored, nil
}
