package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"ones.local/backend/internal/authzsql"
)

const followerNotificationKind = "followed_work_item"

const recordCommentCreatedEvent = "work_item.comment_created"

type followerNotificationSource struct {
	recordID   string
	commentID  string
	nodeID     string
	attempt    int
	roleChange crossSpaceNodeSyncTrigger
}

func followerEventSource(event eventEnvelope) (followerNotificationSource, bool) {
	if event.Type == recordCommentCreatedEvent {
		details, _ := event.Data.(map[string]string)
		if event.Resource.Type == "record_comment" && validRecordCommentID(event.Resource.ID) && ValidWorkItemID(details["recordId"]) {
			return followerNotificationSource{recordID: details["recordId"], commentID: event.Resource.ID}, true
		}
		return followerNotificationSource{}, false
	}
	if event.Resource.Type != "work_item" || !ValidWorkItemID(event.Resource.ID) {
		return followerNotificationSource{}, false
	}
	source := followerNotificationSource{recordID: event.Resource.ID}
	switch event.Type {
	case "work_item.status_changed", recordAssigneesChangedEvent,
		"work_item.archived", "work_item.restored", recordDeletedEvent, recordRecoveredEvent:
		return source, true
	case "work_item.workflow_migrated":
		return followerWorkflowMigrationSource(source, event.Data)
	case "work_item.node_completed", "work_item.node_returned", recordNodeAssigneesChangedEvent:
		details, _ := event.Data.(map[string]any)
		source.nodeID, _ = details["nodeId"].(string)
		source.attempt, _ = details["attempt"].(int)
		return source, configIdentifier.MatchString(source.nodeID)
	case recordRolesChangedEvent:
		source.roleChange = crossSpaceNodeSyncEvent(event.Type, event.Resource, event.Data)
		return source, len(source.roleChange.roleIDs) != 0
	default:
		return followerNotificationSource{}, false
	}
}

func followerWorkflowMigrationSource(source followerNotificationSource, data any) (followerNotificationSource, bool) {
	details, _ := data.(map[string]any)
	previous, _ := details["previousStatus"].(string)
	current, _ := details["status"].(string)
	changes, _ := details["nodeChanges"].([]RecordWorkflowMigrationNodeChange)
	completed := 0
	for _, change := range changes {
		if change.State == nodeCompleted && change.Disposition == migratedNodeComplete && configIdentifier.MatchString(change.TargetNodeID) {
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

func appendFollowerNotificationsForEvent(ctx context.Context, tx *sql.Tx, event eventEnvelope) error {
	source, supported := followerEventSource(event)
	if !supported {
		return nil
	}
	recipients, err := queryRows(ctx, tx, scanMemberNotificationScopeID, followerNotificationRecipientsQuery,
		event.TenantID, event.ProjectID, source.recordID, event.Actor.MemberID, event.Type == recordDeletedEvent, source.commentID)
	if err != nil || len(recipients) == 0 {
		return err
	}
	if event.Type == recordRolesChangedEvent {
		changed, err := followerLinkedNodeAssignmentChanged(ctx, tx, event, source)
		if err != nil || !changed {
			return err
		}
	}
	return writeFollowerNotifications(ctx, tx, event, source, recipients)
}

func writeFollowerNotifications(ctx context.Context, tx *sql.Tx, event eventEnvelope, source followerNotificationSource, recipients []string) error {
	ids, actionSeeds, err := newMemberNotificationAddresses(len(recipients), source.nodeID != "")
	if err != nil {
		return err
	}
	if err := lockMemberNotificationRecipients(ctx, tx, event.TenantID, []string{event.ProjectID}, recipients); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, insertFollowerNotificationsQuery, event.TenantID, event.ProjectID,
		source.recordID, event.EventID, event.Type, event.OccurredAt, recipients, ids, source.commentID, source.nodeID, source.attempt, actionSeeds)
	return err
}

var followerNotificationRecipientsQuery = `SELECT followed.member_id FROM record_followers followed
	JOIN records item ON (item.tenant_id,item.project_id,item.id)=(followed.tenant_id,followed.project_id,followed.record_id)
	JOIN project_members recipient ON (recipient.tenant_id,recipient.project_id,recipient.member_id)=
		(followed.tenant_id,followed.project_id,followed.member_id)
	JOIN tenant_members member ON (member.tenant_id,member.id)=(followed.tenant_id,followed.member_id)
	LEFT JOIN users account ON account.id=member.user_id
	WHERE (followed.tenant_id,followed.project_id,followed.record_id)=($1,$2,$3)
		AND followed.member_id<>$4 AND member.disabled_at IS NULL
		AND (member.user_id IS NULL OR account.status='active')
		AND project_scope_is_active(followed.tenant_id,followed.project_id)
		AND NOT EXISTS (
			SELECT 1 FROM record_comment_mentions mention
			WHERE (mention.tenant_id,mention.project_id,mention.record_id,mention.comment_id,mention.member_id)=
				(followed.tenant_id,followed.project_id,followed.record_id,NULLIF($6::text,'')::uuid,followed.member_id)
				AND mention.removed_at IS NULL)
		AND CASE WHEN $5::boolean THEN ` + authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) +
	` ELSE ` + authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + ` END
	ORDER BY followed.member_id COLLATE "C"`

// Keep one typed detail for each recipient of an event. The notification
// locks stay held until the event and all details commit.
const insertFollowerNotificationsQuery = `WITH source AS (
	SELECT item.tenant_id,item.project_id,item.id AS record_id,
		node.node_id AS source_node_id,node.attempt AS source_node_attempt,
		CASE WHEN node.node_id IS NOT NULL THEN item.flow_key END AS source_flow_key,
		CASE WHEN node.node_id IS NOT NULL THEN item.flow_config_revision END AS source_flow_config_revision
	FROM records item LEFT JOIN LATERAL (
		SELECT attempt.node_id,attempt.attempt FROM record_node_attempts attempt
		WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.node_id)=($1,$2,$3,$10)
			AND (($11::integer>0 AND attempt.attempt=$11) OR ($11=0 AND attempt.current_node_id=$10))
	) node ON true
	WHERE (item.tenant_id,item.project_id,item.id)=($1,$2,$3)
), candidates AS MATERIALIZED (
	SELECT source.*,selected.member_id,selected.notification_id,'followed_work_item' AS kind,NULL::text AS rule_id,
		$4::text AS source_id,$6::timestamptz AS source_at,CASE WHEN source.source_node_id IS NOT NULL THEN selected.action_seed END AS action_seed
	FROM source CROSS JOIN unnest($7::text[],$8::text[],$12::bytea[]) selected(member_id,notification_id,action_seed)
	WHERE NOT EXISTS (SELECT 1 FROM member_follower_notifications prior
		WHERE (prior.tenant_id,prior.project_id,prior.event_id,prior.recipient_member_id)=($1,$2,$4,selected.member_id))
), ` + memberNotificationMergeCTEs + `
INSERT INTO member_follower_notifications (tenant_id,notification_id,recipient_member_id,kind,project_id,record_id,event_id,event_type,
	comment_id,source_node_id,source_node_attempt,source_flow_key,source_flow_config_revision)
SELECT delivered.tenant_id,delivered.id,delivered.recipient_member_id,delivered.kind,candidate.project_id,
	candidate.record_id,candidate.source_id,$5,NULLIF($9::text,'')::uuid,candidate.source_node_id,
	candidate.source_node_attempt,candidate.source_flow_key,candidate.source_flow_config_revision
FROM delivered_headers delivered JOIN candidates candidate
	ON (delivered.tenant_id,delivered.recipient_member_id)=(candidate.tenant_id,candidate.member_id)`

func followerLinkedNodeAssignmentChanged(ctx context.Context, tx *sql.Tx, event eventEnvelope, source followerNotificationSource) (bool, error) {
	flow, err := recordNodeFlow(ctx, tx, event.TenantID, event.ProjectID, source.recordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return false, err
	}
	affected := slices.DeleteFunc(slices.Clone(flow.NodeFlow.Nodes), func(node ProjectWorkflowNode) bool {
		return node.Completion == automaticNodeCompletion || effectiveNodeAssigneeMode(node) == NodeAssigneeModeDirect ||
			!slices.ContainsFunc(node.RoleIDs, func(id string) bool { return slices.Contains(source.roleChange.roleIDs, id) })
	})
	if len(affected) == 0 {
		return false, nil
	}
	if source.roleChange.before == nil {
		// Member cleanup events report which roles were removed, without an old roster.
		return true, nil
	}
	current, err := findRecordIncludingArchived(ctx, tx, event.TenantID, event.ProjectID, source.recordID)
	if err != nil {
		return false, err
	}
	var selected map[string][]string
	var previousScopedEditors []string
	if slices.ContainsFunc(affected, func(node ProjectWorkflowNode) bool {
		return effectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleScope
	}) {
		selected, err = loadRecordNodeAssigneeSets(ctx, tx, event.TenantID, event.ProjectID, source.recordID)
		if err != nil {
			return false, err
		}
		var candidates []string
		for _, node := range affected {
			if effectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleScope {
				candidates = append(candidates, selected[node.ID]...)
			}
		}
		previousScopedEditors, err = followerPreviousNodeAssignableEditors(ctx, tx, event.TenantID, event.ProjectID,
			*source.roleChange.before, candidates)
		if err != nil {
			return false, err
		}
	}
	for _, node := range affected {
		var before map[string]bool
		if effectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleScope {
			before = recordNodeAssigneesFromEditors(source.roleChange.before.RoleAssignments, node, selected[node.ID], previousScopedEditors)
		} else {
			before, _, err = resolveRecordNodeAssignees(ctx, tx, event.TenantID, event.ProjectID, source.recordID,
				source.roleChange.before.RoleAssignments, node, nil)
			if err != nil {
				return false, err
			}
		}
		after, _, err := resolveRecordNodeAssignees(ctx, tx, event.TenantID, event.ProjectID, source.recordID,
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
	previous Record, memberIDs []string,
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
	return queryRows(ctx, tx, scanMemberNotificationScopeID, `SELECT pm.member_id FROM project_members pm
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
		tenantID, projectID, previous.ID, memberIDs, string(values), sliceOrEmpty(previous.AssigneeIDs), string(roles))
}
