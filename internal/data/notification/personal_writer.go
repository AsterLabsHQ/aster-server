package notification

import (
	"context"
	"database/sql"
	"slices"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// AppendWorkItemAssignedNotificationsTx notifies newly added human assignees
// who can currently read the work item, excluding self-assignments.
func AppendWorkItemAssignedNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationmodel.WorkItemAssignedWrite) error {
	event := input.Event
	recipients := filterSelfAndDedup(input.MemberIDs, event.ActorMemberID)
	if len(recipients) == 0 {
		return nil
	}
	if err := LockMemberNotificationRecipientsTx(ctx, tx, event.TenantID, []string{event.ProjectID}, recipients); err != nil {
		return err
	}
	ids, _, err := newMemberNotificationAddresses(len(recipients), false)
	if err != nil {
		return err
	}
	statement := `WITH candidates AS MATERIALIZED (
		SELECT item.tenant_id, item.project_id, item.id AS record_id,
			selected.member_id, selected.notification_id,
			'` + notificationmodel.WorkItemAssignedKind + `' AS kind, NULL::text AS rule_id,
			$4::text AS source_id, $6::timestamptz AS source_at,
			NULL::bytea AS action_seed,
			NULL::text AS source_node_id, NULL::integer AS source_node_attempt,
			NULL::text AS source_flow_key, NULL::bigint AS source_flow_config_revision
		FROM records item
		CROSS JOIN unnest($7::text[], $8::text[]) selected(member_id, notification_id)
		JOIN project_members recipient
			ON (recipient.tenant_id, recipient.project_id, recipient.member_id) =
				(item.tenant_id, item.project_id, selected.member_id)
		JOIN tenant_members member
			ON (member.tenant_id, member.id) = (item.tenant_id, selected.member_id)
		JOIN users account ON account.id = member.user_id
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id, pref.member_id) = (item.tenant_id, selected.member_id)
		WHERE (item.tenant_id, item.project_id, item.id) = ($1, $2, $3::uuid)
			AND selected.member_id <> $9
			AND member.kind = 'human' AND member.disabled_at IS NULL AND account.status = 'active'
			AND project_scope_is_active(item.tenant_id, item.project_id)
			AND NOT ('` + notificationmodel.WorkItemAssignedKind + `' = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))
			AND NOT (item.project_id = ANY(COALESCE(pref.muted_project_ids, '{}'::text[])))
			AND ` + authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `
			AND NOT EXISTS (
				SELECT 1 FROM member_personal_notifications prior
				WHERE (prior.tenant_id, prior.project_id, prior.record_id, prior.kind, prior.source_id, prior.recipient_member_id) =
					(item.tenant_id, item.project_id, item.id, '` + notificationmodel.WorkItemAssignedKind + `', $4, selected.member_id))
	), ` + memberNotificationMergeCTEs + `
	INSERT INTO member_personal_notifications (
		tenant_id, notification_id, recipient_member_id, kind, project_id, record_id,
		source_id, event_id, event_type
	)
	SELECT delivered.tenant_id, delivered.id, delivered.recipient_member_id, delivered.kind,
		candidate.project_id, candidate.record_id, candidate.source_id, $4, $5
	FROM merge_candidates candidate
	JOIN delivered_headers delivered
		ON delivered.tenant_id = candidate.tenant_id
		AND delivered.recipient_member_id = candidate.member_id
		AND (delivered.id = candidate.merge_into OR delivered.id = candidate.notification_id)`
	_, err = tx.ExecContext(ctx, statement, event.TenantID, event.ProjectID, input.RecordID,
		event.ID, event.Type, event.OccurredAt, recipients, ids, event.ActorMemberID)
	return err
}

type nodeAssignedCandidate struct {
	nodeID   string
	attempt  int
	memberID string
}

// AppendWorkItemNodeAssignedNotificationsTx notifies human handlers when a
// node becomes active or when they are newly added to an active node.
func AppendWorkItemNodeAssignedNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationmodel.WorkItemNodeAssignedWrite) error {
	event := input.Event
	var pairs []nodeAssignedCandidate
	var err error
	switch {
	case input.NodeID != "" && len(input.MemberIDs) > 0:
		members := filterSelfAndDedup(input.MemberIDs, event.ActorMemberID)
		for _, memberID := range members {
			pairs = append(pairs, nodeAssignedCandidate{nodeID: input.NodeID, attempt: input.Attempt, memberID: memberID})
		}
	case input.NodeID != "":
		pairs, err = loadActiveNodeHandlers(ctx, tx, event, input.RecordID, []string{input.NodeID}, input.Attempt)
	case len(input.NodeIDs) > 0:
		pairs, err = loadActiveNodeHandlers(ctx, tx, event, input.RecordID, input.NodeIDs, 0)
	case len(input.ChangedRoleIDs) > 0:
		pairs, err = loadRoleAddedActiveNodeHandlers(ctx, tx, event, input.RecordID, input.ChangedRoleIDs, input.BeforeRolesJSON, input.BeforeInactiveRolesJSON)
	default:
		return nil
	}
	if err != nil || len(pairs) == 0 {
		return err
	}
	memberSet := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		memberSet = append(memberSet, pair.memberID)
	}
	slices.Sort(memberSet)
	memberSet = slices.Compact(memberSet)
	if err := LockMemberNotificationRecipientsTx(ctx, tx, event.TenantID, []string{event.ProjectID}, memberSet); err != nil {
		return err
	}
	ids, seeds, err := newMemberNotificationAddresses(len(pairs), true)
	if err != nil {
		return err
	}
	nodeIDs := make([]string, len(pairs))
	attempts := make([]int, len(pairs))
	members := make([]string, len(pairs))
	for i, pair := range pairs {
		nodeIDs[i] = pair.nodeID
		attempts[i] = pair.attempt
		members[i] = pair.memberID
	}
	statement := `WITH candidates AS MATERIALIZED (
		SELECT item.tenant_id, item.project_id, item.id AS record_id,
			req.member_id, req.notification_id,
			'` + notificationmodel.WorkItemNodeAssignedKind + `' AS kind, NULL::text AS rule_id,
			$4::text || ':' || attempt.node_id AS source_id, $6::timestamptz AS source_at,
			req.action_seed,
			attempt.node_id AS source_node_id, attempt.attempt AS source_node_attempt,
			item.flow_key AS source_flow_key, item.flow_config_revision AS source_flow_config_revision
		FROM records item
		JOIN project_record_flows flow
			ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key) =
				(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key)
		CROSS JOIN unnest($7::text[], $8::integer[], $9::text[], $10::text[], $11::bytea[])
			req(node_id, attempt, member_id, notification_id, action_seed)
		JOIN record_node_attempts attempt
			ON (attempt.tenant_id, attempt.project_id, attempt.record_id, attempt.current_node_id) =
				(item.tenant_id, item.project_id, item.id, req.node_id)
			AND attempt.snapshot->>'state' = 'active'
			AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
			AND (req.attempt = 0 OR attempt.attempt = req.attempt)
		JOIN LATERAL jsonb_array_elements(flow.snapshot #> '{nodeFlow,nodes}') node(def)
			ON node.def->>'id' = attempt.node_id
			AND COALESCE(node.def->>'completion', 'any') <> 'automatic'
			AND COALESCE(node.def->>'assigneeMode', '') IN ('', 'role_linked', 'direct', 'role_scope')
		JOIN project_members recipient
			ON (recipient.tenant_id, recipient.project_id, recipient.member_id) =
				(item.tenant_id, item.project_id, req.member_id)
			AND recipient.role IN ('admin', 'editor')
		JOIN tenant_members member
			ON (member.tenant_id, member.id) = (item.tenant_id, req.member_id)
		JOIN users account ON account.id = member.user_id
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id, pref.member_id) = (item.tenant_id, req.member_id)
		WHERE (item.tenant_id, item.project_id, item.id) = ($1, $2, $3::uuid)
			AND item.archived_at IS NULL AND item.deleted_at IS NULL
			AND req.member_id <> $12
			AND member.kind = 'human' AND member.disabled_at IS NULL AND account.status = 'active'
			AND project_scope_is_active(item.tenant_id, item.project_id)
			AND NOT ('` + notificationmodel.WorkItemNodeAssignedKind + `' = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))
			AND NOT (item.project_id = ANY(COALESCE(pref.muted_project_ids, '{}'::text[])))
			AND (COALESCE(node.def->>'assigneeMode', '') IN ('', 'role_linked') OR EXISTS (
				SELECT 1 FROM record_node_assignees assigned
				WHERE (assigned.tenant_id, assigned.project_id, assigned.record_id, assigned.type_id,
					assigned.flow_config_revision, assigned.flow_key, assigned.node_id, assigned.member_id) =
					(item.tenant_id, item.project_id, item.id, item.type_id, item.flow_config_revision, item.flow_key, attempt.node_id, req.member_id)))
			AND (node.def->>'assigneeMode' = 'direct' OR EXISTS (
				SELECT 1 FROM record_role_assignments role
				WHERE (role.tenant_id, role.project_id, role.record_id, role.member_id) =
					(item.tenant_id, item.project_id, item.id, req.member_id)
					AND (node.def->'roleIds') ? role.role_id
					AND (node.def->>'assigneeMode' = 'role_scope' OR NOT COALESCE(item.inactive_role_ids ? role.role_id, false))))
			AND ` + authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `
			AND NOT EXISTS (
				SELECT 1 FROM member_personal_notifications prior
				WHERE (prior.tenant_id, prior.project_id, prior.record_id, prior.kind, prior.source_id, prior.recipient_member_id) =
					(item.tenant_id, item.project_id, item.id, '` + notificationmodel.WorkItemNodeAssignedKind + `', $4 || ':' || attempt.node_id, req.member_id))
	), ` + memberNotificationMergeCTEs + `
	INSERT INTO member_personal_notifications (
		tenant_id, notification_id, recipient_member_id, kind, project_id, record_id,
		source_id, event_id, event_type,
		source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision
	)
	SELECT delivered.tenant_id, delivered.id, delivered.recipient_member_id, delivered.kind,
		candidate.project_id, candidate.record_id, candidate.source_id, $4, $5,
		candidate.source_node_id, candidate.source_node_attempt, candidate.source_flow_key, candidate.source_flow_config_revision
	FROM merge_candidates candidate
	JOIN delivered_headers delivered
		ON delivered.tenant_id = candidate.tenant_id
		AND delivered.recipient_member_id = candidate.member_id
		AND (delivered.id = candidate.merge_into OR delivered.id = candidate.notification_id)`
	_, err = tx.ExecContext(ctx, statement, event.TenantID, event.ProjectID, input.RecordID,
		event.ID, event.Type, event.OccurredAt, nodeIDs, attempts, members, ids, seeds, event.ActorMemberID)
	return err
}

func loadActiveNodeHandlers(ctx context.Context, tx *sql.Tx, event notificationmodel.NotificationEvent,
	recordID string, nodeIDs []string, attempt int,
) ([]nodeAssignedCandidate, error) {
	statement := `SELECT DISTINCT attempt.node_id COLLATE "C", attempt.attempt, recipient.member_id COLLATE "C"
	FROM records item
	JOIN project_record_flows flow
		ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key) =
			(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key)
	JOIN record_node_attempts attempt
		ON (attempt.tenant_id, attempt.project_id, attempt.record_id) = (item.tenant_id, item.project_id, item.id)
		AND attempt.current_node_id = ANY($4::text[])
		AND attempt.snapshot->>'state' = 'active'
		AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
		AND ($5::integer = 0 OR attempt.attempt = $5)
	JOIN LATERAL jsonb_array_elements(flow.snapshot #> '{nodeFlow,nodes}') node(def)
		ON node.def->>'id' = attempt.node_id
		AND COALESCE(node.def->>'completion', 'any') <> 'automatic'
		AND COALESCE(node.def->>'assigneeMode', '') IN ('', 'role_linked', 'direct', 'role_scope')
	JOIN project_members recipient
		ON (recipient.tenant_id, recipient.project_id) = (item.tenant_id, item.project_id)
		AND recipient.role IN ('admin', 'editor')
	JOIN tenant_members member ON (member.tenant_id, member.id) = (item.tenant_id, recipient.member_id)
	JOIN users account ON account.id = member.user_id
	LEFT JOIN member_notification_preferences pref
		ON (pref.tenant_id, pref.member_id) = (item.tenant_id, recipient.member_id)
	WHERE (item.tenant_id, item.project_id, item.id) = ($1, $2, $3::uuid)
		AND item.archived_at IS NULL AND item.deleted_at IS NULL
		AND recipient.member_id <> $6
		AND member.kind = 'human' AND member.disabled_at IS NULL AND account.status = 'active'
		AND project_scope_is_active(item.tenant_id, item.project_id)
		AND NOT ('` + notificationmodel.WorkItemNodeAssignedKind + `' = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))
		AND NOT (item.project_id = ANY(COALESCE(pref.muted_project_ids, '{}'::text[])))
		AND (COALESCE(node.def->>'assigneeMode', '') IN ('', 'role_linked') OR EXISTS (
			SELECT 1 FROM record_node_assignees assigned
			WHERE (assigned.tenant_id, assigned.project_id, assigned.record_id, assigned.type_id,
				assigned.flow_config_revision, assigned.flow_key, assigned.node_id, assigned.member_id) =
				(item.tenant_id, item.project_id, item.id, item.type_id, item.flow_config_revision, item.flow_key, attempt.node_id, recipient.member_id)))
		AND (node.def->>'assigneeMode' = 'direct' OR EXISTS (
			SELECT 1 FROM record_role_assignments role
			WHERE (role.tenant_id, role.project_id, role.record_id, role.member_id) =
				(item.tenant_id, item.project_id, item.id, recipient.member_id)
				AND (node.def->'roleIds') ? role.role_id
				AND (node.def->>'assigneeMode' = 'role_scope' OR NOT COALESCE(item.inactive_role_ids ? role.role_id, false))))
		AND ` + authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `
	ORDER BY attempt.node_id COLLATE "C", recipient.member_id COLLATE "C"`
	rows, err := tx.QueryContext(ctx, statement, event.TenantID, event.ProjectID, recordID, nodeIDs, attempt, event.ActorMemberID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanNodeAssignedCandidate)
}

func loadRoleAddedActiveNodeHandlers(ctx context.Context, tx *sql.Tx, event notificationmodel.NotificationEvent,
	recordID string, changedRoleIDs []string, beforeRolesJSON, beforeInactiveJSON []byte,
) ([]nodeAssignedCandidate, error) {
	if len(beforeRolesJSON) == 0 {
		beforeRolesJSON = []byte("{}")
	}
	if len(beforeInactiveJSON) == 0 {
		beforeInactiveJSON = []byte("[]")
	}
	statement := `SELECT DISTINCT attempt.node_id COLLATE "C", attempt.attempt, recipient.member_id COLLATE "C"
	FROM records item
	JOIN project_record_flows flow
		ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key) =
			(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key)
	JOIN record_node_attempts attempt
		ON (attempt.tenant_id, attempt.project_id, attempt.record_id) = (item.tenant_id, item.project_id, item.id)
		AND attempt.current_node_id IS NOT NULL
		AND attempt.snapshot->>'state' = 'active'
		AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
	JOIN LATERAL jsonb_array_elements(flow.snapshot #> '{nodeFlow,nodes}') node(def)
		ON node.def->>'id' = attempt.node_id
		AND COALESCE(node.def->>'completion', 'any') <> 'automatic'
		AND COALESCE(node.def->>'assigneeMode', '') IN ('', 'role_linked', 'role_scope')
		AND (node.def->'roleIds') ?| $4::text[]
	JOIN project_members recipient
		ON (recipient.tenant_id, recipient.project_id) = (item.tenant_id, item.project_id)
		AND recipient.role IN ('admin', 'editor')
	JOIN tenant_members member ON (member.tenant_id, member.id) = (item.tenant_id, recipient.member_id)
	JOIN users account ON account.id = member.user_id
	LEFT JOIN member_notification_preferences pref
		ON (pref.tenant_id, pref.member_id) = (item.tenant_id, recipient.member_id)
	WHERE (item.tenant_id, item.project_id, item.id) = ($1, $2, $3::uuid)
		AND item.archived_at IS NULL AND item.deleted_at IS NULL
		AND recipient.member_id <> $7
		AND member.kind = 'human' AND member.disabled_at IS NULL AND account.status = 'active'
		AND project_scope_is_active(item.tenant_id, item.project_id)
		AND NOT ('` + notificationmodel.WorkItemNodeAssignedKind + `' = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))
		AND NOT (item.project_id = ANY(COALESCE(pref.muted_project_ids, '{}'::text[])))
		AND (COALESCE(node.def->>'assigneeMode', '') IN ('', 'role_linked') OR EXISTS (
			SELECT 1 FROM record_node_assignees assigned
			WHERE (assigned.tenant_id, assigned.project_id, assigned.record_id, assigned.type_id,
				assigned.flow_config_revision, assigned.flow_key, assigned.node_id, assigned.member_id) =
				(item.tenant_id, item.project_id, item.id, item.type_id, item.flow_config_revision, item.flow_key, attempt.node_id, recipient.member_id)))
		AND EXISTS (
			SELECT 1 FROM record_role_assignments role
			WHERE (role.tenant_id, role.project_id, role.record_id, role.member_id) =
				(item.tenant_id, item.project_id, item.id, recipient.member_id)
				AND (node.def->'roleIds') ? role.role_id
				AND (node.def->>'assigneeMode' = 'role_scope' OR NOT COALESCE(item.inactive_role_ids ? role.role_id, false)))
		AND NOT EXISTS (
			SELECT 1 FROM jsonb_each(COALESCE(NULLIF($5::jsonb, 'null'::jsonb), '{}'::jsonb)) prev(role_id, members)
			WHERE (node.def->'roleIds') ? prev.role_id
				AND prev.members ? recipient.member_id
				AND (node.def->>'assigneeMode' = 'role_scope'
					OR NOT COALESCE(NULLIF($6::jsonb, 'null'::jsonb) ? prev.role_id, false)))
		AND ` + authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `
	ORDER BY attempt.node_id COLLATE "C", recipient.member_id COLLATE "C"`
	rows, err := tx.QueryContext(ctx, statement, event.TenantID, event.ProjectID, recordID,
		changedRoleIDs, string(beforeRolesJSON), string(beforeInactiveJSON), event.ActorMemberID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanNodeAssignedCandidate)
}

func scanNodeAssignedCandidate(row platformdb.RowScanner) (nodeAssignedCandidate, error) {
	var c nodeAssignedCandidate
	err := row.Scan(&c.nodeID, &c.attempt, &c.memberID)
	return c, err
}

func filterSelfAndDedup(memberIDs []string, actorMemberID string) []string {
	out := make([]string, 0, len(memberIDs))
	for _, id := range memberIDs {
		if id != "" && id != actorMemberID {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
