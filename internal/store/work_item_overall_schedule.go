package store

import "slices"

type WorkItemOverallSchedule struct {
	DateRangeFieldID string   `json:"dateRangeFieldId"`
	EstimateFieldID  string   `json:"estimateFieldId"`
	RoleIDs          []string `json:"roleIds"`
}

func cloneWorkItemOverallSchedule(value *WorkItemOverallSchedule) *WorkItemOverallSchedule {
	if value == nil {
		return nil
	}
	copied := *value
	copied.RoleIDs = slices.Clone(value.RoleIDs)
	return &copied
}

func validateWorkItemOverallSchedule(value *WorkItemOverallSchedule, isTask bool, fieldKind func(string) string, boundRole func(string) bool) error {
	if isTask {
		return invalid("invalid_work_item_overall_schedule", "子任务使用自身排期，不能绑定整体排期字段")
	}
	if !configIdentifier.MatchString(value.DateRangeFieldID) || fieldKind(value.DateRangeFieldID) != "date_range" ||
		!configIdentifier.MatchString(value.EstimateFieldID) || fieldKind(value.EstimateFieldID) != "number" {
		return invalid("invalid_work_item_overall_schedule", "整体排期须使用此工作项类型绑定的日期范围和数字字段")
	}
	if len(value.RoleIDs) == 0 || !validDefinitionIDs(value.RoleIDs, 80) ||
		slices.ContainsFunc(value.RoleIDs, func(id string) bool { return !boundRole(id) }) {
		return invalid("invalid_work_item_overall_schedule", "整体排期须使用 1 至 80 个不同且绑定到此工作项类型的角色")
	}
	return nil
}

func validateProjectDefinitionOverallSchedule(kind ProjectWorkItemType, fields map[string]ProjectField, roles map[string]ProjectRoleDefinition) error {
	if kind.OverallSchedule == nil {
		return nil
	}
	return validateWorkItemOverallSchedule(kind.OverallSchedule, kind.IsTask, func(id string) string {
		if !slices.ContainsFunc(kind.FieldBindings, func(binding ProjectFieldBinding) bool { return binding.FieldID == id }) {
			return ""
		}
		return fields[id].Kind
	}, func(id string) bool {
		_, defined := roles[id]
		return defined && slices.Contains(kind.RoleIDs, id)
	})
}

func validateProjectOverallSchedule(kind Type, definition *ProjectDefinition) error {
	if kind.OverallSchedule == nil {
		return nil
	}
	if definition == nil {
		return invalid("invalid_work_item_overall_schedule", "请通过工作项类型定义配置整体排期")
	}
	typeIndex := slices.IndexFunc(definition.Types, func(candidate ProjectWorkItemType) bool { return candidate.ID == kind.ID })
	if typeIndex < 0 {
		return invalid("invalid_work_item_overall_schedule", "整体排期须使用当前定义的工作项类型")
	}
	fields := indexBy(kind.Fields, func(field Field) string { return field.ID })
	roles := indexBy(definition.Roles, func(role ProjectRoleDefinition) string { return role.ID })
	return validateWorkItemOverallSchedule(kind.OverallSchedule, kind.IsTask || definition.Types[typeIndex].IsTask,
		func(id string) string { return fields[id].Kind },
		func(id string) bool {
			_, defined := roles[id]
			return defined && slices.Contains(definition.Types[typeIndex].RoleIDs, id)
		})
}
