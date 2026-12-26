package model

import (
	"encoding/json"
	"slices"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

// An audit payload can contain fields that history must never expose.
var recordHistoryFields = map[string][]string{
	"work_item.created":                               {"typeId", "ownerId", "workflowId", "businessLineId", "displayCode", "origin", "importId"},
	"work_item.updated":                               {"titleChanged", "fieldIds", "origin", "importId"},
	"work_item.status_changed":                        {"previousStatus", "status"},
	"work_item.workflow_migrated":                     {"previousWorkflowId", "workflowId", "previousStatus", "status", "previousProjectRevision", "projectRevision", "previousSpaceReleaseRevision", "spaceReleaseRevision", "previousDefinitionSource", "definitionTemplateRevision"},
	eventmodel.RecordTypeChangedEvent:                 {"previousTypeId", "typeId", "previousStatus", "status", "statusCategory", "previousWorkflowId", "workflowId", "fieldIds", "droppedFieldIds"},
	"work_item.schedule_changed":                      {"previousSchedule", "schedule", "origin", "importId"},
	"work_item.assignees_changed":                     {"previousAssigneeIds", "assigneeIds", "origin", "importId"},
	"task.assignees_changed":                          {"previousAssigneeIds", "assigneeIds"},
	eventmodel.RecordBusinessLineChangedEvent:         {"previousBusinessLineId", "businessLineId"},
	eventmodel.RecordRolesChangedEvent:                {"roleIds"},
	eventmodel.RecordRoleAppearanceChangedEvent:       {"activatedRoleIds", "deactivatedRoleIds"},
	"work_item.archived":                              {"archivedAt"},
	"work_item.restored":                              {"previousArchivedAt"},
	eventmodel.RecordTerminatedEvent:                  {"terminatedAt", "reasonId", "note"},
	eventmodel.RecordResumedEvent:                     {"previousTerminatedAt", "note"},
	eventmodel.RecordFrozenEvent:                      {"frozenAt", "note"},
	eventmodel.RecordUnfrozenEvent:                    {"previousFrozenAt", "note"},
	eventmodel.RecordDeletedEvent:                     {"deletedAt"},
	eventmodel.RecordRecoveredEvent:                   {"previousDeletedAt"},
	eventmodel.RecordPlanBaselineCreatedEvent:         {"baselineId"},
	eventmodel.RecordPlanBaselineDeletedEvent:         {"baselineId"},
	"work_item.linked":                                {"relationId", "sourceId", "targetId"},
	"work_item.unlinked":                              {"relationId", "sourceId", "targetId"},
	"work_item.comment_created":                       {"recordId", "commentId", "commentRevision"},
	"work_item.comment_updated":                       {"recordId", "commentId", "commentRevision"},
	"work_item.comment_deleted":                       {"recordId", "commentId", "commentRevision"},
	eventmodel.RecordCommentMentionedEvent:            {"commentId", "commentRevision", "mentionMemberIds"},
	"work_item.node_activated":                        {"nodeId", "attempt", "workflowId"},
	"work_item.node_confirmed":                        {"nodeId", "attempt", "workflowId", "completed", "conclusionId", "conclusionRevised", "conclusionBlocked"},
	"work_item.node_completed":                        {"nodeId", "attempt", "workflowId", "selectedSuccessorIds", "confirmationOverridden", "completionTrigger", "conclusionId", "conclusionOutcome", "conclusionSource"},
	"work_item.node_returned":                         {"nodeId", "attempt", "workflowId", "targetNodeId", "targetAttempt", "delegated"},
	eventmodel.RecordNodeAssigneesChangedEvent:        {"nodeId", "workflowId"},
	RecordNodeConfirmationOverrideEvent:               {"nodeId", "attempt", "workflowId"},
	"work_item.node_confirmations_revoked":            {"attempts"},
	"work_item.plan_activity_dependencies_updated":    {"setCount", "removeCount"},
	"work_item.task_dependencies_updated":             {"setCount", "removeCount"},
	"work_item.cross_project_plan_dependency_updated": {"operation", "kind"},
}

func (entry RecordHistoryEntry) DisplayFields() []string {
	return slices.Clone(recordHistoryFields[entry.Type])
}

type HistoryEvent struct {
	Entry           RecordHistoryEntry
	ResourceType    string
	ResourceID      string
	CommentRecordID string
	LinkSourceID    string
	LinkTargetID    string
}

func IsAllowedRecordHistoryEventType(eventType string) bool {
	if _, ok := recordHistoryFields[eventType]; ok {
		return true
	}
	return eventmodel.IsRecordReviewElementEvent(eventType) || eventType == eventmodel.RecordReviewIssueRaisedEvent
}

func (row HistoryEvent) Allowed() bool {
	switch row.ResourceType {
	case "work_item":
		return row.Entry.Type != eventmodel.RecordFollowedEvent &&
			row.Entry.Type != eventmodel.RecordUnfollowedEvent &&
			row.Entry.Type != "work_item.cross_project_plan_date_rule_updated"
	case "record_comment":
		return row.Entry.Type == "work_item.comment_created" ||
			row.Entry.Type == "work_item.comment_updated" ||
			row.Entry.Type == "work_item.comment_deleted"
	case "record_link":
		return row.Entry.Type == "work_item.linked" || row.Entry.Type == "work_item.unlinked"
	default:
		return false
	}
}

// A link can appear twice, in descending work item order within an event.
func (row HistoryEvent) Targets(visibleRecords, visibleLinks, requestedVisible map[string]bool) []string {
	var targetRecordIDs []string
	switch row.ResourceType {
	case "work_item":
		if visibleRecords[row.ResourceID] {
			targetRecordIDs = []string{row.ResourceID}
		}
	case "record_comment":
		if visibleRecords[row.CommentRecordID] {
			targetRecordIDs = []string{row.CommentRecordID}
		}
	case "record_link":
		if !visibleLinks[row.Entry.ID] {
			return nil
		}
		if row.LinkSourceID != "" && (requestedVisible == nil || requestedVisible[row.LinkSourceID]) {
			targetRecordIDs = append(targetRecordIDs, row.LinkSourceID)
		}
		if row.LinkTargetID != "" && row.LinkTargetID != row.LinkSourceID && (requestedVisible == nil || requestedVisible[row.LinkTargetID]) {
			targetRecordIDs = append(targetRecordIDs, row.LinkTargetID)
		}
		if len(targetRecordIDs) == 2 && targetRecordIDs[0] < targetRecordIDs[1] {
			targetRecordIDs[0], targetRecordIDs[1] = targetRecordIDs[1], targetRecordIDs[0]
		}
	}
	return targetRecordIDs
}

func (row HistoryEvent) VisibleUpdate(readable map[string]bool) bool {
	raw := row.Entry.Data
	if readable == nil {
		return true
	}
	var details struct {
		TitleChanged *bool    `json:"titleChanged"`
		FieldIDs     []string `json:"fieldIds"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &details) != nil {
		return true
	}
	if details.TitleChanged == nil || *details.TitleChanged {
		return true
	}
	return slices.ContainsFunc(details.FieldIDs, func(id string) bool { return readable[id] })
}
