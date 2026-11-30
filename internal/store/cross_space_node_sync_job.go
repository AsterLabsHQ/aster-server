package store

import "slices"

type crossSpaceNodeSyncJobData struct {
	Source crossSpaceNodeSyncSnapshot `json:"source"`
	Target crossSpaceNodeSyncSnapshot `json:"target"`
}

// Store fingerprints instead of copying node members or schedule data into jobs.
type crossSpaceNodeSyncSnapshot struct {
	FlowRevision    int64                        `json:"flowRevision"`
	Phase           string                       `json:"phase"`
	Attempt         int                          `json:"attempt"`
	MemberDigest    string                       `json:"memberDigest"`
	ScheduleDigest  string                       `json:"scheduleDigest,omitempty"`
	PlanRevision    int64                        `json:"planRevision,omitempty"`
	RecordRevision  int64                        `json:"-"`
	MemberIDs       []string                     `json:"-"`
	Schedule        *Schedule                    `json:"-"`
	Assignment      crossSpaceNodeSyncAssignment `json:"-"`
	sourceNode      ProjectWorkflowNode
	explicitMembers []string
}

type crossSpaceNodeSyncWriteAuthority struct {
	nodeID, workflowID, roleID   string
	before, members              []string
	recordRevision, planRevision int64
	revoked                      []recordNodeAttemptRef
}

func validCrossSpaceNodeSyncAudit(identity *crossSpaceSyncAuthority, eventType string, resource eventResource, data any, changes []RecordHistoryChange) bool {
	scope := identity.assignment
	if scope == nil || len(changes) != 0 || identity.nodeID != "" || identity.transitionTo != "" || len(identity.fieldIDs) > 0 {
		return false
	}
	if eventType == "work_item.plan_updated" {
		payload, ok := data.(map[string]any)
		return ok && len(payload) == 2 && resource.Type == "work_item_plan" && scope.planRevision > 0 &&
			resource.Revision == scope.planRevision && payload["planRevision"] == scope.planRevision &&
			payload["recordRevision"] == scope.recordRevision
	}
	if resource.Type != "work_item" || resource.Revision != scope.recordRevision ||
		scope.recordRevision < 1 || slices.Equal(scope.before, scope.members) {
		return false
	}
	switch eventType {
	case recordRolesChangedEvent:
		payload, ok := data.(map[string][]string)
		return ok && len(payload) == 1 && scope.roleID != "" && slices.Equal(payload["roleIds"], []string{scope.roleID})
	case "work_item.node_confirmations_revoked":
		payload, ok := data.(map[string][]recordNodeAttemptRef)
		return ok && len(payload) == 1 && len(scope.revoked) != 0 && slices.Equal(payload["attempts"], scope.revoked)
	case recordNodeAssigneesChangedEvent:
		if identity.assigneeRefill != nil {
			return scope.roleID != "" && identity.permitsAssigneeRefill(resource, data, changes)
		}
		payload, ok := data.(map[string]any)
		if !ok || len(payload) != 4 || scope.roleID != "" || payload["nodeId"] != scope.nodeID || payload["workflowId"] != scope.workflowID {
			return false
		}
		before, beforeOK := payload["previousMemberIds"].([]string)
		members, membersOK := payload["memberIds"].([]string)
		return beforeOK && membersOK && slices.Equal(before, scope.before) && slices.Equal(members, scope.members)
	default:
		return false
	}
}
