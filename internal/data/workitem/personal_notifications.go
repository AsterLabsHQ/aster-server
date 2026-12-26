package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

func appendPersonalNotificationsForEvent(ctx context.Context, tx *sql.Tx, writer notificationtx.Writer,
	header notificationmodel.NotificationEvent, event eventmodel.ProjectEvent,
) error {
	if event.Resource.Type != "work_item" || !workitembiz.ValidWorkItemID(event.Resource.ID) {
		return nil
	}
	switch event.Type {
	case "work_item.created":
		if writer.AppendWorkItemAssigned == nil {
			return nil
		}
		details, _ := event.Data.(map[string]any)
		assignees, _ := details["assigneeIds"].([]string)
		// An import can assign thousands of items at once; its initiator gets one summary.
		if len(assignees) == 0 || details["origin"] == "import" {
			return nil
		}
		return writer.AppendWorkItemAssigned(ctx, tx, notificationmodel.WorkItemAssignedWrite{
			Event: header, RecordID: event.Resource.ID, MemberIDs: assignees,
		})
	case recordAssigneesChangedEvent:
		if writer.AppendWorkItemAssigned == nil {
			return nil
		}
		added := addedMembersFromEvent(event.Data, "previousAssigneeIds", "assigneeIds")
		if len(added) == 0 {
			return nil
		}
		return writer.AppendWorkItemAssigned(ctx, tx, notificationmodel.WorkItemAssignedWrite{
			Event: header, RecordID: event.Resource.ID, MemberIDs: added,
		})
	case "work_item.node_activated":
		if writer.AppendWorkItemNodeAssigned == nil {
			return nil
		}
		details, _ := event.Data.(map[string]any)
		nodeID, _ := details["nodeId"].(string)
		attempt, _ := details["attempt"].(int)
		if !workitembiz.ConfigIdentifier.MatchString(nodeID) || attempt < 1 || details["origin"] == "import" {
			return nil
		}
		return writer.AppendWorkItemNodeAssigned(ctx, tx, notificationmodel.WorkItemNodeAssignedWrite{
			Event: header, RecordID: event.Resource.ID, NodeID: nodeID, Attempt: attempt,
		})
	case eventmodel.RecordNodeAssigneesChangedEvent:
		// Creation emits node_assignees_changed at revision 1 right before
		// node_activated; let node_activated send the single initial notice.
		if event.Resource.Revision <= 1 || writer.AppendWorkItemNodeAssigned == nil {
			return nil
		}
		details, _ := event.Data.(map[string]any)
		nodeID, _ := details["nodeId"].(string)
		added := addedMembersFromEvent(event.Data, "previousMemberIds", "memberIds")
		if !workitembiz.ConfigIdentifier.MatchString(nodeID) || len(added) == 0 {
			return nil
		}
		return writer.AppendWorkItemNodeAssigned(ctx, tx, notificationmodel.WorkItemNodeAssignedWrite{
			Event: header, RecordID: event.Resource.ID, NodeID: nodeID, MemberIDs: added,
		})
	case recordRolesChangedEvent:
		// Creation emits roles_changed at revision 1 right before node_activated.
		if event.Resource.Revision <= 1 || writer.AppendWorkItemNodeAssigned == nil {
			return nil
		}
		payload, ok := event.Data.(workitemmodel.RecordRolesChangedEventData)
		if !ok || payload.Before == nil || len(payload.RoleIDs) == 0 {
			return nil
		}
		beforeRoles, err := json.Marshal(payload.Before.RoleAssignments)
		if err != nil {
			return err
		}
		beforeInactive, err := json.Marshal(payload.Before.InactiveRoleIDs())
		if err != nil {
			return err
		}
		return writer.AppendWorkItemNodeAssigned(ctx, tx, notificationmodel.WorkItemNodeAssignedWrite{
			Event:                   header,
			RecordID:                event.Resource.ID,
			ChangedRoleIDs:          payload.RoleIDs,
			BeforeRolesJSON:         beforeRoles,
			BeforeInactiveRolesJSON: beforeInactive,
		})
	case "work_item.workflow_migrated":
		if writer.AppendWorkItemNodeAssigned == nil {
			return nil
		}
		details, _ := event.Data.(map[string]any)
		changes, _ := details["nodeChanges"].([]workitemmodel.RecordWorkflowMigrationNodeChange)
		var activated []string
		for _, change := range changes {
			if change.State == nodeActive && change.SourceState != nodeActive &&
				workitembiz.ConfigIdentifier.MatchString(change.TargetNodeID) &&
				!slices.Contains(activated, change.TargetNodeID) {
				activated = append(activated, change.TargetNodeID)
			}
		}
		if len(activated) == 0 {
			return nil
		}
		return writer.AppendWorkItemNodeAssigned(ctx, tx, notificationmodel.WorkItemNodeAssignedWrite{
			Event: header, RecordID: event.Resource.ID, NodeIDs: activated,
		})
	default:
		return nil
	}
}

func addedMembersFromEvent(data any, previousKey, currentKey string) []string {
	var previous, current []string
	switch payload := data.(type) {
	case map[string]any:
		previous, _ = payload[previousKey].([]string)
		current, _ = payload[currentKey].([]string)
	case map[string][]string:
		previous = payload[previousKey]
		current = payload[currentKey]
	default:
		return nil
	}
	if len(current) == 0 {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(current), func(id string) bool {
		return slices.Contains(previous, id)
	})
}
