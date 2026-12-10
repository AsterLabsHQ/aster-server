package store

import (
	"context"
	"maps"
	"slices"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configengine"
)

type projectViewSettingsProjection struct {
	access       recordAccess
	catalog      configengine.ViewCatalog
	readable     map[string]map[string]bool
	visibleTypes map[string]bool
	role         string
}

func newProjectViewSettingsProjection(access recordAccess, catalog configengine.ViewCatalog, role string) projectViewSettingsProjection {
	access.admin = role == "admin"
	return projectViewSettingsProjection{
		access: access, catalog: catalog, readable: make(map[string]map[string]bool), visibleTypes: make(map[string]bool), role: role,
	}
}

func (projection projectViewSettingsProjection) metadata(ctx context.Context, view *SavedView) error {
	if !projection.access.admin {
		fields, err := projection.readableFields(ctx, view.TypeID)
		if err != nil {
			return err
		}
		view.ViewInput = projectSavedViewFieldSettings(view.ViewInput, fields)
		if view.Schedule != nil {
			schedule := *view.Schedule
			schedule.Columns = projectSavedViewFieldSettings(ViewInput{Columns: schedule.Columns}, fields).Columns
			if view.CriteriaAudience == projectViewCriteriaAdmins {
				schedule.NodeFilter = nil
			}
			view.Schedule = &schedule
		}
	}
	if view.Mode == projectViewModeTree {
		if err := projection.projectTreeSettings(ctx, view); err != nil {
			return err
		}
	}
	applyProjectViewCapabilities(view, projection.role)
	if view.CanDelete && !projection.access.actor.IsApplication() {
		view.LifecycleRevision = projectViewLifecycleRevision(projection.access.actor, projection.access.projectID, view.ID, false, view.Revision)
	}
	view.Stale = projection.catalog.ValidateSaved(*view) != nil
	if view.Mode == projectViewModeTree && view.Stale {
		view.CanQuery = false
	}
	revision, err := projectViewSettingsRevisionFor(projection.access, *view)
	view.SettingsRevision = revision
	return err
}

func (projection projectViewSettingsProjection) projectTreeSettings(ctx context.Context, view *SavedView) error {
	tree, err := configengine.ResolveProjectTreeView(projection.catalog.Definition, *view)
	if err != nil {
		view.TreeRevisionState = "stale"
		if view.Tree != nil && !projection.access.admin {
			settings := *view.Tree
			// The current type at this position may have a different field ACL
			// from the old type. A stale binding cannot project its old layers.
			settings.Levels = nil
			view.Tree = &settings
		}
		if view.Schedule != nil && !projection.access.admin {
			schedule := *view.Schedule
			schedule.Levels = nil
			view.Schedule = &schedule
		}
		return nil
	}
	view.TreeRevisionState = view.TreeBinding
	if projection.access.admin {
		return nil
	}
	settings := *view.Tree
	settings.Levels = nil
	var schedule *ProjectViewScheduleSettings
	if view.Schedule != nil {
		clone := *view.Schedule
		clone.Levels = nil
		schedule = &clone
	}
	for number, layer := range tree.Levels {
		fields, visible, err := projection.treeLevelFields(ctx, layer.TypeID)
		if err != nil {
			return err
		}
		if !visible {
			view.TreeRevisionState = ""
			continue
		}
		override := view.Tree.Level(number + 2)
		projected := projectSavedViewFieldSettings(ViewInput{Filter: override.Filter, FormulaSort: override.FormulaSort, Columns: override.Columns}, fields)
		override.Filter, override.FormulaSort, override.Columns = projected.Filter, projected.FormulaSort, projected.Columns
		if override.Filter != nil || override.FormulaSort != nil || override.Columns != nil || override.Sort != "" {
			settings.Levels = append(settings.Levels, override)
		}
		if schedule != nil {
			level := number + 2
			if columns := view.Schedule.ColumnsForLevel(level); columns != nil {
				visible := projectSavedViewFieldSettings(ViewInput{Columns: columns}, fields).Columns
				schedule.Levels = append(schedule.Levels, ProjectViewScheduleLevel{Level: level, Columns: visible})
			}
		}
	}
	view.Tree = &settings
	view.Schedule = schedule
	return nil
}

func (projection projectViewSettingsProjection) treeLevelFields(ctx context.Context, typeID string) (map[string]bool, bool, error) {
	if projection.access.admin {
		return nil, true, nil
	}
	visible, cached := projection.visibleTypes[typeID]
	if !cached {
		kind, exists := projection.catalog.Types[typeID]
		visible = exists && len(kind.ReadGroupIDs) == 0
		if exists && !visible {
			var err error
			visible, err = matchesPermissionGroup(ctx, projection.access.tx, projection.access.actor,
				permissionGroupScope{projectID: projection.access.projectID}, kind.ReadGroupIDs, projection.access.writing)
			if err != nil {
				return nil, false, err
			}
		}
		projection.visibleTypes[typeID] = visible
	}
	if !visible {
		return nil, false, nil
	}
	fields, err := projection.readableFields(ctx, typeID)
	return fields, true, err
}

func (projection projectViewSettingsProjection) readableFields(ctx context.Context, typeID string) (map[string]bool, error) {
	if cached, exists := projection.readable[typeID]; exists {
		return cached, nil
	}
	fields := indexBy(projection.catalog.Types[typeID].Fields, func(field Field) string { return field.ID })
	readable := make(map[string]bool, len(fields))
	var groups []string
	if projection.access.writing {
		var err error
		groups, err = lockProjectViewReadableGroups(ctx, projection.access, fields)
		if err != nil {
			return nil, err
		}
	}
	for id, field := range fields {
		// There is no record on which to prove a per-item role assignment.
		if projection.access.writing {
			readable[id] = !field.HasReadRestrictions() || matchesGroupIDs(groups, field.ReadGroupIDs)
			continue
		}
		ok, err := projection.access.allowsField(ctx, Record{TypeID: typeID}, fieldDefinitionAccess(field).read, false)
		if err != nil {
			return nil, err
		}
		readable[id] = ok
	}
	// An aggregate may traverse record or relation restrictions. Without a
	// concrete record projection, its values cannot authorize metadata.
	canRead := formulaReadabilityWithRollups(fields, func(id string) bool { return readable[id] },
		func(formulaRollupRef) bool { return false })
	visible := make(map[string]bool, len(readable))
	for id := range readable {
		if canRead(id) {
			visible[id] = true
		}
	}
	projection.readable[typeID] = visible
	return visible, nil
}

// Take shared locks only on relevant groups that currently grant this actor
// access, then recheck membership after waiting for a revocation.
func lockProjectViewReadableGroups(ctx context.Context, access recordAccess, fields map[string]Field) ([]string, error) {
	needed := make(map[string]bool)
	for _, field := range fields {
		for _, id := range field.ReadGroupIDs {
			needed[id] = true
		}
	}
	if len(needed) == 0 {
		return nil, nil
	}
	locked, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT g.id FROM tenant_permission_groups g WHERE g.tenant_id=$1 AND g.id=ANY($3::text[])
		AND `+authzsql.ActivePermissionGroup(authzsql.Param(1), authzsql.Param(4), authzsql.Param(2), authzsql.OneGroupID(authzsql.Ref("g.id")))+`
		ORDER BY g.id FOR SHARE OF g`, access.actor.TenantID, access.memberID(), slices.Sorted(maps.Keys(needed)), access.projectID)
	if err != nil || len(locked) == 0 {
		return nil, err
	}
	active, err := activePermissionGroupIDs(ctx, access.tx, access.actor, permissionGroupScope{projectID: access.projectID})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(locked, func(id string) bool { return !slices.Contains(active, id) }), nil
}

// This is a projection for settings responses. Queries still receive the
// original saved expression, including its exact grouping semantics.
func projectSavedViewFieldSettings(input ViewInput, fields map[string]bool) ViewInput {
	input.Filter = projectSavedViewFilter(input.Filter, fields)
	if input.FormulaSort != nil && !fields[input.FormulaSort.FieldID] {
		input.FormulaSort = nil
	}
	if input.GroupFieldID != "" && !fields[input.GroupFieldID] {
		input.GroupFieldID = ""
	}
	if input.Columns != nil {
		columns := slices.DeleteFunc(slices.Clone(*input.Columns), func(id string) bool {
			return !projectViewSystemColumn(id) && !fields[id]
		})
		input.Columns = &columns
	}
	return input
}

func projectViewSystemColumn(id string) bool {
	switch id {
	case "__status", "__assignees", "__schedule", "__type":
		return true
	default:
		return false
	}
}

func projectSavedViewFilter(filter *RecordQueryFilter, fields map[string]bool) *RecordQueryFilter {
	if filter == nil {
		return nil
	}
	if filter.FieldID != "" {
		if !fields[filter.FieldID] {
			return nil
		}
		return filter
	}
	children := filter.All
	if filter.Any != nil {
		children = filter.Any
	}
	visible := make([]RecordQueryFilter, 0, len(children))
	for i := range children {
		if child := projectSavedViewFilter(&children[i], fields); child != nil {
			visible = append(visible, *child)
		}
	}
	switch len(visible) {
	case 0:
		return nil
	case 1:
		return &visible[0]
	default:
		if filter.Any != nil {
			return &RecordQueryFilter{Any: visible}
		}
		return &RecordQueryFilter{All: visible}
	}
}
