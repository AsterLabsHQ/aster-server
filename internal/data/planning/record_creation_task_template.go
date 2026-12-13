package planning

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func normalizeCreateRecordTaskTemplate(actor planningbiz.Actor, selection *workitemmodel.CreateRecordTaskTemplateInput) (*workitemmodel.CreateRecordTaskTemplateInput, error) {
	if selection == nil {
		return nil, nil
	}
	if selection.Skip {
		if selection.ID != "" || selection.ExpectedTemplateID != nil || selection.AnchorDate != "" || selection.AssigneeIDs != nil ||
			selection.ItemAssignments != nil || selection.ItemValues != nil || selection.ScheduleDirection != "" || selection.ExpectedCalendarRevision != nil ||
			selection.ExpectedBusinessLineDirectoryRevision != nil {
			return nil, planningbiz.Invalid("invalid_record_task_template", "跳过任务模板时不能指定模板或子任务参数")
		}
		return selection, nil
	}
	if selection.ID != "" && !configIdentifier.MatchString(selection.ID) {
		return nil, planningbiz.Invalid("invalid_record_task_template", "任务模板标识无效")
	}
	if expected := selection.ExpectedTemplateID; expected != nil &&
		(selection.ID != "" || (*expected != "" && !configIdentifier.MatchString(*expected))) {
		return nil, planningbiz.Invalid("invalid_record_task_template", "预期任务模板只适用于自动选择，且须为有效标识或空字符串")
	}
	input, err := normalizeTaskTemplateInput(actor, createRecordTaskTemplateApplyInput(selection))
	if err != nil {
		return nil, err
	}
	if selection.ID == "" && selection.ExpectedTemplateID == nil && input.AnchorDate == "" && len(input.AssigneeIDs) == 0 &&
		len(input.ItemAssignments) == 0 && len(input.ItemValues) == 0 && input.ExpectedBusinessLineDirectoryRevision == nil {
		return nil, nil
	}
	return &workitemmodel.CreateRecordTaskTemplateInput{
		ID: selection.ID, ExpectedTemplateID: selection.ExpectedTemplateID, AnchorDate: input.AnchorDate, AssigneeIDs: input.AssigneeIDs,
		ItemAssignments: workItemTaskTemplateAssignments(input.ItemAssignments), ItemValues: input.ItemValues, ScheduleDirection: input.ScheduleDirection,
		ExpectedCalendarRevision:              input.ExpectedCalendarRevision,
		ExpectedBusinessLineDirectoryRevision: input.ExpectedBusinessLineDirectoryRevision,
	}, nil
}

func workItemTaskTemplateAssignments(src map[string]TaskTemplateItemAssignments) map[string]workitemmodel.TaskTemplateItemAssignments {
	if src == nil {
		return nil
	}
	dst := make(map[string]workitemmodel.TaskTemplateItemAssignments, len(src))
	for k, v := range src {
		dst[k] = workitemmodel.TaskTemplateItemAssignments{
			AssigneeIDs:     v.AssigneeIDs,
			RoleAssignments: v.RoleAssignments,
		}
	}
	return dst
}

func planningTaskTemplateAssignments(src map[string]workitemmodel.TaskTemplateItemAssignments) map[string]TaskTemplateItemAssignments {
	if src == nil {
		return nil
	}
	dst := make(map[string]TaskTemplateItemAssignments, len(src))
	for k, v := range src {
		dst[k] = TaskTemplateItemAssignments{
			AssigneeIDs:     v.AssigneeIDs,
			RoleAssignments: v.RoleAssignments,
		}
	}
	return dst
}

func createRecordTaskTemplateApplyInput(input *workitemmodel.CreateRecordTaskTemplateInput) planningbiz.ApplyTaskTemplateInput {
	if input == nil {
		return planningbiz.ApplyTaskTemplateInput{}
	}
	return planningbiz.ApplyTaskTemplateInput{
		AnchorDate: input.AnchorDate, AssigneeIDs: input.AssigneeIDs,
		ItemAssignments: planningTaskTemplateAssignments(input.ItemAssignments), ItemValues: input.ItemValues, ScheduleDirection: input.ScheduleDirection,
		ExpectedCalendarRevision:              input.ExpectedCalendarRevision,
		ExpectedBusinessLineDirectoryRevision: input.ExpectedBusinessLineDirectoryRevision,
	}
}

func selectCreateRecordTaskTemplate(ctx context.Context, access planAccess, configRevision int64, parent workitemmodel.Record, selection *workitemmodel.CreateRecordTaskTemplateInput) (*configmodel.TaskTemplate, error) {
	if selection != nil && selection.Skip {
		return nil, nil
	}
	templates, err := loadTaskTemplates(ctx, access.tx, access.tenantID(), access.projectID, configRevision)
	if err != nil {
		return nil, err
	}
	if selection != nil && selection.ID != "" {
		index := slices.IndexFunc(templates, func(template configmodel.TaskTemplate) bool { return template.ID == selection.ID })
		if index < 0 {
			return nil, taskTemplateNotFound()
		}
		return visibleCreateTaskTemplate(ctx, access, templates[index], true)
	}
	guarded := selection != nil && selection.ExpectedTemplateID != nil
	template, err := matchCreateRecordTaskTemplate(ctx, access, parent, templates, guarded)
	if err != nil || selection == nil {
		return template, err
	}
	if expected := selection.ExpectedTemplateID; expected != nil {
		actual := ""
		if template != nil {
			actual = template.ID
		}
		if actual != *expected {
			return nil, conflict("stale_task_template_selection", "自动套用的任务模板已变化，请重新读取创建配置")
		}
	}
	if template == nil && (selection.AnchorDate != "" || len(selection.AssigneeIDs) > 0 ||
		len(selection.ItemAssignments) > 0 || len(selection.ItemValues) > 0 || selection.ExpectedBusinessLineDirectoryRevision != nil) {
		return nil, taskTemplateNotFound()
	}
	return template, nil
}

func filterVisibleTaskTemplates(ctx context.Context, access planAccess, templates []configmodel.TaskTemplate) ([]configmodel.TaskTemplate, error) {
	if len(templates) == 0 || access.admin {
		return templates, nil
	}
	visible, err := visibleTaskTemplateTypeIDs(ctx, access)
	if err != nil {
		return nil, err
	}
	filtered := slices.Clone(templates)
	return slices.DeleteFunc(filtered, func(template configmodel.TaskTemplate) bool {
		return !visible[template.ParentTypeID] || slices.ContainsFunc(template.Items, func(item configmodel.TaskTemplateItem) bool {
			return !visible[item.TypeID] || (access.actor.IsApplication() && item.AssigneeRoleID != "")
		})
	}), nil
}

func visibleCreateTaskTemplate(ctx context.Context, access planAccess, template configmodel.TaskTemplate, required bool) (*configmodel.TaskTemplate, error) {
	visible, err := filterVisibleTaskTemplates(ctx, access, []configmodel.TaskTemplate{template})
	if err != nil {
		return nil, err
	}
	if len(visible) == 0 {
		if required {
			return nil, taskTemplateNotFound()
		}
		return nil, nil
	}
	return &visible[0], nil
}

func matchCreateRecordTaskTemplate(ctx context.Context, access planAccess, parent workitemmodel.Record, templates []configmodel.TaskTemplate, guarded bool) (*configmodel.TaskTemplate, error) {
	matches, defaults, err := collectCreateRecordTaskTemplateCandidates(parent, templates, func(fieldID string) (bool, error) {
		return access.canReadTaskTemplateSelector(ctx, parent, fieldID, true)
	})
	if err != nil {
		return nil, err
	}
	visible, err := filterVisibleTaskTemplates(ctx, access, matches)
	if err != nil {
		return nil, err
	}
	if len(visible) > 0 {
		best := slices.MinFunc(visible, compareTaskTemplateCreateConditions)
		return &best, nil
	}
	for _, fallback := range defaults {
		if fallback == nil {
			continue
		}
		visible, err := visibleCreateTaskTemplate(ctx, access, *fallback, false)
		if err != nil || visible != nil {
			return visible, err
		}
	}
	if !guarded && (defaults[0] != nil || defaults[1] != nil) {
		// Guarded commands compare against the visible result, including no match.
		return nil, taskTemplateNotFound()
	}
	return nil, nil
}

// Defaults are ordered with the workflow-specific recipe before the type-wide recipe.
func collectCreateRecordTaskTemplateCandidates(parent workitemmodel.Record, templates []configmodel.TaskTemplate, canRead func(string) (bool, error)) ([]configmodel.TaskTemplate, [2]*configmodel.TaskTemplate, error) {
	var defaults [2]*configmodel.TaskTemplate
	matches := make([]configmodel.TaskTemplate, 0)
	for _, template := range templates {
		if template.ParentTypeID != parent.TypeID || !template.MatchesParentWorkflow(parent.WorkflowID) {
			continue
		}
		if template.DefaultOnCreate {
			if template.ParentWorkflowID != "" {
				defaults[0] = &template
			} else {
				defaults[1] = &template
			}
			continue
		}
		condition := template.CreateCondition
		if condition == nil {
			continue
		}
		if canRead != nil {
			allowed, err := canRead(condition.FieldID)
			if err != nil {
				return nil, defaults, err
			}
			if !allowed {
				continue
			}
		}
		var option string
		if json.Unmarshal(parent.Values[condition.FieldID], &option) == nil && option == condition.OptionID {
			matches = append(matches, template)
		}
	}
	return matches, defaults, nil
}

func compareTaskTemplateCreateConditions(a, b configmodel.TaskTemplate) int {
	if delta := a.CreateCondition.Priority - b.CreateCondition.Priority; delta != 0 {
		return delta
	}
	return len(b.ParentWorkflowID) - len(a.ParentWorkflowID)
}
