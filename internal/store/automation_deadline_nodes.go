package store

import (
	"context"
	"database/sql"
	"errors"
)

func isAutomationNodeDeadline(trigger AutomationTrigger) bool {
	return trigger.EventType == automationDeadlineEventType && trigger.Deadline != nil &&
		(trigger.Deadline.Source == automationDeadlineNodePlannedStart || trigger.Deadline.Source == automationDeadlineNodePlannedDue)
}

const automationDeadlineNodePinSQL = `(item.tenant_id, item.project_id, item.id, item.flow_key, item.flow_config_revision) =
	(plan.tenant_id, plan.project_id, plan.record_id, plan.flow_key, plan.flow_config_revision)`

// The next attempt keeps its number and the previous attempt's invalidation
// cutoff on activation. A current attempt without its predecessor falls back
// to its own opening time.
const automationDeadlineNodeAttemptSQL = `
	JOIN project_record_flows pinned ON (pinned.tenant_id, pinned.project_id, pinned.config_revision, pinned.type_id, pinned.flow_key) =
		(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key)
	LEFT JOIN record_node_attempts current_attempt ON
		(current_attempt.tenant_id, current_attempt.project_id, current_attempt.record_id, current_attempt.current_node_id) =
		(item.tenant_id, item.project_id, item.id, plan.node_id)
	LEFT JOIN LATERAL (
		SELECT past.attempt, past.snapshot FROM record_node_attempts past
		WHERE (past.tenant_id, past.project_id, past.record_id, past.node_id) =
			(item.tenant_id, item.project_id, item.id, plan.node_id)
		AND past.attempt <= COALESCE(current_attempt.attempt - 1, 2147483647)
		ORDER BY past.attempt DESC LIMIT 1
	) prior_attempt ON true
	CROSS JOIN LATERAL (SELECT
		CASE WHEN current_attempt.attempt IS NOT NULL THEN current_attempt.attempt
			WHEN prior_attempt.attempt < 2147483647 THEN prior_attempt.attempt + 1
			WHEN prior_attempt.attempt IS NULL THEN 1 END AS number,
		CASE WHEN current_attempt.attempt IS NULL OR prior_attempt.attempt = current_attempt.attempt - 1
			THEN prior_attempt.snapshot->>'invalidatedAt'
			WHEN current_attempt.attempt > 1 THEN current_attempt.snapshot->>'openedAt' END AS raw_reopened
	) attempt_state
	CROSS JOIN LATERAL (SELECT CASE
		WHEN attempt_state.raw_reopened COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$'
		AND pg_catalog.pg_input_is_valid(attempt_state.raw_reopened, 'pg_catalog.timestamptz')
		THEN attempt_state.raw_reopened::timestamptz END AS reopened_at
	) attempt_clock`

// A stored node list must match the specific candidate. Older rules continue
// to use their single node or admit all nodes if the selector is absent.
func automationScheduledNodeSelectorSQL(nodeID string) string {
	return `(CASE WHEN r.trigger ? 'nodeIds' THEN
		NOT (r.trigger ? 'nodeId') AND jsonb_typeof(r.trigger->'nodeIds') = 'array'
		AND ((r.trigger->'nodeIds') ? ` + nodeID + `)
		ELSE NULLIF(r.trigger->>'nodeId', '') IS NULL OR ` + nodeID + ` = r.trigger->>'nodeId' END)`
}

var automationDeadlineNodeEligibleSQL = `item.archived_at IS NULL AND item.deleted_at IS NULL AND item.flow_key = r.trigger->>'workflowId'
	AND item.status <> (pinned.snapshot #>> '{nodeFlow,completedStatusId}')
	AND (pinned.snapshot #> '{nodeFlow,nodes}') @> jsonb_build_array(jsonb_build_object('id', plan.node_id))
	AND ` + automationScheduledNodeSelectorSQL("plan.node_id") + `
	AND (current_attempt.attempt IS NULL OR current_attempt.snapshot->>'state' IN ('inactive', 'waiting', 'active'))
	AND attempt_state.number IS NOT NULL`

const automationDeadlineAttemptBoundSQL = `(source.node_attempt <= 1 OR timer.scheduled_for >= source.reopened_at)`

// Keep start and due ranges as separate indexable arms and share their
// workflow-pin and attempt checks.
var automationDeadlineNodeQueueSQL = `
	SELECT item.id, plan.source_date, plan.node_id, attempt_state.number, attempt_clock.reopened_at
	FROM LATERAL (
		SELECT dates.tenant_id, dates.project_id, dates.record_id, dates.flow_key, dates.flow_config_revision, dates.node_id,
			dates.start_date AS source_date
		FROM automation_record_node_dates dates
		WHERE (dates.tenant_id, dates.project_id, dates.flow_key) = (kind.tenant_id, kind.project_id, r.trigger->>'workflowId')
		AND settings.source = 'node_planned_start' AND dates.start_date BETWEEN bounds.earliest AND bounds.latest
		UNION ALL
		SELECT dates.tenant_id, dates.project_id, dates.record_id, dates.flow_key, dates.flow_config_revision, dates.node_id, dates.due_date
		FROM automation_record_node_dates dates
		WHERE (dates.tenant_id, dates.project_id, dates.flow_key) = (kind.tenant_id, kind.project_id, r.trigger->>'workflowId')
		AND settings.source = 'node_planned_due' AND dates.due_date BETWEEN bounds.earliest AND bounds.latest
	) plan
	JOIN records item ON ` + automationDeadlineNodePinSQL + ` AND item.type_id = kind.id
	` + automationDeadlineNodeAttemptSQL + `
	WHERE ` + automationDeadlineNodeEligibleSQL + `
	AND ` + automationScheduledAudienceSQL

func automationNodeDeadlinePreview(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, recordID, nodeID string) (*automationDeadlineSchedule, error) {
	var result automationDeadlineSchedule
	err := tx.QueryRowContext(ctx, `SELECT timer.scheduled_for, source.node_id, source.node_attempt
		FROM automation_rule_revisions r
		JOIN records item ON (item.tenant_id, item.project_id, item.id) = (r.tenant_id, r.project_id, $5)
		`+automationDeadlineSettingsSQL+`
		JOIN automation_record_node_dates plan ON `+automationDeadlineNodePinSQL+`
		`+automationDeadlineNodeAttemptSQL+`
		CROSS JOIN LATERAL (SELECT CASE settings.source
			WHEN 'node_planned_start' THEN plan.start_date WHEN 'node_planned_due' THEN plan.due_date
		END AS source_date, plan.node_id, attempt_state.number AS node_attempt, attempt_clock.reopened_at) source
		`+automationDeadlineTimeSQL+`
		WHERE (r.tenant_id, r.project_id, r.rule_id, r.revision) = ($1,$2,$3,$4)
		AND `+automationDeadlineNodeEligibleSQL+`
		AND ($6::text = '' OR plan.node_id = $6)
		AND timer.scheduled_for IS NOT NULL AND `+automationDeadlineAttemptBoundSQL+`
		ORDER BY timer.scheduled_for, plan.node_id COLLATE "C" LIMIT 1`,
		rule.TenantID, rule.ProjectID, rule.ID, rule.Revision, recordID, nodeID).
		Scan(&result.scheduledFor, &result.nodeID, &result.nodeAttempt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	result.scheduledFor = result.scheduledFor.UTC()
	return &result, nil
}
