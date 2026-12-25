package automation

import (
	"context"
	"database/sql"
	"errors"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

func isAutomationNodeDwell(trigger AutomationTrigger) bool {
	return automationmodel.IsNodeDwell(trigger)
}

// make_interval's minutes are an elapsed time component, with no civil days.
const automationDwellSettingsSQL = `
	CROSS JOIN LATERAL (SELECT r.trigger #>> '{dwell,source}' AS source,
		make_interval(mins => (r.trigger #>> '{dwell,durationMinutes}')::integer) AS duration
	) settings`

const automationDwellPinnedFlowSQL = `(pinned.tenant_id, pinned.project_id, pinned.config_revision, pinned.type_id, pinned.flow_key) =
	(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key)`

const automationDwellNonterminalSQL = `(
	pinned.snapshot->'statuses' @> jsonb_build_array(jsonb_build_object('id', item.status, 'category', 'todo'))
	OR pinned.snapshot->'statuses' @> jsonb_build_array(jsonb_build_object('id', item.status, 'category', 'in_progress'))
)`

const automationDwellStatusSourceSQL = `
	SELECT item.id, ''::text, item.status_entered_revision, item.status_entered_at, item.status
	FROM records item
	JOIN project_record_flows pinned ON ` + automationDwellPinnedFlowSQL + `
	WHERE settings.source = 'status' AND item.archived_at IS NULL AND item.deleted_at IS NULL AND item.terminated_at IS NULL AND item.frozen_at IS NULL
	AND (item.tenant_id, item.project_id, item.type_id) = (kind.tenant_id, kind.project_id, kind.id)
	AND item.status = r.trigger->>'statusId'
	AND (NULLIF(r.trigger->>'workflowId', '') IS NULL OR item.flow_key = r.trigger->>'workflowId')
	AND COALESCE(pinned.snapshot->'nodeFlow', 'null'::jsonb) = 'null'::jsonb
	AND item.status_entered_at IS NOT NULL AND item.status_entered_revision > 0
	AND ` + automationDwellNonterminalSQL + `
	AND ` + automationScheduledAudienceSQL

const automationDwellNodeSourceSQL = `
	SELECT item.id, plan.node_id, plan.attempt::bigint, plan.dwell_opened_at, ''::text
	FROM record_node_attempts plan
	JOIN records item ON (item.tenant_id, item.project_id, item.id) = (plan.tenant_id, plan.project_id, plan.record_id)
	JOIN project_record_flows pinned ON ` + automationDwellPinnedFlowSQL + `
	WHERE settings.source = 'node' AND item.archived_at IS NULL AND item.deleted_at IS NULL AND item.terminated_at IS NULL AND item.frozen_at IS NULL
	AND (plan.tenant_id, plan.project_id, item.type_id) = (kind.tenant_id, kind.project_id, kind.id)
	AND item.flow_key = r.trigger->>'workflowId'
	AND ` + automationScheduledNodeSelectorSQL + `
	AND (pinned.snapshot #> '{nodeFlow,nodes}') @> jsonb_build_array(jsonb_build_object('id', plan.node_id))
	AND item.status <> (pinned.snapshot #>> '{nodeFlow,completedStatusId}')
	AND plan.current_node_id IS NOT NULL AND plan.snapshot->>'state' = 'active' AND plan.dwell_opened_at IS NOT NULL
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

const automationDwellCandidatesSQL = `
	SELECT r.rule_id, r.revision, source.id AS record_id, source.node_id, source.entry_revision, source.entered_at,
		source.status_id, timer.scheduled_for, job.id AS job_id
	` + automationScheduledQueueRulesSQL + automationDwellSettingsSQL + `
	CROSS JOIN LATERAL (SELECT r.created_at - settings.duration AS earliest,
		$1::timestamptz - settings.duration AS latest) bounds
	JOIN LATERAL (
		` + automationDwellStatusSourceSQL + `
		AND item.status_entered_at BETWEEN bounds.earliest AND bounds.latest
		UNION ALL
		` + automationDwellNodeSourceSQL + `
		AND plan.dwell_opened_at BETWEEN bounds.earliest AND bounds.latest
	) source(id, node_id, entry_revision, entered_at, status_id) ON true
	` + automationDwellTimeSQL + `
	CROSS JOIN LATERAL (SELECT '` + automationDwellJobs + `' AS queue_kind,
		jsonb_build_array(r.rule_id,r.revision,source.id,source.node_id,source.entry_revision)::text AS id) job
	WHERE (h.tenant_id, h.project_id) = (p.tenant_id, p.id)
	AND r.enabled AND r.trigger_event_type = 'work_item.dwell_elapsed'
	AND timer.scheduled_for BETWEEN r.created_at AND $1::timestamptz`

const automationDwellUnconsumedSQL = `
	AND NOT EXISTS (SELECT 1 FROM automation_dwell_occurrences done
		WHERE (done.tenant_id, done.project_id, done.rule_id, done.rule_revision, done.record_id, done.node_id, done.entry_revision) =
			(r.tenant_id, r.project_id, r.rule_id, r.revision, source.id, source.node_id, source.entry_revision))`

const automationDwellQueueSQL = automationDwellCandidatesSQL + `
	AND ` + scheduledAutomationJobSelectedSQL + automationDwellUnconsumedSQL + `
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

func (candidate automationDwellCandidate) ruleIdentifier() string { return candidate.ruleID }

// RunNextDwellAutomation executes one current dwell occurrence after obtaining
// the same project lock as a status change or node action.
func (s *Service) RunNextDwellAutomation(ctx context.Context, now time.Time) (bool, error) {
	now = now.UTC()
	key, err := scanAutomationJob(ctx, s.db.QueryRowContext(ctx,
		selectScheduledAutomationJobStart+automationDwellQueueSQL+selectScheduledAutomationJobEnd, now, automationExecutorScopes, ""), automationDwellJobs)
	return runScheduledCandidate(s, ctx, key, err, now, loadAutomationDwellCandidate, s.processAutomationDwellCandidate,
		func(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, candidate automationDwellCandidate) error {
			_, err := consumeAutomationDwell(ctx, tx, rule, candidate)
			return err
		})
}

func loadAutomationDwellCandidate(ctx context.Context, tx *sql.Tx, key jobs.Key, now time.Time) (automationDwellCandidate, error) {
	var candidate automationDwellCandidate
	err := tx.QueryRowContext(ctx, `SELECT due.rule_id, due.revision, due.record_id, due.node_id, due.entry_revision,
		due.entered_at, due.status_id, due.scheduled_for FROM projects p
		JOIN LATERAL (`+automationDwellQueueSQL+`) due ON true
		WHERE (p.tenant_id, p.id) = ($4,$5)`, now, automationExecutorScopes, key.ID, key.TenantID, key.ScopeID).
		Scan(&candidate.ruleID, &candidate.ruleRevision, &candidate.recordID, &candidate.nodeID, &candidate.entryRevision,
			&candidate.enteredAt, &candidate.statusID, &candidate.scheduledFor)
	return candidate, err
}

func (s *Service) processAutomationDwellCandidate(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, configRevision int64,
	candidate automationDwellCandidate) (bool, error) {
	ctx, actor, err := s.loadAutomationRuleExecution(ctx, tx, rule, true)
	if automationDomainCode(err) == "automation_authority_unavailable" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	source, err := s.automationSourceRecord(ctx, tx, actor, rule, candidate.recordID)
	if automationDomainCode(err) == "record_not_found" {
		return false, nil
	}
	if err != nil || source.TypeID != rule.Trigger.TypeID {
		return false, err
	}
	claimed, err := consumeAutomationDwell(ctx, tx, rule, candidate)
	if err != nil || !claimed {
		return false, err
	}
	enteredAt, scheduledFor := candidate.enteredAt.UTC(), candidate.scheduledFor.UTC()
	err = s.processAutomationRun(ctx, tx, actor, rule, configRevision, source, automationRunTrigger{
		scheduledFor: &scheduledFor, nodeID: candidate.nodeID, nodeAttempt: candidate.nodeAttempt(),
		statusID: candidate.statusID, enteredAt: &enteredAt,
	})
	return err == nil, err
}

func consumeAutomationDwell(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, candidate automationDwellCandidate) (bool, error) {
	var inserted int
	err := tx.QueryRowContext(ctx, `INSERT INTO automation_dwell_occurrences
		(tenant_id, project_id, rule_id, rule_revision, record_id, node_id, entry_revision)
		SELECT item.tenant_id, item.project_id, $3, $4::bigint, item.id, $6::text, $7::bigint
		FROM records item WHERE (item.tenant_id, item.project_id, item.id) = ($1,$2,$5)
			AND item.archived_at IS NULL AND item.deleted_at IS NULL AND item.terminated_at IS NULL AND item.frozen_at IS NULL
		ON CONFLICT DO NOTHING RETURNING 1`,
		rule.TenantID, rule.ProjectID, rule.ID, candidate.ruleRevision, candidate.recordID, candidate.nodeID, candidate.entryRevision).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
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
			`+automationDwellNodeSourceSQL+` AND plan.record_id = $5 AND ($6::text = '' OR plan.node_id = $6)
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
