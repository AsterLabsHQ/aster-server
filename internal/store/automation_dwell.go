package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func isAutomationNodeDwell(trigger AutomationTrigger) bool {
	return trigger.EventType == automationDwellEventType && trigger.Dwell != nil && trigger.Dwell.Source == automationDwellNode
}

// make_interval's minutes are an elapsed time component, with no civil days.
const automationDwellSettingsSQL = `
	CROSS JOIN LATERAL (SELECT r.trigger #>> '{dwell,source}' AS source,
		make_interval(mins => (r.trigger #>> '{dwell,durationMinutes}')::integer) AS duration
	) settings`

const automationDwellPinnedFlowSQL = `(pinned.tenant_id, pinned.project_id, pinned.config_revision, pinned.type_id, pinned.flow_key) =
	(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key)`

const automationDwellStatusDefinitionsSQL = `
	LEFT JOIN LATERAL (
		SELECT listed_type.entry->'workflow' AS workflow
		FROM project_config_revisions config
		CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(config.snapshot->'types') = 'array'
			THEN config.snapshot->'types' ELSE '[]'::jsonb END) listed_type(entry)
		WHERE item.flow_key IS NULL AND (config.tenant_id, config.project_id, config.revision) =
			(item.tenant_id, item.project_id, item.config_revision)
		AND listed_type.entry->>'id' = item.type_id
	) legacy ON true
	CROSS JOIN LATERAL (SELECT
		CASE WHEN item.flow_key IS NULL THEN legacy.workflow->'statuses' ELSE pinned.snapshot->'statuses' END AS statuses,
		item.flow_key IS NULL AND COALESCE(legacy.workflow, 'null'::jsonb) = 'null'::jsonb AS is_legacy_default
	) status_definition`

const automationDwellNonterminalSQL = `(
	(status_definition.is_legacy_default AND item.status IN ('todo', 'in_progress'))
	OR status_definition.statuses @> jsonb_build_array(jsonb_build_object('id', item.status, 'category', 'todo'))
	OR status_definition.statuses @> jsonb_build_array(jsonb_build_object('id', item.status, 'category', 'in_progress'))
)`

var automationDwellStatusSourceSQL = `
	SELECT item.id, ''::text, item.status_entered_revision, item.status_entered_at, item.status
	FROM records item
	LEFT JOIN project_record_flows pinned ON ` + automationDwellPinnedFlowSQL + `
	` + automationDwellStatusDefinitionsSQL + `
	WHERE settings.source = 'status' AND item.archived_at IS NULL AND item.deleted_at IS NULL
	AND (item.tenant_id, item.project_id, item.type_id) = (kind.tenant_id, kind.project_id, kind.id)
	AND item.status = r.trigger->>'statusId'
	AND (NULLIF(r.trigger->>'workflowId', '') IS NULL OR item.flow_key = r.trigger->>'workflowId')
	AND COALESCE(pinned.snapshot->'nodeFlow', 'null'::jsonb) = 'null'::jsonb
	AND item.status_entered_at IS NOT NULL AND item.status_entered_revision > 0
	AND ` + automationDwellNonterminalSQL + `
	AND ` + automationScheduledAudienceSQL

var automationDwellNodeSourceSQL = `
	SELECT item.id, node.node_id, node.attempt::bigint, node.dwell_opened_at, ''::text
	FROM record_node_attempts node
	JOIN records item ON (item.tenant_id, item.project_id, item.id) = (node.tenant_id, node.project_id, node.record_id)
	JOIN project_record_flows pinned ON ` + automationDwellPinnedFlowSQL + `
	CROSS JOIN LATERAL (SELECT pinned.snapshot->'statuses' AS statuses, false AS is_legacy_default) status_definition
	WHERE settings.source = 'node' AND item.archived_at IS NULL AND item.deleted_at IS NULL
	AND (node.tenant_id, node.project_id, item.type_id) = (kind.tenant_id, kind.project_id, kind.id)
	AND item.flow_key = r.trigger->>'workflowId'
	AND ` + automationScheduledNodeSelectorSQL("node.node_id") + `
	AND (pinned.snapshot #> '{nodeFlow,nodes}') @> jsonb_build_array(jsonb_build_object('id', node.node_id))
	AND item.status <> (pinned.snapshot #>> '{nodeFlow,completedStatusId}')
	AND node.current_node_id IS NOT NULL AND node.snapshot->>'state' = 'active' AND node.dwell_opened_at IS NOT NULL
	AND ` + automationDwellNonterminalSQL + `
	AND ` + automationScheduledAudienceSQL

// Validate both timestamps against the years representable in JSON. The CASE
// prevents adding an interval to a corrupted out-of-range entry timestamp.
const automationDwellTimeSQL = `
	CROSS JOIN LATERAL (SELECT CASE
		WHEN source.entered_at >= TIMESTAMPTZ '0001-01-01 00:00:00+00'
		AND source.entered_at < TIMESTAMPTZ '10000-01-01 00:00:00+00'
		THEN source.entered_at + settings.duration END AS instant) elapsed
	CROSS JOIN LATERAL (SELECT CASE
		WHEN elapsed.instant >= TIMESTAMPTZ '0001-01-01 00:00:00+00'
		AND elapsed.instant < TIMESTAMPTZ '10000-01-01 00:00:00+00'
		THEN elapsed.instant END AS scheduled_for) timer`

var automationDwellQueueSQL = `
	SELECT r.rule_id, r.revision, source.id AS record_id, source.node_id, source.entry_revision, source.entered_at,
		source.status_id, timer.scheduled_for
	` + automationScheduledQueueRulesSQL + automationDwellSettingsSQL + `
	CROSS JOIN LATERAL (SELECT r.created_at - settings.duration AS earliest,
		$1::timestamptz - settings.duration AS latest) bounds
	JOIN LATERAL (
		` + automationDwellStatusSourceSQL + `
		AND item.status_entered_at BETWEEN bounds.earliest AND bounds.latest
		UNION ALL
		` + automationDwellNodeSourceSQL + `
		AND node.dwell_opened_at BETWEEN bounds.earliest AND bounds.latest
	) source(id, node_id, entry_revision, entered_at, status_id) ON true
	` + automationDwellTimeSQL + `
	WHERE (h.tenant_id, h.project_id) = (p.tenant_id, p.id)
	AND r.enabled AND r.trigger_event_type = 'work_item.dwell_elapsed'
	AND timer.scheduled_for BETWEEN r.created_at AND $1::timestamptz
	AND NOT EXISTS (SELECT 1 FROM automation_dwell_occurrences done
		WHERE (done.tenant_id, done.project_id, done.rule_id, done.rule_revision, done.record_id, done.node_id, done.entry_revision) =
			(r.tenant_id, r.project_id, r.rule_id, r.revision, source.id, source.node_id, source.entry_revision))
	ORDER BY timer.scheduled_for, r.rule_id, source.id, source.node_id COLLATE "C" LIMIT 1`

type automationDwellSchedule struct {
	nodeID        string
	entryRevision int64
	enteredAt     time.Time
	statusID      string
	scheduledFor  time.Time
}

func (schedule automationDwellSchedule) nodeAttempt() int {
	if schedule.nodeID == "" {
		return 0
	}
	return int(schedule.entryRevision)
}

type automationDwellCandidate struct {
	ruleID       string
	ruleRevision int64
	recordID     string
	automationDwellSchedule
}

// RunNextDwellAutomation executes one current dwell occurrence after obtaining
// the same project lock as a status change or node action.
func (s *Store) RunNextDwellAutomation(ctx context.Context, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now = now.UTC()
	tenantID, projectID, err := lockScheduledAutomationProject(ctx, tx, automationDwellQueueSQL, now)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var candidate automationDwellCandidate
	var configRevision int64
	err = tx.QueryRowContext(ctx, `SELECT due.rule_id, due.revision, due.record_id, due.node_id, due.entry_revision,
		due.entered_at, due.status_id, due.scheduled_for, COALESCE(p.current_config_revision, 0) FROM projects p
		JOIN LATERAL (`+automationDwellQueueSQL+`) due ON true
		WHERE (p.tenant_id, p.id) = ($3,$4)`, now, automationExecutorScopes, tenantID, projectID).
		Scan(&candidate.ruleID, &candidate.ruleRevision, &candidate.recordID, &candidate.nodeID, &candidate.entryRevision,
			&candidate.enteredAt, &candidate.statusID, &candidate.scheduledFor, &configRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rule, err := loadAutomationRule(ctx, tx, tenantID, projectID, candidate.ruleID)
	if err != nil {
		return false, err
	}
	if err := processAutomationDwellCandidate(ctx, tx, rule, configRevision, candidate); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func processAutomationDwellCandidate(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, configRevision int64,
	candidate automationDwellCandidate) error {
	actor, err := automationRuleActor(ctx, tx, rule, true)
	if automationDomainCode(err) == "automation_authority_unavailable" {
		return nil
	}
	if err != nil {
		return err
	}
	source, err := automationSourceRecord(ctx, tx, actor, rule, candidate.recordID)
	if automationDomainCode(err) == "record_not_found" {
		return nil
	}
	if err != nil || source.TypeID != rule.Trigger.TypeID {
		return err
	}
	var claimed int
	err = tx.QueryRowContext(ctx, `INSERT INTO automation_dwell_occurrences
		(tenant_id, project_id, rule_id, rule_revision, record_id, node_id, entry_revision)
		SELECT item.tenant_id, item.project_id, $3, $4::bigint, item.id, $6::text, $7::bigint
		FROM records item WHERE (item.tenant_id, item.project_id, item.id) = ($1,$2,$5)
			AND item.archived_at IS NULL AND item.deleted_at IS NULL
		ON CONFLICT DO NOTHING RETURNING 1`,
		rule.TenantID, rule.ProjectID, rule.ID, candidate.ruleRevision, source.ID, candidate.nodeID, candidate.entryRevision).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	enteredAt, scheduledFor := candidate.enteredAt.UTC(), candidate.scheduledFor.UTC()
	return processAutomationRun(ctx, tx, actor, rule, configRevision, source, automationRunTrigger{
		scheduledFor: &scheduledFor, nodeID: candidate.nodeID, nodeAttempt: candidate.nodeAttempt(),
		statusID: candidate.statusID, enteredAt: &enteredAt,
	})
}

func automationDwellPreview(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, recordID, nodeID string) (*automationDwellSchedule, error) {
	var result automationDwellSchedule
	err := tx.QueryRowContext(ctx, `SELECT source.node_id, source.entry_revision, source.entered_at, source.status_id, timer.scheduled_for
		FROM automation_rule_revisions r
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.trigger->>'typeId')
			AND `+automationDeadlinePublicTypeSQL+automationDwellSettingsSQL+`
		JOIN LATERAL (
			`+automationDwellStatusSourceSQL+` AND item.id = $5
			UNION ALL
			`+automationDwellNodeSourceSQL+` AND node.record_id = $5 AND ($6::text = '' OR node.node_id = $6)
		) source(id, node_id, entry_revision, entered_at, status_id) ON true
		`+automationDwellTimeSQL+`
		WHERE (r.tenant_id, r.project_id, r.rule_id, r.revision) = ($1,$2,$3,$4)
		AND timer.scheduled_for IS NOT NULL
		ORDER BY (NOT r.enabled OR timer.scheduled_for >= r.created_at) DESC,
			timer.scheduled_for, source.node_id COLLATE "C" LIMIT 1`,
		rule.TenantID, rule.ProjectID, rule.ID, rule.Revision, recordID, nodeID).
		Scan(&result.nodeID, &result.entryRevision, &result.enteredAt, &result.statusID, &result.scheduledFor)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	result.enteredAt, result.scheduledFor = result.enteredAt.UTC(), result.scheduledFor.UTC()
	return &result, nil
}
