package store

import (
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/definitionkit/configengine"
)

const (
	automationCollectionFilterStatus         = configengine.AutomationCollectionFilterStatus
	automationCollectionFilterStatusCategory = configengine.AutomationCollectionFilterStatusCategory
	automationCollectionFilterActiveNode     = configengine.AutomationCollectionFilterActiveNode
	automationCollectionFilterWorkflowNode   = configengine.AutomationCollectionFilterWorkflowNode
	automationCollectionFilterDateWindow     = configengine.AutomationCollectionFilterDateWindow
	automationCollectionDatePlannedStart     = configengine.AutomationCollectionDatePlannedStart
	automationCollectionDatePlannedDue       = configengine.AutomationCollectionDatePlannedDue
	automationCollectionDateField            = configengine.AutomationCollectionDateField
	automationCollectionDateNodePlannedStart = configengine.AutomationCollectionDateNodePlannedStart
	automationCollectionDateNodePlannedDue   = configengine.AutomationCollectionDateNodePlannedDue
	automationCollectionDateNodeCompleted    = configengine.AutomationCollectionDateNodeCompleted
)

type AutomationCollectionFilter = automationkit.AutomationCollectionFilter

func collectionFiltersNeedWorkflows(schedule *AutomationCollectionSchedule) bool {
	if schedule == nil {
		return false
	}
	for _, filter := range schedule.Filters {
		if configengine.AutomationCollectionFilterNeedsWorkflow(filter) {
			return true
		}
	}
	return false
}
