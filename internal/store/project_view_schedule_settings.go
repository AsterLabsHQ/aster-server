package store

import (
	"context"
	"reflect"
	"slices"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/viewskit"
)

type (
	ProjectViewScheduleSettings   = viewskit.ProjectViewScheduleSettings
	ProjectViewScheduleLevel      = viewskit.ProjectViewScheduleLevel
	ProjectViewScheduleNodeFilter = viewskit.ProjectViewScheduleNodeFilter
)

func (projection projectViewSettingsProjection) validateSubmittedScheduleColumns(ctx context.Context, input ViewInput,
	submitted *ProjectViewScheduleSettings, treeBinding string,
) error {
	if projection.access.admin || submitted == nil {
		return nil
	}
	fields, err := projection.readableFields(ctx, input.TypeID)
	if err != nil {
		return err
	}
	if viewScheduleColumnsUnreadable(submitted.Columns, fields) {
		return projectViewCriteriaForbidden()
	}
	if len(submitted.Levels) == 0 {
		return nil
	}
	tree, err := configengine.ResolveProjectTreeView(projection.catalog.Definition, SavedView{ViewInput: input, TreeBinding: treeBinding})
	if err != nil {
		return projectViewCriteriaForbidden()
	}
	for _, level := range submitted.Levels {
		fields, allowed, err := projection.treeLevelFields(ctx, configengine.ProjectTreeLevelType(tree, level.Level))
		if err != nil {
			return err
		}
		if !allowed || viewScheduleColumnsUnreadable(level.Columns, fields) {
			return projectViewCriteriaForbidden()
		}
	}
	return nil
}

func viewScheduleColumnsUnreadable(columns *[]string, readable map[string]bool) bool {
	return columns != nil && slices.ContainsFunc(*columns, func(id string) bool {
		return !projectViewSystemColumn(id) && !readable[id]
	})
}

func (projection projectViewSettingsProjection) prepareScheduleUpdate(ctx context.Context, stored, visible SavedView, input *ViewInput, replace bool) error {
	if replace {
		return nil
	}
	if input.Schedule == nil {
		if stored.Schedule != nil && input.Mode != "list" && input.Mode != projectViewModeTree {
			return projectViewCriteriaForbidden()
		}
		input.Schedule = stored.Schedule
		return nil
	}
	if stored.Schedule == nil || input.Schedule.ShowTasks != stored.Schedule.ShowTasks || input.Schedule.ShowDependencies != stored.Schedule.ShowDependencies ||
		(input.Schedule.NodeFilter != nil && !reflect.DeepEqual(input.Schedule.NodeFilter, visible.Schedule.NodeFilter)) {
		return projectViewCriteriaForbidden()
	}
	merged := *stored.Schedule
	var err error
	if input.Schedule.Columns != nil {
		if projection.access.admin {
			merged.Columns = input.Schedule.Columns
		} else {
			fields, err := projection.readableFields(ctx, stored.TypeID)
			if err != nil {
				return err
			}
			merged.Columns, err = mergeScopedProjectViewColumns(stored.Schedule.Columns, visible.Schedule.Columns, input.Schedule.Columns, fields)
			if err != nil {
				return err
			}
		}
	}
	if len(input.Schedule.Levels) != 0 {
		tree, err := configengine.ResolveProjectTreeView(projection.catalog.Definition, stored)
		if err != nil {
			if !reflect.DeepEqual(input.Schedule.Levels, visible.Schedule.Levels) {
				return projectViewCriteriaForbidden()
			}
		} else {
			merged.Levels, err = projection.mergeScheduleLevels(ctx, stored.Schedule, visible.Schedule, input.Schedule.Levels, tree)
			if err != nil {
				return err
			}
		}
	}
	input.Schedule, err = configengine.NormalizeProjectViewScheduleSettings(&merged, input.Mode)
	return err
}

func (projection projectViewSettingsProjection) mergeScheduleLevels(ctx context.Context, stored, visible *ProjectViewScheduleSettings,
	levels []ProjectViewScheduleLevel, tree ProjectHierarchyTree,
) ([]ProjectViewScheduleLevel, error) {
	merged := slices.Clone(stored.Levels)
	for _, level := range levels {
		if !projection.access.admin {
			fields, allowed, err := projection.treeLevelFields(ctx, configengine.ProjectTreeLevelType(tree, level.Level))
			if err != nil {
				return nil, err
			}
			if !allowed {
				return nil, projectViewCriteriaForbidden()
			}
			level.Columns, err = mergeScopedProjectViewColumns(stored.ColumnsForLevel(level.Level), visible.ColumnsForLevel(level.Level), level.Columns, fields)
			if err != nil {
				return nil, err
			}
		}
		index := slices.IndexFunc(merged, func(item ProjectViewScheduleLevel) bool { return item.Level == level.Level })
		if index < 0 {
			merged = append(merged, level)
		} else {
			merged[index] = level
		}
	}
	return merged, nil
}
