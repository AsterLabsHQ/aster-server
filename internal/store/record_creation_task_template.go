package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

func normalizeCreateRecordTaskTemplate(actor Principal, selection *CreateRecordTaskTemplateInput) (*CreateRecordTaskTemplateInput, error) {
	if selection == nil {
		return nil, nil
	}
	if selection.Skip {
		if selection.ID != "" || selection.ExpectedTemplateID != nil || selection.AnchorDate != "" || selection.AssigneeIDs != nil ||
			selection.ItemAssignments != nil || selection.ItemValues != nil || selection.ScheduleDirection != "" || selection.ExpectedCalendarRevision != nil ||
			selection.ExpectedBusinessLineDirectoryRevision != nil {
			return nil, invalid("invalid_record_task_template", "跳过任务模板时不能指定模板或子任务参数")
		}
		return selection, nil
	}
	if selection.ID != "" && !configIdentifier.MatchString(selection.ID) {
		return nil, invalid("invalid_record_task_template", "任务模板标识无效")
	}
	if expected := selection.ExpectedTemplateID; expected != nil &&
		(selection.ID != "" || (*expected != "" && !configIdentifier.MatchString(*expected))) {
		return nil, invalid("invalid_record_task_template", "预期任务模板只适用于自动选择，且须为有效标识或空字符串")
	}
	input, err := normalizeTaskTemplateInput(actor, createRecordTaskTemplateApplyInput(selection))
	if err != nil {
		return nil, err
	}
	if selection.ID == "" && selection.ExpectedTemplateID == nil && input.AnchorDate == "" && len(input.AssigneeIDs) == 0 &&
		len(input.ItemAssignments) == 0 && len(input.ItemValues) == 0 && input.ExpectedBusinessLineDirectoryRevision == nil {
		return nil, nil
	}
	return &CreateRecordTaskTemplateInput{
		ID: selection.ID, ExpectedTemplateID: selection.ExpectedTemplateID, AnchorDate: input.AnchorDate, AssigneeIDs: input.AssigneeIDs,
		ItemAssignments: input.ItemAssignments, ItemValues: input.ItemValues, ScheduleDirection: input.ScheduleDirection,
		ExpectedCalendarRevision:              input.ExpectedCalendarRevision,
		ExpectedBusinessLineDirectoryRevision: input.ExpectedBusinessLineDirectoryRevision,
	}, nil
}

func createRecordTaskTemplateApplyInput(input *CreateRecordTaskTemplateInput) ApplyTaskTemplateInput {
	if input == nil {
		return ApplyTaskTemplateInput{}
	}
	return ApplyTaskTemplateInput{
		AnchorDate: input.AnchorDate, AssigneeIDs: input.AssigneeIDs,
		ItemAssignments: input.ItemAssignments, ItemValues: input.ItemValues, ScheduleDirection: input.ScheduleDirection,
		ExpectedCalendarRevision:              input.ExpectedCalendarRevision,
		ExpectedBusinessLineDirectoryRevision: input.ExpectedBusinessLineDirectoryRevision,
	}
}

func selectCreateRecordTaskTemplate(ctx context.Context, access recordAccess, configRevision int64, parent Record, selection *CreateRecordTaskTemplateInput) (*TaskTemplate, error) {
	if selection != nil && selection.Skip {
		return nil, nil
	}
	templates, err := loadTaskTemplates(ctx, access.tx, access.actor.TenantID, access.projectID, configRevision)
	if err != nil {
		return nil, err
	}
	if selection != nil && selection.ID != "" {
		index := slices.IndexFunc(templates, func(template TaskTemplate) bool { return template.ID == selection.ID })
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

func visibleCreateTaskTemplate(ctx context.Context, access recordAccess, template TaskTemplate, required bool) (*TaskTemplate, error) {
	visible, err := filterVisibleTaskTemplates(ctx, access.tx, access.actor, access.projectID, []TaskTemplate{template})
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

func matchCreateRecordTaskTemplate(ctx context.Context, access recordAccess, parent Record, templates []TaskTemplate, guarded bool) (*TaskTemplate, error) {
	matches, defaults, err := collectCreateRecordTaskTemplateCandidates(parent, templates, func(fieldID string) (bool, error) {
		return access.canReadTaskTemplateSelector(ctx, parent, fieldID, true)
	})
	if err != nil {
		return nil, err
	}
	visible, err := filterVisibleTaskTemplates(ctx, access.tx, access.actor, access.projectID, matches)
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
func collectCreateRecordTaskTemplateCandidates(parent Record, templates []TaskTemplate, canRead func(string) (bool, error)) ([]TaskTemplate, [2]*TaskTemplate, error) {
	var defaults [2]*TaskTemplate
	matches := make([]TaskTemplate, 0)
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

func compareTaskTemplateCreateConditions(a, b TaskTemplate) int {
	if delta := a.CreateCondition.Priority - b.CreateCondition.Priority; delta != 0 {
		return delta
	}
	return len(b.ParentWorkflowID) - len(a.ParentWorkflowID)
}

func (access recordAccess) canReadTaskTemplateSelector(ctx context.Context, parent Record, fieldID string, lock bool) (bool, error) {
	if access.admin {
		return true, nil
	}
	fields, err := access.fieldPolicies(ctx, parent.TypeID)
	if err != nil {
		return false, err
	}
	field, exists := fields[fieldID]
	if !exists {
		return false, nil
	}
	return access.allowsField(ctx, parent, field.read, lock)
}

func (s *Store) applyCreateRecordTaskTemplate(ctx context.Context, tx *sql.Tx, access recordAccess, actor Principal, projectID string, configRevision int64, parent Record, template TaskTemplate, options *CreateRecordTaskTemplateInput) (*CreatedTaskTemplateApplication, error) {
	input := createRecordTaskTemplateApplyInput(options)
	digest, err := taskTemplateRequestDigest(input)
	if err != nil {
		return nil, err
	}
	result, err := s.applyTaskTemplateInTransaction(ctx, tx, access, actor, projectID, parent, configRevision, template, input, digest, true)
	if err != nil {
		return nil, err
	}
	receipt := &CreatedTaskTemplateApplication{TemplateID: template.ID, TaskIDs: make([]string, 0, len(result.Items))}
	for _, task := range result.Items {
		receipt.TaskIDs = append(receipt.TaskIDs, task.ID)
	}
	return receipt, nil
}
