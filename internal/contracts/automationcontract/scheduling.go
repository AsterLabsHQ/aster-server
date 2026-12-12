package automationcontract

// ExecutorScopes returns the installation scopes required by the automation queues.
func ExecutorScopes() []string {
	return []string{"events:read", "work_items:read", "work_items:write"}
}

// IsNodeDeadline reports whether a deadline trigger is scheduled from a work item's node plan.
func IsNodeDeadline(trigger AutomationTrigger) bool {
	return trigger.EventType == "work_item.date_reached" && trigger.Deadline != nil &&
		(trigger.Deadline.Source == "node_planned_start" || trigger.Deadline.Source == "node_planned_due")
}

// IsNodeDwell reports whether a dwell trigger is scheduled from an active node attempt.
func IsNodeDwell(trigger AutomationTrigger) bool {
	return trigger.EventType == "work_item.dwell_elapsed" && trigger.Dwell != nil && trigger.Dwell.Source == "node"
}
