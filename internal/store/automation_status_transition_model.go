package store

import "slices"

func validateAutomationActionShape(trigger AutomationTrigger, action AutomationAction) error {
	switch action.Kind {
	case automationSendNotification:
		if action.ChannelID != "" {
			return invalidAutomationDefinition("站内通知使用成员收件人")
		}
		return validateAutomationNotificationAction(trigger, action)
	case automationSendChannelMessage:
		if !validSystemID(action.ChannelID) || action.Recipients != nil || action.TypeID != "" || action.Title != "" ||
			action.Values != nil || action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" {
			return invalidAutomationDefinition("外部通知动作只配置当前空间的渠道和通知模板")
		}
		return validateNotificationTemplate(action.NotificationTemplate, nil, false)
	}
	if action.Recipients != nil || action.NotificationTemplate != nil || action.ChannelID != "" {
		return invalidAutomationDefinition("收件人、渠道和模板用于通知动作")
	}
	if action.Kind != automationTransitionStatus {
		if action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" {
			return invalidAutomationDefinition("流程、来源状态和目标状态适用于状态流转动作")
		}
		return nil
	}
	if (action.WorkflowID != "" && !configIdentifier.MatchString(action.WorkflowID)) ||
		!configIdentifier.MatchString(action.FromStatusID) || !configIdentifier.MatchString(action.ToStatusID) || action.FromStatusID == action.ToStatusID {
		return invalidAutomationDefinition("请选择有效的状态流程和两个不同的流转状态")
	}
	if action.TypeID != "" || action.Title != "" || action.Values != nil {
		return invalidAutomationDefinition("状态流转动作使用触发工作项，无需填写类型、标题或字段值")
	}
	if trigger.EventType == "work_item.node_completed" || trigger.EventType == "work_item.node_activated" ||
		isAutomationNodeDeadline(trigger) || isAutomationNodeDwell(trigger) {
		return invalidAutomationDefinition("状态流转动作须使用适用于状态流程工作项的触发条件")
	}
	if trigger.WorkflowID != "" && trigger.WorkflowID != action.WorkflowID {
		return invalidAutomationDefinition("触发工作流须与状态流转动作的工作流一致")
	}
	if trigger.StatusID != "" && trigger.StatusID != action.FromStatusID {
		return invalidAutomationDefinition("触发状态须与状态流转动作的来源状态一致")
	}
	if trigger.Collection != nil && !automationCollectionCanMatchStatusTransition(trigger.Collection.Filters, action) {
		return invalidAutomationDefinition("定时集合筛选须允许状态流转动作的来源状态和工作流")
	}
	return nil
}

// Collection predicates are ANDed against the current record. The status
// predicate uses an exact workflow match, even for the unbound default.
func automationCollectionCanMatchStatusTransition(filters []AutomationCollectionFilter, action AutomationAction) bool {
	for _, filter := range filters {
		switch filter.Kind {
		case automationCollectionFilterActiveNode, automationCollectionFilterWorkflowNode:
			return false
		case automationCollectionFilterDateWindow:
			switch filter.Source {
			case automationCollectionDateNodePlannedStart, automationCollectionDateNodePlannedDue, automationCollectionDateNodeCompleted:
				return false
			}
		case automationCollectionFilterStatus:
			includesSource := slices.Contains(filter.StatusIDs, action.FromStatusID)
			if filter.WorkflowID != action.WorkflowID || (filter.Operator == "in" && !includesSource) || (filter.Operator == "not_in" && includesSource) {
				return false
			}
		}
	}
	return true
}

func validateAutomationStatusTransition(source Type, definition *ProjectDefinition, action AutomationAction) error {
	invalidEdge := func() error {
		return invalidAutomationDefinition("请选择触发工作项类型的状态流程和允许直接流转的状态，流转须省略角色要求和必填表单内容")
	}
	var workflowIDs []string
	if definition != nil {
		kind, err := configuredProjectType(*definition, source.ID)
		if err != nil {
			return err
		}
		workflowIDs = kind.WorkflowIDs
	}
	if action.WorkflowID == "" {
		if len(workflowIDs) != 0 {
			return invalidEdge()
		}
		workflow := source.Workflow
		if workflow == nil {
			workflow = defaultWorkflow()
		}
		if slices.Contains(workflow.Transitions, WorkflowTransition{From: action.FromStatusID, To: action.ToStatusID}) {
			return nil
		}
		return invalidEdge()
	}
	if !slices.Contains(workflowIDs, action.WorkflowID) {
		return invalidEdge()
	}
	index := slices.IndexFunc(definition.Workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == action.WorkflowID })
	if index < 0 || definition.Workflows[index].NodeFlow != nil {
		return invalidEdge()
	}
	workflow := definition.Workflows[index]
	for _, edge := range workflow.Transitions {
		if edge.From != action.FromStatusID || edge.To != action.ToStatusID || len(edge.RoleIDs) != 0 {
			continue
		}
		if edge.FormID == "" {
			return nil
		}
		form := definitionRecordForm(*definition, edge.FormID)
		if form != nil && form.Context == "transition" && form.TypeID == source.ID && len(form.RequiredRoleIDs) == 0 &&
			!slices.ContainsFunc(form.Fields, func(field ProjectFormField) bool { return field.Required || field.RequiredWhen != nil }) {
			return nil
		}
	}
	return invalidEdge()
}
