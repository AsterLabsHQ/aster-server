package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"slices"
)

func (s *Store) UpdatePanoramaView(ctx context.Context, actor Principal, viewID string, input PanoramaViewEditInput) (PanoramaView, error) {
	ctx = s.withSearchWriter(ctx)
	if !configIdentifier.MatchString(viewID) {
		return PanoramaView{}, invalid("invalid_panorama_view", "请选择有效的全景视图")
	}
	edit, err := normalizePanoramaViewEdit(input)
	if err != nil {
		return PanoramaView{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PanoramaView{}, err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return PanoramaView{}, err
	}
	before, err := loadEditablePanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}

	// Follow the existing team, project, home-space and group lock order.
	// Omitted protected sources and teams are carried without locking them.
	if edit.WorkloadTimelineDefaults != nil {
		visible, err := projectPanoramaViewDetail(ctx, tx, actor, before)
		if err != nil {
			return PanoramaView{}, err
		}
		teams := slices.Clone(edit.WorkloadTimelineDefaults.TeamIDs)
		if visible.WorkloadTimelineDefaults != nil {
			teams = append(teams, visible.WorkloadTimelineDefaults.TeamIDs...)
		}
		slices.Sort(teams)
		valid, err := lockPanoramaWorkloadDefaultTeams(ctx, tx, actor, before.SpaceID,
			&PanoramaWorkloadTimelineDefaults{TeamIDs: slices.Compact(teams)})
		if err != nil {
			return PanoramaView{}, err
		}
		if !valid {
			return PanoramaView{}, invalidPanoramaWorkloadTimelineDefaults()
		}
	}
	scopeBeforeLock, err := loadPanoramaSettingsVisibility(ctx, tx, actor, before.Sources)
	if err != nil {
		return PanoramaView{}, err
	}
	visibleSources := scopeBeforeLock.viewProjection(before).Sources
	var submitted []PanoramaViewSource
	if edit.Sources != nil {
		submitted = *edit.Sources
	}
	if err := lockPanoramaProjectsForWrite(ctx, tx, actor, visibleSources, submitted); err != nil {
		return PanoramaView{}, err
	}
	if _, err := panoramaSpaceAccess(ctx, tx, actor, before.SpaceID, "panorama_view.edit", true); err != nil {
		return PanoramaView{}, err
	}
	before, err = loadEditablePanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if err := lockPanoramaGroupCollaborator(ctx, tx, actor, before); err != nil {
		return PanoramaView{}, err
	}
	if err := lockPanoramaSourceGroupsForWrite(ctx, tx, actor, visibleSources, submitted); err != nil {
		return PanoramaView{}, err
	}
	current, err := projectPanoramaViewDetail(ctx, tx, actor, before)
	if err != nil {
		return PanoramaView{}, err
	}
	if current.Revision != edit.Revision {
		return PanoramaView{}, stalePanoramaViewRevision()
	}
	locked := make(map[panoramaSettingsSourceKey]bool, len(visibleSources)+len(submitted))
	for _, source := range visibleSources {
		locked[panoramaSettingsSourceID(source)] = true
	}
	for _, source := range submitted {
		locked[panoramaSettingsSourceID(source)] = true
	}
	for _, source := range current.Sources {
		if !locked[panoramaSettingsSourceID(source)] {
			// A grant may have appeared while the transaction acquired locks.
			// Retrying from the current view takes the same ordered locks.
			return PanoramaView{}, stalePanoramaViewRevision()
		}
	}
	next := before
	if edit.Name != nil {
		next.Name = *edit.Name
	}
	if edit.Sort != nil {
		next.Sort = *edit.Sort
	}
	if edit.Sources != nil || edit.Columns != nil {
		next, err = applyPanoramaSourceAndColumnEdit(ctx, tx, actor, next, current, edit)
		if err != nil {
			return PanoramaView{}, err
		}
	}
	if err := applyPanoramaDefaultsEdit(ctx, tx, actor, &next, current, edit); err != nil {
		return PanoramaView{}, err
	}

	data, err := marshalPanoramaViewSettings(next.PanoramaViewInput, next.columnKinds, next.WorkloadNavigationPublished)
	if err != nil {
		return PanoramaView{}, err
	}
	previous, err := marshalPanoramaViewSettings(before.PanoramaViewInput, before.columnKinds, before.WorkloadNavigationPublished)
	if err != nil {
		return PanoramaView{}, err
	}
	if bytes.Equal(previous, data) {
		return current, tx.Commit()
	}
	err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET settings=$5,revision=revision+1
		WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, before.SpaceID, before.ID, before.rowRevision, string(data)).Scan(&next.rowRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return PanoramaView{}, stalePanoramaViewRevision()
	}
	if err != nil {
		return PanoramaView{}, err
	}
	if edit.Sources != nil && next.Scope == viewScopeFixed {
		if err := prunePanoramaViewRecords(ctx, tx, actor.TenantID, before, next.Sources); err != nil {
			return PanoramaView{}, err
		}
	}
	if next.Name != before.Name {
		if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, "", "view", next.ID, next.Name); err != nil {
			return PanoramaView{}, err
		}
	}
	if err := s.appendPanoramaViewEvent(ctx, tx, actor, next, "space.panorama_view_updated"); err != nil {
		return PanoramaView{}, err
	}
	visible, err := projectPanoramaViewDetail(ctx, tx, actor, next)
	if err != nil {
		return PanoramaView{}, err
	}
	return visible, tx.Commit()
}

func loadEditablePanoramaView(ctx context.Context, tx *sql.Tx, actor Principal, viewID string) (PanoramaView, error) {
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if !view.CanEdit {
		return PanoramaView{}, panoramaViewEditForbidden()
	}
	return view, nil
}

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
	stored.Columns, stored.columnKinds, err = mergePanoramaVisibleColumns(stored, visible, stored.Sources, columns, access)
	if err != nil {
		return PanoramaView{}, err
	}
	return stored, nil
}

func applyPanoramaDefaultsEdit(ctx context.Context, tx *sql.Tx, actor Principal, next *PanoramaView,
	visible PanoramaView, edit PanoramaViewEditInput,
) error {
	complete := next.Visibility == "private" || next.CanManageAccess
	if edit.DefaultOperations != nil {
		if !complete && visible.DefaultOperations == nil {
			return panoramaViewEditForbidden()
		}
		next.DefaultOperations = nil
		if edit.DefaultOperations.active() {
			next.DefaultOperations = edit.DefaultOperations
		}
	}
	if edit.WorkloadTimelineDefaults != nil {
		if !complete && visible.WorkloadTimelineDefaults == nil {
			return panoramaViewEditForbidden()
		}
		defaults, err := normalizePanoramaWorkloadViewDefaults(edit.WorkloadTimelineDefaults)
		if err != nil {
			return err
		}
		next.WorkloadTimelineDefaults = defaults
		if defaults == nil {
			next.WorkloadNavigationPublished = false
		}
	}
	if edit.DefaultOperations == nil && edit.WorkloadTimelineDefaults == nil {
		return nil
	}
	scoped, err := projectPanoramaViewDetail(ctx, tx, actor, *next)
	if err != nil {
		return err
	}
	if edit.DefaultOperations != nil && next.DefaultOperations != nil && scoped.DefaultOperations == nil {
		return invalid("invalid_panorama_view_defaults", "默认筛选、排序或分组须使用当前可用的聚合列和匹配的比较值")
	}
	if edit.WorkloadTimelineDefaults != nil && next.WorkloadTimelineDefaults != nil && scoped.WorkloadTimelineDefaults == nil {
		return invalidPanoramaWorkloadTimelineDefaults()
	}
	return nil
}
