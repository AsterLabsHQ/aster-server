package notification

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/clock"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	dueNotificationBatchSize  = 200
	dueNotificationMaxBatches = 50
)

type dueNotificationCandidate struct {
	tenantID      string
	projectID     string
	recordID      string
	nodeID        string
	nodeAttempt   int
	flowKey       string
	flowConfigRev int64
	memberID      string
	duePhase      string
	dueDate       string
	sourceID      string
}

// DueReminders tells members about their work that is due tomorrow or was due
// yesterday.
type DueReminders struct {
	tx *platformdb.TxManager
}

func NewDueReminders(tx *platformdb.TxManager) *DueReminders {
	return &DueReminders{tx: tx}
}

// NotifyDueWorkItems is the periodic job. Repeating it sends nothing twice.
func (r *DueReminders) NotifyDueWorkItems(ctx context.Context) (int64, error) {
	return r.NotifyDueWorkItemsAt(ctx, clock.System().Now())
}

// NotifyDueWorkItemsAt scans open work items and active workflow nodes
// in each space's base_time_zone, delivering one due_soon notice on the day
// before the due date and one overdue notice on the day after it.
func (r *DueReminders) NotifyDueWorkItemsAt(ctx context.Context, now time.Time) (int64, error) {
	now = now.UTC()
	var total int64
	for range dueNotificationMaxBatches {
		var found int
		var written int64
		err := r.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			candidates, err := loadDueNotificationCandidates(ctx, tx, now, dueNotificationBatchSize)
			if err != nil {
				return err
			}
			found = len(candidates)
			if found == 0 {
				return nil
			}
			written, err = writeDueNotifications(ctx, tx, candidates, now)
			return err
		})
		if err != nil {
			return total, err
		}
		total += written
		if found < dueNotificationBatchSize || written == 0 {
			break
		}
	}
	return total, nil
}

func loadDueNotificationCandidates(ctx context.Context, tx *sql.Tx, now time.Time, limit int) ([]dueNotificationCandidate, error) {
	statement := `WITH item_due AS (
		SELECT r.tenant_id, r.project_id, r.id AS record_id,
			''::text AS source_node_id, 0::integer AS source_node_attempt,
			''::text AS source_flow_key, 0::bigint AS source_flow_config_revision,
			ra.member_id,
			CASE WHEN r.planned_due_date = ($1::timestamptz AT TIME ZONE s.base_time_zone)::date + 1
				THEN '` + notificationmodel.DuePhaseSoon + `' ELSE '` + notificationmodel.DuePhaseOverdue + `' END AS due_phase,
			r.planned_due_date AS due_date,
			'due:' || CASE WHEN r.planned_due_date = ($1::timestamptz AT TIME ZONE s.base_time_zone)::date + 1
				THEN '` + notificationmodel.DuePhaseSoon + `' ELSE '` + notificationmodel.DuePhaseOverdue + `' END
				|| ':' || to_char(r.planned_due_date, 'YYYY-MM-DD') AS source_id
		FROM records r
		JOIN active_projects p ON (p.tenant_id, p.id) = (r.tenant_id, r.project_id)
		JOIN spaces s ON (s.tenant_id, s.id) = (p.tenant_id, p.space_id)
		JOIN project_record_flows flow
			ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key) =
				(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT entry.item->>'category' AS category
			FROM jsonb_array_elements(flow.snapshot->'statuses') entry(item)
			WHERE entry.item->>'id' = r.status
			LIMIT 1
		) st ON true
		JOIN record_assignees ra ON (ra.tenant_id, ra.project_id, ra.record_id) = (r.tenant_id, r.project_id, r.id)
		JOIN project_members recipient
			ON (recipient.tenant_id, recipient.project_id, recipient.member_id) = (r.tenant_id, r.project_id, ra.member_id)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (r.tenant_id, ra.member_id)
		JOIN users account ON account.id = member.user_id
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id, pref.member_id) = (r.tenant_id, ra.member_id)
		WHERE r.archived_at IS NULL AND r.deleted_at IS NULL AND r.terminated_at IS NULL AND r.frozen_at IS NULL
			AND r.planned_due_date IS NOT NULL
			AND r.planned_due_date IN (
				($1::timestamptz AT TIME ZONE s.base_time_zone)::date + 1,
				($1::timestamptz AT TIME ZONE s.base_time_zone)::date - 1
			)
			AND COALESCE(st.category, '') <> 'done'
			AND member.kind = 'human' AND member.disabled_at IS NULL AND account.status = 'active'
			AND NOT ('` + notificationmodel.WorkItemDueKind + `' = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))
			AND NOT (r.project_id = ANY(COALESCE(pref.muted_project_ids, '{}'::text[])))
			AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `
	), node_due AS (
		SELECT DISTINCT r.tenant_id, r.project_id, r.id AS record_id,
			attempt.node_id AS source_node_id, attempt.attempt AS source_node_attempt,
			r.flow_key AS source_flow_key, r.flow_config_revision AS source_flow_config_revision,
			recipient.member_id,
			CASE WHEN plan.due_date = ($1::timestamptz AT TIME ZONE s.base_time_zone)::date + 1
				THEN '` + notificationmodel.DuePhaseSoon + `' ELSE '` + notificationmodel.DuePhaseOverdue + `' END AS due_phase,
			plan.due_date AS due_date,
			'due:' || CASE WHEN plan.due_date = ($1::timestamptz AT TIME ZONE s.base_time_zone)::date + 1
				THEN '` + notificationmodel.DuePhaseSoon + `' ELSE '` + notificationmodel.DuePhaseOverdue + `' END
				|| ':' || to_char(plan.due_date, 'YYYY-MM-DD') || ':node:' || attempt.node_id AS source_id
		FROM automation_record_node_dates plan
		JOIN records r
			ON (r.tenant_id, r.project_id, r.id, r.flow_key, r.flow_config_revision) =
				(plan.tenant_id, plan.project_id, plan.record_id, plan.flow_key, plan.flow_config_revision)
		JOIN active_projects p ON (p.tenant_id, p.id) = (r.tenant_id, r.project_id)
		JOIN spaces s ON (s.tenant_id, s.id) = (p.tenant_id, p.space_id)
		JOIN project_record_flows flow
			ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key) =
				(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT entry.item->>'category' AS category
			FROM jsonb_array_elements(flow.snapshot->'statuses') entry(item)
			WHERE entry.item->>'id' = r.status
			LIMIT 1
		) st ON true
		JOIN record_node_attempts attempt
			ON (attempt.tenant_id, attempt.project_id, attempt.record_id, attempt.current_node_id) =
				(r.tenant_id, r.project_id, r.id, plan.node_id)
			AND attempt.snapshot->>'state' = 'active'
			AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
		JOIN LATERAL jsonb_array_elements(flow.snapshot #> '{nodeFlow,nodes}') node(def)
			ON node.def->>'id' = attempt.node_id
			AND COALESCE(node.def->>'completion', 'any') <> 'automatic'
			AND COALESCE(node.def->>'assigneeMode', '') IN ('', 'role_linked', 'direct', 'role_scope')
		JOIN project_members recipient
			ON (recipient.tenant_id, recipient.project_id) = (r.tenant_id, r.project_id)
			AND recipient.role IN ('admin', 'editor')
		JOIN tenant_members member ON (member.tenant_id, member.id) = (r.tenant_id, recipient.member_id)
		JOIN users account ON account.id = member.user_id
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id, pref.member_id) = (r.tenant_id, recipient.member_id)
		WHERE r.archived_at IS NULL AND r.deleted_at IS NULL AND r.terminated_at IS NULL AND r.frozen_at IS NULL
			AND plan.due_date IS NOT NULL
			AND plan.due_date IN (
				($1::timestamptz AT TIME ZONE s.base_time_zone)::date + 1,
				($1::timestamptz AT TIME ZONE s.base_time_zone)::date - 1
			)
			AND COALESCE(st.category, '') <> 'done'
			AND member.kind = 'human' AND member.disabled_at IS NULL AND account.status = 'active'
			AND NOT ('` + notificationmodel.WorkItemDueKind + `' = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))
			AND NOT (r.project_id = ANY(COALESCE(pref.muted_project_ids, '{}'::text[])))
			AND (COALESCE(node.def->>'assigneeMode', '') IN ('', 'role_linked') OR EXISTS (
				SELECT 1 FROM record_node_assignees assigned
				WHERE (assigned.tenant_id, assigned.project_id, assigned.record_id, assigned.type_id,
					assigned.flow_config_revision, assigned.flow_key, assigned.node_id, assigned.member_id) =
					(r.tenant_id, r.project_id, r.id, r.type_id, r.flow_config_revision, r.flow_key, attempt.node_id, recipient.member_id)))
			AND (node.def->>'assigneeMode' = 'direct' OR EXISTS (
				SELECT 1 FROM record_role_assignments role
				WHERE (role.tenant_id, role.project_id, role.record_id, role.member_id) =
					(r.tenant_id, r.project_id, r.id, recipient.member_id)
					AND (node.def->'roleIds') ? role.role_id
					AND (node.def->>'assigneeMode' = 'role_scope' OR NOT COALESCE(r.inactive_role_ids ? role.role_id, false))))
			AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `
	), all_due AS (
		SELECT * FROM item_due
		UNION ALL
		SELECT * FROM node_due
	)
	SELECT d.tenant_id, d.project_id, d.record_id::text, d.source_node_id, d.source_node_attempt,
		d.source_flow_key, d.source_flow_config_revision, d.member_id, d.due_phase,
		to_char(d.due_date, 'YYYY-MM-DD'), d.source_id
	FROM all_due d
	WHERE NOT EXISTS (
		SELECT 1 FROM member_personal_notifications prior
		WHERE (prior.tenant_id, prior.project_id, prior.record_id, prior.kind, prior.source_id, prior.recipient_member_id) =
			(d.tenant_id, d.project_id, d.record_id, '` + notificationmodel.WorkItemDueKind + `', d.source_id, d.member_id))
	ORDER BY d.tenant_id COLLATE "C", d.project_id COLLATE "C", d.record_id, d.source_node_id COLLATE "C", d.member_id COLLATE "C"
	LIMIT $2`
	rows, err := tx.QueryContext(ctx, statement, now, limit)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (dueNotificationCandidate, error) {
		var c dueNotificationCandidate
		err := row.Scan(&c.tenantID, &c.projectID, &c.recordID, &c.nodeID, &c.nodeAttempt,
			&c.flowKey, &c.flowConfigRev, &c.memberID, &c.duePhase, &c.dueDate, &c.sourceID)
		return c, err
	})
}

func writeDueNotifications(ctx context.Context, tx *sql.Tx, candidates []dueNotificationCandidate, now time.Time) (int64, error) {
	var total int64
	for start := 0; start < len(candidates); {
		tenantID := candidates[start].tenantID
		end := start + 1
		for end < len(candidates) && candidates[end].tenantID == tenantID {
			end++
		}
		written, err := writeTenantDueNotifications(ctx, tx, tenantID, candidates[start:end], now)
		if err != nil {
			return total, err
		}
		total += written
		start = end
	}
	return total, nil
}

func writeTenantDueNotifications(ctx context.Context, tx *sql.Tx, tenantID string, batch []dueNotificationCandidate, now time.Time) (int64, error) {
	projects := make([]string, 0, len(batch))
	members := make([]string, 0, len(batch))
	for _, c := range batch {
		projects = append(projects, c.projectID)
		members = append(members, c.memberID)
	}
	slices.Sort(projects)
	projects = slices.Compact(projects)
	slices.Sort(members)
	members = slices.Compact(members)
	if err := LockMemberNotificationRecipientsTx(ctx, tx, tenantID, projects, members); err != nil {
		return 0, err
	}
	ids, seeds, err := newMemberNotificationAddresses(len(batch), true)
	if err != nil {
		return 0, err
	}
	projectIDs := make([]string, len(batch))
	recordIDs := make([]string, len(batch))
	nodeIDs := make([]string, len(batch))
	nodeAttempts := make([]int, len(batch))
	flowKeys := make([]string, len(batch))
	flowRevs := make([]int64, len(batch))
	memberIDs := make([]string, len(batch))
	duePhases := make([]string, len(batch))
	dueDates := make([]string, len(batch))
	sourceIDs := make([]string, len(batch))
	for i, c := range batch {
		projectIDs[i] = c.projectID
		recordIDs[i] = c.recordID
		nodeIDs[i] = c.nodeID
		nodeAttempts[i] = c.nodeAttempt
		flowKeys[i] = c.flowKey
		flowRevs[i] = c.flowConfigRev
		memberIDs[i] = c.memberID
		duePhases[i] = c.duePhase
		dueDates[i] = c.dueDate
		sourceIDs[i] = c.sourceID
		if c.nodeID == "" {
			seeds[i] = nil
		}
	}
	statement := `WITH candidates AS MATERIALIZED (
		SELECT $1::text AS tenant_id, req.project_id, req.record_id,
			req.member_id, req.notification_id,
			'` + notificationmodel.WorkItemDueKind + `' AS kind, NULL::text AS rule_id,
			req.source_id, $2::timestamptz AS source_at,
			CASE WHEN req.source_node_id <> '' THEN req.action_seed END AS action_seed,
			NULLIF(req.source_node_id, '') AS source_node_id,
			NULLIF(req.source_node_attempt, 0) AS source_node_attempt,
			CASE WHEN req.source_node_id <> '' THEN req.source_flow_key END AS source_flow_key,
			CASE WHEN req.source_node_id <> '' THEN req.source_flow_config_revision END AS source_flow_config_revision,
			req.due_phase, req.due_date::date AS due_date
		FROM unnest(
			$3::text[], $4::uuid[], $5::text[], $6::integer[], $7::text[], $8::bigint[],
			$9::text[], $10::text[], $11::text[], $12::text[], $13::text[], $14::bytea[]
		) AS req(project_id, record_id, source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision,
			member_id, due_phase, due_date, source_id, notification_id, action_seed)
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, req.project_id, req.record_id)
		JOIN project_members recipient
			ON (recipient.tenant_id, recipient.project_id, recipient.member_id) = ($1, req.project_id, req.member_id)
		JOIN tenant_members member ON (member.tenant_id, member.id) = ($1, req.member_id)
		JOIN users account ON account.id = member.user_id
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id, pref.member_id) = ($1, req.member_id)
		WHERE r.archived_at IS NULL AND r.deleted_at IS NULL AND r.terminated_at IS NULL AND r.frozen_at IS NULL
			AND project_scope_is_active(r.tenant_id, r.project_id)
			AND member.kind = 'human' AND member.disabled_at IS NULL AND account.status = 'active'
			AND NOT ('` + notificationmodel.WorkItemDueKind + `' = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))
			AND NOT (req.project_id = ANY(COALESCE(pref.muted_project_ids, '{}'::text[])))
			AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `
			AND NOT EXISTS (
				SELECT 1 FROM member_personal_notifications prior
				WHERE (prior.tenant_id, prior.project_id, prior.record_id, prior.kind, prior.source_id, prior.recipient_member_id) =
					($1, req.project_id, req.record_id, '` + notificationmodel.WorkItemDueKind + `', req.source_id, req.member_id))
	), ` + memberNotificationMergeCTEs + `
	INSERT INTO member_personal_notifications (
		tenant_id, notification_id, recipient_member_id, kind, project_id, record_id,
		source_id, source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision,
		due_phase, due_date
	)
	SELECT delivered.tenant_id, delivered.id, delivered.recipient_member_id, delivered.kind,
		candidate.project_id, candidate.record_id, candidate.source_id,
		candidate.source_node_id, candidate.source_node_attempt, candidate.source_flow_key, candidate.source_flow_config_revision,
		candidate.due_phase, candidate.due_date
	FROM merge_candidates candidate
	JOIN delivered_headers delivered
		ON delivered.tenant_id = candidate.tenant_id
		AND delivered.recipient_member_id = candidate.member_id
		AND (delivered.id = candidate.merge_into OR delivered.id = candidate.notification_id)`
	result, err := tx.ExecContext(ctx, statement, tenantID, now,
		projectIDs, recordIDs, nodeIDs, nodeAttempts, flowKeys, flowRevs,
		memberIDs, duePhases, dueDates, sourceIDs, ids, seeds)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
