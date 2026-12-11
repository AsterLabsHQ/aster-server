package automation

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ones.local/backend/internal/automationkit"
	platformdb "ones.local/backend/internal/platform/db"
)

const automationDeadlineSettingsSQL = `
	CROSS JOIN LATERAL (SELECT r.trigger #>> '{deadline,source}' AS source,
		(r.trigger #>> '{deadline,offsetDays}')::integer AS offset_days,
		(r.trigger #>> '{deadline,localTime}')::time AS local_time,
		r.trigger #>> '{deadline,timeZone}' AS time_zone) settings`

const automationDeadlinePublicTypeSQL = `project_public_record_type_allows(kind.visibility, kind.read_group_ids)`
const automationDeadlinePublicDateFieldSQL = `field.kind = 'date' AND project_public_field_allows(field.read_role_ids, field.read_group_ids)`

// The candidate must be visible to the public execution audience of its joined type.
const automationScheduledAudienceSQL = `project_public_record_allows(
    item.tenant_id, item.project_id, item.id, item.created_by_member_id,
    item.attributes, kind.visibility, kind.read_group_ids, kind.visibility_rules)`

var automationExecutorScopes = automationkit.ExecutorScopes()

const lockScheduledAutomationProjectStart = `SELECT p.tenant_id, p.id FROM projects p
    JOIN LATERAL (`

const lockScheduledAutomationProjectEnd = `) due ON true
    WHERE p.deleted_at IS NULL AND project_scope_is_active(p.tenant_id, p.id)
    ORDER BY due.scheduled_for, p.tenant_id, p.id LIMIT 1 FOR UPDATE OF p SKIP LOCKED`

// Both worker and preview use the same PostgreSQL civil-time conversion,
// including the database's handling of DST gaps and repeated times.
const automationDeadlineTimeSQL = `
	CROSS JOIN LATERAL (SELECT
		(source.source_date + settings.offset_days + settings.local_time) AT TIME ZONE settings.time_zone AS instant
	) civil
	CROSS JOIN LATERAL (SELECT CASE
		WHEN civil.instant >= TIMESTAMPTZ '0001-01-01 00:00:00+00'
		AND civil.instant < TIMESTAMPTZ '10000-01-01 00:00:00+00'
		THEN civil.instant END AS scheduled_for) timer`

// Finding a still-live grant avoids scanning revoked rules. The worker locks
// and verifies the installation and authorization epoch after the project.
const automationScheduledGrantedRulesSQL = `
	FROM automation_rules h
	JOIN automation_rule_revisions r ON (r.tenant_id, r.project_id, r.rule_id, r.revision) =
		(h.tenant_id, h.project_id, h.id, h.current_revision)
		AND h.deleted_at IS NULL
	JOIN application_project_grants g ON (g.tenant_id, g.project_id, g.installation_id, g.authorization_id) =
		(r.tenant_id, r.project_id, r.installation_id, r.authorization_id) AND g.role = 'editor'
	JOIN application_installations i ON (i.tenant_id, i.id) = (g.tenant_id, g.installation_id)
		AND i.revoked_at IS NULL AND $2::text[] <@ i.authorized_scopes
`

const automationScheduledQueueRulesSQL = automationScheduledGrantedRulesSQL + `
	JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.trigger->>'typeId')
		AND ` + automationDeadlinePublicTypeSQL + `
`

const automationDeadlineIndexedSourcesSQL = `
		SELECT item.id, item.planned_due_date AS source_date, ''::text, 0::integer, NULL::timestamptz FROM records item
		WHERE (item.tenant_id, item.project_id, item.type_id) = (kind.tenant_id, kind.project_id, kind.id)
		AND item.archived_at IS NULL AND item.deleted_at IS NULL AND settings.source = 'planned_due_date'
		AND item.planned_due_date BETWEEN bounds.earliest AND bounds.latest
		AND ` + automationScheduledAudienceSQL + `
		UNION ALL
		SELECT date_value.record_id, date_value.value_date, ''::text, 0::integer, NULL::timestamptz
		FROM field_defs field
		JOIN automation_record_date_values date_value ON (date_value.tenant_id, date_value.project_id, date_value.type_id, date_value.field_id) =
			(field.tenant_id, field.project_id, field.type_id, field.id)
		JOIN records item ON (item.tenant_id, item.project_id, item.type_id, item.id) =
			(date_value.tenant_id, date_value.project_id, date_value.type_id, date_value.record_id)
		WHERE settings.source = 'date_field' AND item.archived_at IS NULL AND item.deleted_at IS NULL
		AND (field.tenant_id, field.project_id, field.type_id, field.id) = (kind.tenant_id, kind.project_id, kind.id, r.trigger->>'fieldId')
		AND ` + automationDeadlinePublicDateFieldSQL + `
		AND date_value.value_date BETWEEN bounds.earliest AND bounds.latest
		AND ` + automationScheduledAudienceSQL + `
		UNION ALL
		` + automationDeadlineNodeQueueSQL

// Exclude records created by the same automation rule (directly or transitively)
// or exceeding bounded automation creation depth to prevent unbounded scheduled loops.
const automationDeadlineNotSelfCreatedSQL = `NOT EXISTS (
	WITH RECURSIVE creation_chain(record_id, rule_id, depth) AS (
		SELECT origin_run.source_record_id, origin_run.rule_id, 1
		FROM audit_events origin_audit
		JOIN automation_runs origin_run ON (origin_run.tenant_id, origin_run.project_id, origin_run.id) =
			(origin_audit.tenant_id, origin_audit.project_id, origin_audit.actor_automation_run_id)
		WHERE (origin_audit.tenant_id, origin_audit.project_id, origin_audit.resource_type, origin_audit.resource_id) =
			(r.tenant_id, r.project_id, 'work_item', source.id::text)
			AND origin_audit.event_type = 'work_item.created'
			AND origin_audit.actor_automation_run_id IS NOT NULL
		UNION ALL
		SELECT parent_run.source_record_id, parent_run.rule_id, chain.depth + 1
		FROM creation_chain chain
		JOIN audit_events parent_audit ON (parent_audit.tenant_id, parent_audit.project_id, parent_audit.resource_type, parent_audit.resource_id) =
			(r.tenant_id, r.project_id, 'work_item', chain.record_id::text)
			AND parent_audit.event_type = 'work_item.created'
			AND parent_audit.actor_automation_run_id IS NOT NULL
		JOIN automation_runs parent_run ON (parent_run.tenant_id, parent_run.project_id, parent_run.id) =
			(parent_audit.tenant_id, parent_audit.project_id, parent_audit.actor_automation_run_id)
		WHERE chain.depth < 8 AND chain.record_id IS NOT NULL
	)
	SELECT 1 FROM creation_chain WHERE rule_id = r.rule_id OR depth >= 8
)`

const automationDeadlineQueueSQL = `
	SELECT r.rule_id, r.revision, source.id AS record_id, source.source_date, timer.scheduled_for,
		source.node_id, source.node_attempt
	` + automationScheduledQueueRulesSQL + automationDeadlineSettingsSQL + `
	CROSS JOIN LATERAL (SELECT
		(r.created_at AT TIME ZONE settings.time_zone)::date - settings.offset_days - 1 AS earliest,
		($1::timestamptz AT TIME ZONE settings.time_zone)::date - settings.offset_days + 1 AS latest
	) bounds
	JOIN LATERAL (` + automationDeadlineIndexedSourcesSQL + `
	) source(id, source_date, node_id, node_attempt, reopened_at) ON true
	` + automationDeadlineTimeSQL + `
	WHERE (h.tenant_id, h.project_id) = (p.tenant_id, p.id)
	AND r.enabled AND r.trigger_event_type = 'work_item.date_reached' AND r.recurrence_generation IS NULL
	AND timer.scheduled_for BETWEEN r.created_at AND $1::timestamptz
	AND ` + automationDeadlineAttemptBoundSQL + `
	AND ` + automationDeadlineNotSelfCreatedSQL + `
	AND NOT EXISTS (SELECT 1 FROM automation_deadline_occurrences done
		WHERE (done.tenant_id, done.project_id, done.rule_id, done.rule_revision, done.record_id, done.source_date,
			done.node_id, done.node_attempt) =
			(r.tenant_id, r.project_id, r.rule_id, r.revision, source.id, source.source_date, source.node_id, source.node_attempt))
	ORDER BY timer.scheduled_for, r.rule_id, source.id, source.node_id COLLATE "C" LIMIT 1`

type automationDeadlineSchedule struct {
	scheduledFor time.Time
	nodeID       string
	nodeAttempt  int
}

type automationDeadlineCandidate struct {
	ruleID       string
	ruleRevision int64
	recordID     string
	sourceDate   time.Time
	automationDeadlineSchedule
}

// Recheck the scope in a fresh read-committed statement after locking the project.
func (s *Service) scheduledAutomationProject(ctx context.Context, tx *sql.Tx, row *sql.Row) (string, string, error) {
	var tenantID, projectID string
	if err := row.Scan(&tenantID, &projectID); err != nil {
		return "", "", err
	}
	active, err := s.collaborators.Worker.LockedProjectScopeActive(ctx, tx, tenantID, projectID)
	if err != nil {
		return "", "", err
	}
	if !active {
		return "", "", sql.ErrNoRows
	}
	return tenantID, projectID, nil
}

// RunNextDeadlineAutomation consumes one due occurrence. Each project command
// and this worker take the same project lock before acting on its records.
func (s *Service) RunNextDeadlineAutomation(ctx context.Context, now time.Time) (bool, error) {
	transaction, err := platformdb.BeginManaged(ctx, s.db, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	now = now.UTC()
	tenantID, projectID, err := s.scheduledAutomationProject(ctx, tx, tx.QueryRowContext(ctx,
		lockScheduledAutomationProjectStart+automationDeadlineQueueSQL+lockScheduledAutomationProjectEnd, now, automationExecutorScopes))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	// Re-read schedules, rule revisions and authorization after the lock.
	var candidate automationDeadlineCandidate
	var configRevision int64
	err = tx.QueryRowContext(ctx, `SELECT due.rule_id, due.revision, due.record_id, due.source_date,
		due.scheduled_for, due.node_id, due.node_attempt, COALESCE(p.current_config_revision, 0) FROM projects p
		JOIN LATERAL (`+automationDeadlineQueueSQL+`) due ON true
		WHERE (p.tenant_id, p.id) = ($3,$4)`, now, automationExecutorScopes, tenantID, projectID).
		Scan(&candidate.ruleID, &candidate.ruleRevision, &candidate.recordID, &candidate.sourceDate, &candidate.scheduledFor,
			&candidate.nodeID, &candidate.nodeAttempt, &configRevision)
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
	if err := s.processAutomationDeadlineCandidate(ctx, tx, rule, configRevision, candidate); err != nil {
		return false, err
	}
	if err := transaction.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) processAutomationDeadlineCandidate(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, configRevision int64,
	candidate automationDeadlineCandidate) error {
	ctx, actor, err := s.loadAutomationRuleExecution(ctx, tx, rule, true)
	if automationDomainCode(err) == "automation_authority_unavailable" {
		return nil
	}
	if err != nil {
		return err
	}
	source, err := s.automationSourceRecord(ctx, tx, actor, rule, candidate.recordID)
	if automationDomainCode(err) == "record_not_found" {
		return nil
	}
	if err != nil || source.TypeID != rule.Trigger.TypeID {
		return err
	}
	allowed, err := automationDeadlineSourceAllowed(ctx, tx, rule)
	if err != nil || !allowed {
		return err
	}
	var claimed int
	err = tx.QueryRowContext(ctx, `INSERT INTO automation_deadline_occurrences
		(tenant_id, project_id, rule_id, rule_revision, record_id, source_date, node_id, node_attempt)
		SELECT item.tenant_id, item.project_id, $3, $4::bigint, item.id, $6::date, $7::text, $8::integer
		FROM records item WHERE (item.tenant_id, item.project_id, item.id) = ($1,$2,$5)
			AND item.archived_at IS NULL AND item.deleted_at IS NULL
		ON CONFLICT DO NOTHING RETURNING 1`,
		rule.TenantID, rule.ProjectID, rule.ID, candidate.ruleRevision, candidate.recordID, candidate.sourceDate,
		candidate.nodeID, candidate.nodeAttempt).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	scheduledFor := candidate.scheduledFor.UTC()
	return s.processAutomationRun(ctx, tx, actor, rule, configRevision, source, automationRunTrigger{
		scheduledFor: &scheduledFor, nodeID: candidate.nodeID, nodeAttempt: candidate.nodeAttempt,
	})
}

func automationDeadlineSourceAllowed(ctx context.Context, tx *sql.Tx, rule automationRuleRevision) (bool, error) {
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM entity_types kind WHERE (kind.tenant_id, kind.project_id, kind.id) = ($1,$2,$3)
		AND `+automationDeadlinePublicTypeSQL+`
		AND ($4::text = '' OR EXISTS (
			SELECT 1 FROM field_defs field WHERE (field.tenant_id, field.project_id, field.type_id, field.id) = ($1,$2,$3,$4)
			AND `+automationDeadlinePublicDateFieldSQL+`
		)))`, rule.TenantID, rule.ProjectID, rule.Trigger.TypeID, rule.Trigger.FieldID).Scan(&allowed)
	return allowed, err
}

func automationDeadlinePreviewTime(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, recordID string) (*time.Time, error) {
	var scheduledFor sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT timer.scheduled_for FROM automation_rule_revisions r
		JOIN records item ON (item.tenant_id, item.project_id, item.id) = (r.tenant_id, r.project_id, $5)
		`+automationDeadlineSettingsSQL+`
		LEFT JOIN automation_record_date_values date_value
			ON (date_value.tenant_id, date_value.project_id, date_value.type_id, date_value.record_id, date_value.field_id) =
				(item.tenant_id, item.project_id, item.type_id, item.id, r.trigger->>'fieldId')
			AND settings.source = 'date_field'
		CROSS JOIN LATERAL (SELECT CASE settings.source
			WHEN 'planned_due_date' THEN item.planned_due_date WHEN 'date_field' THEN date_value.value_date
		END AS source_date) source
		`+automationDeadlineTimeSQL+`
		WHERE (r.tenant_id, r.project_id, r.rule_id, r.revision) = ($1,$2,$3,$4)`,
		rule.TenantID, rule.ProjectID, rule.ID, rule.Revision, recordID).Scan(&scheduledFor)
	if err != nil || !scheduledFor.Valid {
		return nil, err
	}
	value := scheduledFor.Time.UTC()
	return &value, nil
}

type automationDeadlinePreview struct {
	ScheduledFor              *time.Time
	NodeID                    string
	NodeAttempt               int
	OccurrenceDate, DatePhase string
	ReasonCode                string
	Failed                    bool
}

func (s *Service) previewAutomationDeadline(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, source automationWorkItem,
	nodeID string, now time.Time,
) (automationDeadlinePreview, error) {
	var result automationDeadlinePreview
	allowed, err := automationDeadlineSourceAllowed(ctx, tx, rule)
	if err != nil || !allowed {
		return result, err
	}
	if rule.Trigger.Deadline.Recurrence != nil {
		stopped, err := s.automationRecurringDeadlineStopped(ctx, tx, rule, source)
		if err != nil {
			if code := automationDomainCode(err); code != "" {
				result.ReasonCode, result.Failed = code, true
				return result, nil
			}
			return result, err
		}
		if stopped {
			result.ReasonCode = "recurrence_stopped"
			return result, nil
		}
		schedule, err := automationRecurringDeadlinePreview(ctx, tx, rule, source.ID, nodeID, now)
		if err != nil {
			return result, err
		}
		if schedule.stopped {
			result.ReasonCode = "recurrence_stopped"
			return result, nil
		}
		if schedule.instant.Valid {
			when := schedule.instant.Time.UTC()
			result.ScheduledFor, result.NodeID, result.NodeAttempt = &when, schedule.nodeID, schedule.attempt
			result.OccurrenceDate, result.DatePhase = schedule.date, schedule.phase
		}
		return result, nil
	}
	if isAutomationNodeDeadline(rule.Trigger) {
		schedule, err := automationNodeDeadlinePreview(ctx, tx, rule, source.ID, nodeID)
		if err == nil && schedule != nil {
			result.ScheduledFor, result.NodeID, result.NodeAttempt = &schedule.scheduledFor, schedule.nodeID, schedule.nodeAttempt
		}
		return result, err
	}
	result.ScheduledFor, err = automationDeadlinePreviewTime(ctx, tx, rule, source.ID)
	return result, err
}
