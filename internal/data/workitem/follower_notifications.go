package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

type followerNotificationSource struct {
	recordID   string
	commentID  string
	nodeID     string
	attempt    int
	roleChange workitemmodel.RecordRolesChangedEventData
}

func followerEventSource(event eventmodel.ProjectEvent) (followerNotificationSource, bool) {
	if event.Type == recordCommentCreatedEvent {
		details, _ := event.Data.(workitemmodel.RecordCommentEventData)
		if event.Resource.Type == "record_comment" && workitemmodel.ValidRecordCommentID(event.Resource.ID) && workitembiz.ValidWorkItemID(details.RecordID) {
			return followerNotificationSource{recordID: details.RecordID, commentID: event.Resource.ID}, true
		}
		return followerNotificationSource{}, false
	}
	if event.Resource.Type != "work_item" || !workitembiz.ValidWorkItemID(event.Resource.ID) {
		return followerNotificationSource{}, false
	}
	source := followerNotificationSource{recordID: event.Resource.ID}
	switch event.Type {
	case "work_item.status_changed", recordAssigneesChangedEvent,
		"work_item.archived", "work_item.restored",
		eventmodel.RecordTerminatedEvent, eventmodel.RecordResumedEvent,
		eventmodel.RecordFrozenEvent, eventmodel.RecordUnfrozenEvent,
		recordDeletedEvent, recordRecoveredEvent,
		eventmodel.RecordTypeChangedEvent:
		return source, true
	case "work_item.workflow_migrated":
		return followerWorkflowMigrationSource(source, event.Data)
	case "work_item.node_completed", "work_item.node_returned", eventmodel.RecordNodeAssigneesChangedEvent:
		details, _ := event.Data.(map[string]any)
		source.nodeID, _ = details["nodeId"].(string)
		source.attempt, _ = details["attempt"].(int)
		return source, workitembiz.ConfigIdentifier.MatchString(source.nodeID)
	case recordRolesChangedEvent:
		if event.Resource.Revision < 1 {
			return source, false
		}
		if payload, ok := event.Data.(workitemmodel.RecordRolesChangedEventData); ok {
			source.roleChange = payload
		} else {
			roleIDs, _, _ := workitemmodel.RoleChangeEventPayload(event.Data)
			source.roleChange = workitemmodel.RecordRolesChangedEventData{RoleIDs: roleIDs}
		}
		return source, len(source.roleChange.RoleIDs) != 0
	default:
		return followerNotificationSource{}, false
	}
}

func followerWorkflowMigrationSource(source followerNotificationSource, data any) (followerNotificationSource, bool) {
	details, _ := data.(map[string]any)
	previous, _ := details["previousStatus"].(string)
	current, _ := details["status"].(string)
	changes, _ := details["nodeChanges"].([]workitemmodel.RecordWorkflowMigrationNodeChange)
	completed := 0
	for _, change := range changes {
		if change.State == nodeCompleted && change.Disposition == migratedNodeComplete && workitembiz.ConfigIdentifier.MatchString(change.TargetNodeID) {
			source.nodeID = change.TargetNodeID
			completed++
		}
	}
	if completed > 1 {
		// A notice represents the migration as a whole when several nodes finish.
		source.nodeID = ""
	}
	return source, completed > 0 || (previous != "" && current != "" && previous != current)
}

func appendFollowerNotificationsForEvent(ctx context.Context, tx *sql.Tx, writer notificationtx.Writer, header notificationmodel.NotificationEvent, event eventmodel.ProjectEvent) error {
	source, supported := followerEventSource(event)
	if !supported || writer.AppendFollowerNotifications == nil {
		return nil
	}
	input := notificationtx.FollowerWrite{Event: header, RecordID: source.recordID, CommentID: source.commentID, NodeID: source.nodeID, Attempt: source.attempt}
	if event.Type == recordRolesChangedEvent {
		input.RoleChangeCheck = func(ctx context.Context, tx *sql.Tx) (bool, error) {
			return followerLinkedNodeAssignmentChanged(ctx, tx, event, source)
		}
	}
	return writer.AppendFollowerNotifications(ctx, tx, input)
}

func followerLinkedNodeAssignmentChanged(ctx context.Context, tx *sql.Tx, event eventmodel.ProjectEvent, source followerNotificationSource) (bool, error) {
	flow, err := recordNodeFlow(ctx, tx, event.TenantID, event.ProjectID, source.recordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return false, err
	}
	affected := slices.DeleteFunc(slices.Clone(flow.NodeFlow.Nodes), func(node configmodel.ProjectWorkflowNode) bool {
		return node.Completion == automaticNodeCompletion || effectiveNodeAssigneeMode(node) == nodeAssigneeModeDirect ||
			!slices.ContainsFunc(node.RoleIDs, func(id string) bool { return slices.Contains(source.roleChange.RoleIDs, id) })
	})
	if len(affected) == 0 {
		return false, nil
	}
	if source.roleChange.Before == nil {
		// Member cleanup events report which roles were removed, without an old roster.
		return true, nil
	}
	beforeRecord := *source.roleChange.Before
	current, err := findFullRecordIncludingArchived(ctx, tx, event.TenantID, event.ProjectID, source.recordID)
	if err != nil {
		return false, err
	}
	var selected map[string][]string
	var previousScopedEditors []string
	if slices.ContainsFunc(affected, func(node configmodel.ProjectWorkflowNode) bool {
		return effectiveNodeAssigneeMode(node) == nodeAssigneeModeRoleScope
	}) {
		selected, err = loadRecordNodeAssigneeSets(ctx, tx, event.TenantID, event.ProjectID, source.recordID)
		if err != nil {
			return false, err
		}
		var candidates []string
		for _, node := range affected {
			if effectiveNodeAssigneeMode(node) == nodeAssigneeModeRoleScope {
				candidates = append(candidates, selected[node.ID]...)
			}
		}
		previousScopedEditors, err = followerPreviousNodeAssignableEditors(ctx, tx, event.TenantID, event.ProjectID,
			beforeRecord, candidates)
		if err != nil {
			return false, err
		}
	}
	for _, node := range affected {
		var before map[string]bool
		if effectiveNodeAssigneeMode(node) == nodeAssigneeModeRoleScope {
			before = workitemmodel.RecordNodeAssigneesFromEditors(beforeRecord.RoleAssignments, node, selected[node.ID], previousScopedEditors)
		} else {
			before, _, err = resolveRecordNodeAssigneesWithReady(ctx, tx, event.TenantID, event.ProjectID, source.recordID,
				beforeRecord.RoleAssignments, node, nil)
			if err != nil {
				return false, err
			}
		}
		after, _, err := resolveRecordNodeAssigneesWithReady(ctx, tx, event.TenantID, event.ProjectID, source.recordID,
			current.RoleAssignments, node, selected[node.ID])
		if err != nil || !maps.Equal(before, after) {
			return err == nil, err
		}
	}
	return false, nil
}

// Roles can confer both node assignment and read access. Use the pre-edit
// values and participant roster when checking the previously eligible editors.
func followerPreviousNodeAssignableEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	previous workitembiz.Record, memberIDs []string,
) ([]string, error) {
	if len(memberIDs) == 0 {
		return nil, nil
	}
	values, err := json.Marshal(previous.Values)
	if err != nil {
		return nil, err
	}
	roles, err := json.Marshal(previous.RoleAssignments)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members member ON (member.tenant_id,member.id)=(pm.tenant_id,pm.member_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(pm.tenant_id,pm.project_id,$3)
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		CROSS JOIN LATERAL (
			SELECT COALESCE(r.created_by_member_id=pm.member_id,false) OR pm.member_id=ANY($6::text[])
				OR EXISTS (SELECT 1 FROM jsonb_each(COALESCE(NULLIF($7::jsonb,'null'::jsonb),'{}'::jsonb)) assignment(role_id,members)
					WHERE assignment.members ? pm.member_id) AS participant
		) candidate
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND pm.member_id=ANY($4::text[])
			AND pm.role IN ('admin','editor') AND member.disabled_at IS NULL AND r.deleted_at IS NULL
			AND (pm.role='admin' OR (
				(cardinality(kind.read_group_ids)=0 OR `+authzsql.ActivePermissionGroup(authzsql.Ref("r.tenant_id"), authzsql.Ref("r.project_id"), authzsql.Ref("pm.member_id"), authzsql.GroupIDsColumn(authzsql.Table("kind")))+`)
				AND (kind.visibility='project' OR candidate.participant)
				AND project_record_audience_path_allows_with_candidate(r.tenant_id,r.project_id,r.id,r.created_by_member_id,
					$5::jsonb,kind.visibility_rules,pm.member_id,ARRAY[r.id],candidate.participant,$6::text[],$7::jsonb)))`,
		tenantID, projectID, previous.ID, memberIDs, string(values), validate.SliceOrEmpty(previous.AssigneeIDs), string(roles))
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}
