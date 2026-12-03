package store

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"
)

const maxProjectViewScheduleAssignees = 100

type ProjectViewScheduleSettings struct {
	Columns          *[]string                      `json:"columns,omitempty"`
	Levels           []ProjectViewScheduleLevel     `json:"levels,omitempty"`
	NodeFilter       *ProjectViewScheduleNodeFilter `json:"nodeFilter,omitempty"`
	ShowTasks        bool                           `json:"showTasks,omitempty"`
	ShowDependencies bool                           `json:"showDependencies,omitempty"`
}

type ProjectViewScheduleLevel struct {
	Level   int       `json:"level"`
	Columns *[]string `json:"columns"`
}

type ProjectViewScheduleNodeFilter struct {
	ScheduleRequired *bool    `json:"scheduleRequired,omitempty"`
	Name             string   `json:"name,omitempty"`
	Statuses         []string `json:"statuses,omitempty"`
	AssigneeIDs      []string `json:"assigneeIds,omitempty"`
	Scheduled        *bool    `json:"scheduled,omitempty"`
}

func (settings ProjectViewScheduleSettings) columns(level int) *[]string {
	if level == 1 {
		return settings.Columns
	}
	for _, override := range settings.Levels {
		if override.Level == level {
			return override.Columns
		}
	}
	return nil
}

func (settings *ProjectViewScheduleSettings) assignees() []string {
	if settings == nil || settings.NodeFilter == nil {
		return nil
	}
	return settings.NodeFilter.AssigneeIDs
}

func normalizeProjectViewScheduleSettings(settings *ProjectViewScheduleSettings, mode string) (*ProjectViewScheduleSettings, error) {
	if settings == nil {
		return nil, nil
	}
	if mode != "list" && mode != projectViewModeTree || mode != projectViewModeTree && len(settings.Levels) != 0 {
		return nil, invalid("invalid_view_schedule", "只有列表和树形视图可配置排期显示，只有树形视图可按层配置")
	}
	if len(settings.Levels) > maxProjectHierarchyTreeLevels {
		return nil, invalidViewScheduleLevel()
	}
	result := *settings
	var err error
	result.Columns, err = normalizeProjectViewColumns(settings.Columns)
	if err != nil {
		return nil, err
	}
	result.Levels = slices.Clone(settings.Levels)
	seen := make(map[int]bool, len(result.Levels))
	for i := range result.Levels {
		level := &result.Levels[i]
		if level.Level < 2 || level.Level > maxProjectHierarchyTreeLevels+1 || seen[level.Level] || level.Columns == nil {
			return nil, invalidViewScheduleLevel()
		}
		seen[level.Level] = true
		level.Columns, err = normalizeProjectViewColumns(level.Columns)
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(result.Levels, func(a, b ProjectViewScheduleLevel) int { return cmp.Compare(a.Level, b.Level) })
	result.NodeFilter, err = normalizeProjectViewScheduleNodeFilter(settings.NodeFilter)
	return &result, err
}

func normalizeProjectViewScheduleNodeFilter(filter *ProjectViewScheduleNodeFilter) (*ProjectViewScheduleNodeFilter, error) {
	if filter == nil {
		return nil, nil
	}
	result := *filter
	result.Name = strings.TrimSpace(result.Name)
	if result.Name != "" && !configText(result.Name, 120) || !validDefinitionIDs(result.AssigneeIDs, maxProjectViewScheduleAssignees) ||
		!validDefinitionIDs(result.Statuses, 5) || slices.ContainsFunc(result.Statuses, func(status string) bool {
		return status != nodeInactive && status != nodeWaiting && status != nodeActive && status != nodeCompleted && status != nodeSkipped
	}) {
		return nil, invalid("invalid_view_schedule_node_filter", "节点筛选须使用有效节点名称、状态及不重复的成员标识")
	}
	if result.ScheduleRequired == nil && result.Scheduled == nil && result.Name == "" && len(result.Statuses)+len(result.AssigneeIDs) == 0 {
		return nil, nil
	}
	result.Statuses = slices.Sorted(slices.Values(result.Statuses))
	result.AssigneeIDs = slices.Sorted(slices.Values(result.AssigneeIDs))
	return &result, nil
}

func invalidViewScheduleLevel() error {
	return invalid("invalid_view_schedule_level", "每组排期列须引用一个不重复的已显示子层")
}

func (catalog viewCatalog) validateSchedule(settings *ProjectViewScheduleSettings, tree ProjectHierarchyTree, rootFields map[string]Field) error {
	if settings == nil {
		return nil
	}
	if err := validateViewColumns(settings.Columns, rootFields); err != nil {
		return err
	}
	for _, id := range settings.assignees() {
		if !catalog.members[id] {
			return invalid("unknown_view_schedule_assignee", "请选择当前项目的节点负责人")
		}
	}
	for _, level := range settings.Levels {
		kind, exists := catalog.types[projectTreeLevelType(tree, level.Level)]
		if !exists || level.Level > len(tree.Levels)+1 {
			return invalidViewScheduleLevel()
		}
		if err := validateViewColumns(level.Columns, indexBy(kind.Fields, func(field Field) string { return field.ID })); err != nil {
			return err
		}
	}
	return nil
}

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
	tree, err := resolveProjectTreeView(projection.catalog.definition, SavedView{ViewInput: input, treeBinding: treeBinding})
	if err != nil {
		return projectViewCriteriaForbidden()
	}
	for _, level := range submitted.Levels {
		fields, allowed, err := projection.treeLevelFields(ctx, projectTreeLevelType(tree, level.Level))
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
		tree, err := resolveProjectTreeView(projection.catalog.definition, stored)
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
	input.Schedule, err = normalizeProjectViewScheduleSettings(&merged, input.Mode)
	return err
}

func (projection projectViewSettingsProjection) mergeScheduleLevels(ctx context.Context, stored, visible *ProjectViewScheduleSettings,
	levels []ProjectViewScheduleLevel, tree ProjectHierarchyTree,
) ([]ProjectViewScheduleLevel, error) {
	merged := slices.Clone(stored.Levels)
	for _, level := range levels {
		if !projection.access.admin {
			fields, allowed, err := projection.treeLevelFields(ctx, projectTreeLevelType(tree, level.Level))
			if err != nil {
				return nil, err
			}
			if !allowed {
				return nil, projectViewCriteriaForbidden()
			}
			level.Columns, err = mergeScopedProjectViewColumns(stored.columns(level.Level), visible.columns(level.Level), level.Columns, fields)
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

func rewriteProjectViewScheduleSettings(settings *ProjectViewScheduleSettings, rewrite func(kind, id string) string) *ProjectViewScheduleSettings {
	if settings == nil {
		return nil
	}
	result := *settings
	result.Columns = rewriteProjectViewColumns(result.Columns, rewrite)
	result.Levels = slices.Clone(result.Levels)
	for i := range result.Levels {
		result.Levels[i].Columns = rewriteProjectViewColumns(result.Levels[i].Columns, rewrite)
	}
	if result.NodeFilter != nil {
		filter := *result.NodeFilter
		filter.Statuses, filter.AssigneeIDs = slices.Clone(filter.Statuses), slices.Clone(filter.AssigneeIDs)
		if filter.Scheduled != nil {
			value := *filter.Scheduled
			filter.Scheduled = &value
		}
		if filter.ScheduleRequired != nil {
			value := *filter.ScheduleRequired
			filter.ScheduleRequired = &value
		}
		result.NodeFilter = &filter
	}
	return &result
}

func rewriteProjectViewColumns(input *[]string, rewrite func(kind, id string) string) *[]string {
	if input == nil {
		return nil
	}
	result := slices.Clone(*input)
	for i, id := range result {
		if rewrite != nil && !projectViewSystemColumn(id) {
			result[i] = rewrite(projectDefinitionField, id)
		}
	}
	return &result
}
