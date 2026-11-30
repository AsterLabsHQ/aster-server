package store

import "slices"

const (
	automationCollectionFilterStatus         = "status"
	automationCollectionFilterStatusCategory = "status_category"
	automationCollectionFilterActiveNode     = "active_node"
	automationCollectionFilterWorkflowNode   = "workflow_node"
	automationCollectionFilterDateWindow     = "date_window"
	automationCollectionDatePlannedStart     = "planned_start_date"
	automationCollectionDatePlannedDue       = "planned_due_date"
	automationCollectionDateField            = "date_field"
	automationCollectionDateNodePlannedStart = "node_planned_start_date"
	automationCollectionDateNodePlannedDue   = "node_planned_due_date"
	automationCollectionDateNodeCompleted    = "node_completed_date"
)

type AutomationCollectionFilter struct {
	Kind       string   `json:"kind"`
	Operator   string   `json:"operator,omitempty"`
	WorkflowID string   `json:"workflowId,omitempty"`
	StatusIDs  []string `json:"statusIds,omitempty"`
	Categories []string `json:"categories,omitempty"`
	NodeIDs    []string `json:"nodeIds,omitempty"`
	Source     string   `json:"source,omitempty"`
	FromDays   *int     `json:"fromDays,omitempty"`
	ToDays     *int     `json:"toDays,omitempty"`
	FieldID    string   `json:"fieldId,omitempty"`
	NodeID     string   `json:"nodeId,omitempty"`
}

func cloneAutomationCollectionFilters(filters []AutomationCollectionFilter) []AutomationCollectionFilter {
	result := slices.Clone(filters)
	for i := range result {
		filter := &result[i]
		filter.StatusIDs = slices.Clone(filter.StatusIDs)
		filter.Categories = slices.Clone(filter.Categories)
		filter.NodeIDs = slices.Clone(filter.NodeIDs)
		if filter.FromDays != nil {
			value := *filter.FromDays
			filter.FromDays = &value
		}
		if filter.ToDays != nil {
			value := *filter.ToDays
			filter.ToDays = &value
		}
	}
	return result
}

func validateAutomationCollectionFilters(filters []AutomationCollectionFilter) error {
	for _, filter := range filters {
		if err := validateAutomationCollectionFilter(filter); err != nil {
			return err
		}
	}
	return nil
}

func validateAutomationCollectionFilter(filter AutomationCollectionFilter) error {
	// Consume the recognized fields, then reject fields from other variants.
	switch filter.Kind {
	case automationCollectionFilterStatus:
		if !validAutomationCollectionFilterOperator(filter.Operator) || len(filter.StatusIDs) == 0 ||
			!validDefinitionIDs(filter.StatusIDs, 50) || (filter.WorkflowID != "" && !configIdentifier.MatchString(filter.WorkflowID)) {
			return invalidAutomationDefinition("状态筛选须选择包含或排除，以及 1 至 50 个不同状态")
		}
		filter.Operator, filter.WorkflowID, filter.StatusIDs = "", "", nil
	case automationCollectionFilterStatusCategory:
		if !validAutomationCollectionFilterOperator(filter.Operator) || len(filter.Categories) == 0 || !validDefinitionIDs(filter.Categories, 3) {
			return invalidAutomationDefinition("状态类别筛选须选择包含或排除，以及至少一个不同类别")
		}
		for _, category := range filter.Categories {
			if category != "todo" && category != "in_progress" && category != "done" {
				return invalidAutomationDefinition("请选择有效的状态类别")
			}
		}
		filter.Operator, filter.Categories = "", nil
	case automationCollectionFilterActiveNode, automationCollectionFilterWorkflowNode:
		if !configIdentifier.MatchString(filter.WorkflowID) || len(filter.NodeIDs) == 0 || !validDefinitionIDs(filter.NodeIDs, 50) {
			return invalidAutomationDefinition("节点筛选须选择节点流及其中 1 至 50 个不同节点")
		}
		filter.WorkflowID, filter.NodeIDs = "", nil
	case automationCollectionFilterDateWindow:
		if filter.FromDays == nil || filter.ToDays == nil || *filter.FromDays < -365 || *filter.ToDays > 365 || *filter.FromDays > *filter.ToDays {
			return invalidAutomationDefinition("日期窗口须填写从 -365 至 365 天且顺序正确的起止偏移")
		}
		switch filter.Source {
		case automationCollectionDatePlannedStart, automationCollectionDatePlannedDue:
		case automationCollectionDateField:
			if !configIdentifier.MatchString(filter.FieldID) {
				return invalidAutomationDefinition("日期窗口须选择日期字段")
			}
			filter.FieldID = ""
		case automationCollectionDateNodePlannedStart, automationCollectionDateNodePlannedDue, automationCollectionDateNodeCompleted:
			if !configIdentifier.MatchString(filter.WorkflowID) || !configIdentifier.MatchString(filter.NodeID) {
				return invalidAutomationDefinition("节点日期窗口须选择节点流及单个节点")
			}
			filter.WorkflowID, filter.NodeID = "", ""
		default:
			return invalidAutomationDefinition("请选择日期窗口的日期来源")
		}
		filter.Source, filter.FromDays, filter.ToDays = "", nil, nil
	default:
		return invalidAutomationDefinition("请选择支持的定时集合筛选类型")
	}
	if filter.Operator != "" || filter.WorkflowID != "" || filter.StatusIDs != nil || filter.Categories != nil || filter.NodeIDs != nil ||
		filter.Source != "" || filter.FromDays != nil || filter.ToDays != nil || filter.FieldID != "" || filter.NodeID != "" {
		return invalidAutomationDefinition("定时集合筛选包含与所选类型或日期来源不兼容的选项")
	}
	return nil
}

func validAutomationCollectionFilterOperator(operator string) bool {
	return operator == "in" || operator == "not_in"
}

func collectionFiltersNeedWorkflows(schedule *AutomationCollectionSchedule) bool {
	return schedule != nil && slices.ContainsFunc(schedule.Filters, automationCollectionFilterNeedsWorkflow)
}

func automationCollectionFilterNeedsWorkflow(filter AutomationCollectionFilter) bool {
	return filter.Kind == automationCollectionFilterStatus || filter.WorkflowID != ""
}

func validateAutomationCollectionFilterReferences(filters []AutomationCollectionFilter, source Type, fields map[string]Field,
	definition *ProjectDefinition, checkWorkflow bool) error {
	for _, filter := range filters {
		if filter.Kind == automationCollectionFilterDateWindow && filter.Source == automationCollectionDateField {
			field := fields[filter.FieldID]
			if !automationFieldReadable(field) || field.Kind != "date" {
				return invalidAutomationDefinition("日期窗口须使用项目公开可读的实际日期字段")
			}
		}
	}
	if !checkWorkflow || !slices.ContainsFunc(filters, automationCollectionFilterNeedsWorkflow) {
		return nil
	}

	var workflowIDs []string
	if definition != nil {
		kind, err := configuredProjectType(*definition, source.ID)
		if err != nil {
			return err
		}
		workflowIDs = kind.WorkflowIDs
	}
	for _, filter := range filters {
		if !automationCollectionFilterNeedsWorkflow(filter) {
			continue
		}
		if len(workflowIDs) == 0 && filter.Kind == automationCollectionFilterStatus && filter.WorkflowID == "" &&
			source.Workflow != nil && automationWorkflowContainsCollectionStatuses(source.Workflow.Statuses, filter.StatusIDs) {
			continue
		}
		if !slices.Contains(workflowIDs, filter.WorkflowID) {
			return invalidAutomationDefinition("工作流筛选须选择工作项类型所绑定的工作流")
		}
		index := slices.IndexFunc(definition.Workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == filter.WorkflowID })
		if index < 0 {
			return invalidAutomationDefinition("请选择已配置的筛选工作流")
		}
		workflow := definition.Workflows[index]
		if filter.Kind == automationCollectionFilterStatus {
			if !automationWorkflowContainsCollectionStatuses(workflow.Statuses, filter.StatusIDs) {
				return invalidAutomationDefinition("状态筛选所选状态须属于同一个适用工作流")
			}
		} else if workflow.NodeFlow == nil || !automationWorkflowContainsTriggerNodes(workflow.NodeFlow,
			AutomationTrigger{NodeID: filter.NodeID, NodeIDs: filter.NodeIDs}) {
			return invalidAutomationDefinition("节点筛选所选节点须属于指定的节点流")
		}
	}
	return nil
}

func automationWorkflowContainsCollectionStatuses(statuses []WorkflowStatus, ids []string) bool {
	for _, id := range ids {
		if !slices.ContainsFunc(statuses, func(status WorkflowStatus) bool { return status.ID == id }) {
			return false
		}
	}
	return true
}
