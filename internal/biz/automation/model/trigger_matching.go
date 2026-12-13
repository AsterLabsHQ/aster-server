package model

import (
	"encoding/json"
	"slices"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

// TriggerMatchesEvent applies a published rule's selectors to a visible scoped event.
func TriggerMatchesEvent(trigger AutomationTrigger, event eventmodel.SubscriptionEvent) bool {
	if event.Type != trigger.EventType {
		return false
	}
	if trigger.EventType == "work_item.created" && !trigger.IncludeImported {
		var origin string
		if json.Unmarshal(event.Data["origin"], &origin) == nil && origin == "import" {
			return false
		}
	}
	for _, selector := range []struct{ key, value string }{
		{"status", trigger.StatusID}, {"nodeId", trigger.NodeID}, {"workflowId", trigger.WorkflowID},
	} {
		if selector.value != "" {
			var actual string
			if json.Unmarshal(event.Data[selector.key], &actual) != nil || actual != selector.value {
				return false
			}
		}
	}
	if trigger.FieldID == "" {
		return true
	}
	var changed []string
	return json.Unmarshal(event.Data["fieldIds"], &changed) == nil && slices.Contains(changed, trigger.FieldID)
}
