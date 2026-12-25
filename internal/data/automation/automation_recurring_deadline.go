package automation

import (
	"context"
	"database/sql"
	"errors"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

const automationRecurringSettingsSQL = `
	CROSS JOIN LATERAL (SELECT NULLIF((r.trigger #>> '{deadline,recurrence,everyDays}')::integer, 0) AS every_days) recurrence
	LEFT JOIN LATERAL (
		SELECT (initial.trigger #>> '{deadline,localTime}')::time AS local_time
		FROM automation_rule_revisions initial
		WHERE (initial.tenant_id, initial.project_id, initial.rule_id) = (r.tenant_id, r.project_id, r.rule_id)
		AND initial.revision BETWEEN r.recurrence_generation AND r.revision
		AND initial.recurrence_generation = r.recurrence_generation AND initial.enabled
		AND initial.recurrence_started_at = r.recurrence_started_at
		ORDER BY initial.revision LIMIT 1
	) initial_clock ON true`

const automationRecurringSeriesScopeSQL = `(series.tenant_id, series.project_id, series.rule_id, series.generation) =
	(r.tenant_id, r.project_id, r.rule_id, r.recurrence_generation)`

const automationRecurringSeriesSourceSQL = `(series.record_id, series.node_id, series.node_attempt, series.source_date) =
	(source.id, source.node_id, source.node_attempt, source.source_date)`

// Suppress rules with a missing or no longer public end-condition field before
// choosing work. Preview validates the same fields against the live definition.
const automationRecurringPublicStopFieldsSQL = `NOT EXISTS (
	SELECT 1 FROM jsonb_array_elements(COALESCE(r.trigger #> '{deadline,recurrence,stopWhen}', '[]'::jsonb)) predicate
	LEFT JOIN field_defs stop_field ON (stop_field.tenant_id, stop_field.project_id, stop_field.type_id, stop_field.id) =
		(kind.tenant_id, kind.project_id, kind.id, predicate->>'fieldId')
	WHERE COALESCE(predicate->>'fieldId', '') <> '' AND NOT project_public_field_allows(stop_field.read_role_ids, stop_field.read_group_ids)
)`

// The due-index arm and preview share current source resolution. The expressions
// are fixed SQL written at the call sites. Reopened nodes retain their existing
// pin and eligibility checks from single-date scheduling.
const automationRecurringCurrentSourcesSQL = `SELECT item.id, CASE settings.source WHEN 'planned_due_date' THEN item.planned_due_date
			WHEN 'date_field' THEN date_value.value_date END AS source_date,
		''::text AS node_id, 0::integer AS node_attempt, NULL::timestamptz AS reopened_at
	FROM records item
	LEFT JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id, field.id) =
		(item.tenant_id, item.project_id, item.type_id, r.trigger->>'fieldId') AND ` + automationDeadlinePublicDateFieldSQL + `
	LEFT JOIN automation_record_date_values date_value ON
		(date_value.tenant_id, date_value.project_id, date_value.type_id, date_value.record_id, date_value.field_id) =
		(field.tenant_id, field.project_id, field.type_id, item.id, field.id)
	WHERE (item.tenant_id, item.project_id, item.type_id, item.id) = (kind.tenant_id, kind.project_id, kind.id, selection.record_id)
	AND item.archived_at IS NULL AND item.deleted_at IS NULL AND item.terminated_at IS NULL AND item.frozen_at IS NULL AND settings.source IN ('planned_due_date','date_field') AND selection.node_id = ''
	AND ` + automationScheduledAudienceSQL + `
	UNION ALL
	SELECT item.id, CASE settings.source WHEN 'node_planned_start' THEN plan.start_date
			WHEN 'node_planned_due' THEN plan.due_date END,
		plan.node_id, attempt_state.number, attempt_clock.reopened_at
	FROM records item
	JOIN automation_record_node_dates plan ON ` + automationDeadlineNodePinSQL + `
	` + automationDeadlineNodeAttemptSQL + `
	WHERE (item.tenant_id, item.project_id, item.type_id, item.id) = (kind.tenant_id, kind.project_id, kind.id, selection.record_id)
	AND settings.source IN ('node_planned_start','node_planned_due') AND (selection.any_node OR plan.node_id = selection.node_id)
	AND ` + automationDeadlineNodeEligibleSQL + ` AND ` + automationScheduledAudienceSQL

// Compute a constant number of dates on the recurrence lattice. The closest
// candidate can straddle a local-time/DST or UTC floor, so check its neighbors
// before choosing the latest due slot, otherwise the first upcoming slot.
// Bootstrap eligibility uses the original enabled clock. In an unenabled
// preview the authored clock is also the hypothetical first clock.
const automationRecurringClockSQL = `CROSS JOIN LATERAL (SELECT source.source_date + settings.offset_days AS anchor_day,
		GREATEST(COALESCE(r.recurrence_active_since, r.created_at), source.reopened_at) AS active_since) series_clock
	CROSS JOIN LATERAL (SELECT (series_clock.anchor_day + CASE WHEN r.recurrence_started_at IS NULL AND NOT r.enabled
		THEN settings.local_time ELSE initial_clock.local_time END) AT TIME ZONE settings.time_zone AS first_at,
		GREATEST((GREATEST(clock_input.now_at, series_clock.active_since) AT TIME ZONE settings.time_zone)::date,
			source.next_local_date, series_clock.anchor_day) AS around_day) series_calendar
	CROSS JOIN LATERAL (SELECT series_clock.anchor_day +
		(((series_calendar.around_day - series_clock.anchor_day) / recurrence.every_days) * recurrence.every_days) AS near_day) series_lattice
	LEFT JOIN LATERAL (
		SELECT days.local_date, candidate.scheduled_for,
			CASE WHEN days.local_date < source.source_date THEN 'early'
				WHEN days.local_date = source.source_date THEN 'due' ELSE 'late' END AS date_phase
		FROM (VALUES (series_lattice.near_day - recurrence.every_days), (series_lattice.near_day),
			(series_lattice.near_day + recurrence.every_days), (series_lattice.near_day + 2 * recurrence.every_days)) days(local_date)
		CROSS JOIN LATERAL (SELECT (days.local_date + settings.local_time) AT TIME ZONE settings.time_zone AS scheduled_for) candidate
		WHERE days.local_date >= GREATEST(series_clock.anchor_day, source.next_local_date)
		AND days.local_date >= DATE '0001-01-01' AND days.local_date < DATE '10000-01-01'
		AND candidate.scheduled_for >= series_clock.active_since
		AND candidate.scheduled_for >= TIMESTAMPTZ '0001-01-01 00:00:00+00'
		AND candidate.scheduled_for < TIMESTAMPTZ '10000-01-01 00:00:00+00'
		ORDER BY (candidate.scheduled_for <= clock_input.now_at) DESC,
			CASE WHEN candidate.scheduled_for <= clock_input.now_at THEN days.local_date END DESC, days.local_date
		LIMIT 1
	) slot ON (source.node_attempt <= 1 OR source.reopened_at IS NOT NULL)`

const automationRecurringDeadlineCandidatesSQL = `
	SELECT r.rule_id, r.revision, r.recurrence_generation AS generation, source.id AS record_id,
		source.source_date, slot.scheduled_for, source.node_id, source.node_attempt,
		to_char(slot.local_date, 'YYYY-MM-DD') AS occurrence_date, slot.date_phase, job.id AS job_id
	` + automationScheduledQueueRulesSQL + automationDeadlineSettingsSQL + automationRecurringSettingsSQL + `
	CROSS JOIN LATERAL (SELECT
		(r.recurrence_started_at AT TIME ZONE settings.time_zone)::date - settings.offset_days - 1 AS earliest,
		($1::timestamptz AT TIME ZONE settings.time_zone)::date - settings.offset_days + 1 AS latest) bounds
	JOIN LATERAL (
		SELECT source.*, NULL::date, false
		FROM (` + automationDeadlineIndexedSourcesSQL + `) source(id, source_date, node_id, node_attempt, reopened_at)
		WHERE NOT EXISTS (SELECT 1 FROM automation_deadline_series series WHERE ` + automationRecurringSeriesScopeSQL + `
			AND ` + automationRecurringSeriesSourceSQL + `)
		UNION ALL
		SELECT source.*, series.next_local_date, true
		FROM automation_deadline_series series
		CROSS JOIN LATERAL (SELECT series.record_id, series.node_id, false AS any_node) selection
		JOIN LATERAL (` + automationRecurringCurrentSourcesSQL + `)
			source ON ` + automationRecurringSeriesSourceSQL + `
		WHERE ` + automationRecurringSeriesScopeSQL + `
		AND series.next_local_date <= ($1::timestamptz AT TIME ZONE settings.time_zone)::date + 1
	) source(id, source_date, node_id, node_attempt, reopened_at, next_local_date, started) ON true
	CROSS JOIN LATERAL (SELECT $1::timestamptz AS now_at) clock_input
	` + automationRecurringClockSQL + `
	CROSS JOIN LATERAL (SELECT '` + automationRecurringJobs + `' AS queue_kind,
		jsonb_build_array(r.rule_id,r.revision,r.recurrence_generation,source.id,to_char(source.source_date,'YYYY-MM-DD'),
			source.node_id,source.node_attempt,to_char(slot.local_date,'YYYY-MM-DD'))::text AS id) job
	WHERE (h.tenant_id, h.project_id) = (p.tenant_id, p.id)
	AND r.enabled AND r.trigger_event_type = 'work_item.date_reached' AND r.recurrence_generation IS NOT NULL
	AND ` + automationRecurringPublicStopFieldsSQL + `
	AND ` + automationDeadlineNotSelfCreatedSQL + `
	AND (source.started OR series_calendar.first_at >= r.recurrence_started_at)
	AND slot.scheduled_for <= $1::timestamptz`

const automationRecurringDeadlineQueueSQL = automationRecurringDeadlineCandidatesSQL + `
	AND ` + scheduledAutomationJobSelectedSQL + `
	ORDER BY slot.scheduled_for, r.rule_id, source.id, source.node_id COLLATE "C" LIMIT 1`

type automationRecurringDeadlineCandidate struct {
	automationDeadlineCandidate
	generation     int64
	occurrenceDate string
	datePhase      string
}

// RunNextRecurringDeadlineAutomation advances a single current series. The
// series high-water mark and the action receipt commit in the same transaction.
func (s *Service) RunNextRecurringDeadlineAutomation(ctx context.Context, now time.Time) (bool, error) {
	now = now.UTC()
	key, err := scanAutomationJob(ctx, s.db.QueryRowContext(ctx,
		selectScheduledAutomationJobStart+automationRecurringDeadlineQueueSQL+selectScheduledAutomationJobEnd,
		now, automationExecutorScopes, ""), automationRecurringJobs)
	return runScheduledCandidate(s, ctx, key, err, now, loadAutomationRecurringCandidate, s.processAutomationRecurringDeadlineCandidate,
		func(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, candidate automationRecurringDeadlineCandidate) error {
			_, err := advanceAutomationRecurringSeries(ctx, tx, rule, candidate, false)
			return err
		})
}

func loadAutomationRecurringCandidate(ctx context.Context, tx *sql.Tx, key jobs.Key, now time.Time) (automationRecurringDeadlineCandidate, error) {
	var candidate automationRecurringDeadlineCandidate
	err := tx.QueryRowContext(ctx, `SELECT due.rule_id, due.revision, due.generation, due.record_id, due.source_date,
		due.scheduled_for, due.node_id, due.node_attempt, due.occurrence_date, due.date_phase FROM projects p
		JOIN LATERAL (`+automationRecurringDeadlineQueueSQL+`) due ON true
		WHERE (p.tenant_id, p.id) = ($4,$5)`, now, automationExecutorScopes, key.ID, key.TenantID, key.ScopeID).
		Scan(&candidate.ruleID, &candidate.ruleRevision, &candidate.generation, &candidate.recordID, &candidate.sourceDate,
			&candidate.scheduledFor, &candidate.nodeID, &candidate.nodeAttempt, &candidate.occurrenceDate, &candidate.datePhase)
	return candidate, err
}

func (s *Service) processAutomationRecurringDeadlineCandidate(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, configRevision int64,
	candidate automationRecurringDeadlineCandidate) (bool, error) {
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
	allowed, err := automationDeadlineSourceAllowed(ctx, tx, rule)
	if err != nil || !allowed {
		return false, err
	}
	stopped, err := s.automationRecurringDeadlineStopped(ctx, tx, rule, source)
	if err != nil && automationDomainCode(err) == "" {
		return false, err
	}
	// An invalid public condition is recorded by processAutomationRun's full
	// definition validation. The private-field queue filter precedes this path.
	claimed, err := advanceAutomationRecurringSeries(ctx, tx, rule, candidate, stopped)
	if err != nil || !claimed || stopped {
		return claimed, err
	}
	scheduledFor := candidate.scheduledFor.UTC()
	err = s.processAutomationRun(ctx, tx, actor, rule, configRevision, source, automationRunTrigger{
		scheduledFor: &scheduledFor, nodeID: candidate.nodeID, nodeAttempt: candidate.nodeAttempt,
		occurrenceDate: candidate.occurrenceDate, datePhase: candidate.datePhase,
	})
	return err == nil, err
}

func advanceAutomationRecurringSeries(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, candidate automationRecurringDeadlineCandidate, stopped bool) (bool, error) {
	var inserted int
	err := tx.QueryRowContext(ctx, `INSERT INTO automation_deadline_series
		(tenant_id, project_id, rule_id, generation, record_id, node_id, node_attempt, source_date, next_local_date)
		SELECT item.tenant_id, item.project_id, $3, $4, item.id, $6, $7, $8,
			CASE WHEN NOT $9::boolean AND $10::date + $11::integer < DATE '10000-01-01' THEN $10::date + $11::integer END
		FROM records item WHERE (item.tenant_id, item.project_id, item.id) = ($1,$2,$5)
			AND item.archived_at IS NULL AND item.deleted_at IS NULL AND item.terminated_at IS NULL AND item.frozen_at IS NULL
		ON CONFLICT (tenant_id, project_id, rule_id, generation, record_id, node_id, node_attempt, source_date)
		DO UPDATE SET next_local_date = EXCLUDED.next_local_date
		WHERE automation_deadline_series.next_local_date <= $10::date RETURNING 1`,
		rule.TenantID, rule.ProjectID, rule.ID, candidate.generation, candidate.recordID, candidate.nodeID, candidate.nodeAttempt,
		candidate.sourceDate, stopped, candidate.occurrenceDate, rule.Trigger.Deadline.Recurrence.EveryDays).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) automationRecurringDeadlineStopped(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, source automationWorkItem) (bool, error) {
	if source.ArchivedAt != nil || source.TerminatedAt != nil || source.StatusCategory == "done" {
		return true, nil
	}
	stopWhen := rule.Trigger.Deadline.Recurrence.StopWhen
	if len(stopWhen) == 0 {
		return false, nil
	}
	if err := s.collaborators.Worker.ValidateRecurrenceConditions(ctx, tx, rule.TenantID, rule.ProjectID, source.TypeID, stopWhen); err != nil {
		return false, err
	}
	return s.matchAutomationConditions(ctx, tx, rule, source.ID, stopWhen, automationmodel.ConditionMatchAll)
}

type automationRecurringDeadlinePreviewResult struct {
	date    string
	phase   string
	nodeID  string
	attempt int
	instant sql.NullTime
	stopped bool
}

func automationRecurringDeadlinePreview(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, recordID, nodeID string,
	now time.Time) (automationRecurringDeadlinePreviewResult, error) {
	var result automationRecurringDeadlinePreviewResult
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(to_char(slot.local_date, 'YYYY-MM-DD'), ''), COALESCE(slot.date_phase,''),
		source.node_id, source.node_attempt, slot.scheduled_for, source.stopped
		FROM automation_rule_revisions r
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.trigger->>'typeId')
		`+automationDeadlineSettingsSQL+automationRecurringSettingsSQL+`
		CROSS JOIN LATERAL (SELECT $5::uuid AS record_id, $6::text AS node_id, $6::text = '' AS any_node) selection
		JOIN LATERAL (
			SELECT source.*, series.next_local_date, series.generation IS NOT NULL AS started,
				series.generation IS NOT NULL AND series.next_local_date IS NULL AS stopped
			FROM (`+automationRecurringCurrentSourcesSQL+`) source
			LEFT JOIN automation_deadline_series series ON `+automationRecurringSeriesScopeSQL+` AND `+automationRecurringSeriesSourceSQL+`
		) source ON true
		CROSS JOIN LATERAL (SELECT $7::timestamptz AS now_at) clock_input
		`+automationRecurringClockSQL+`
		WHERE (r.tenant_id, r.project_id, r.rule_id, r.revision) = ($1,$2,$3,$4)
		AND `+automationDeadlineNotSelfCreatedSQL+`
		AND (source.stopped OR (slot.scheduled_for IS NOT NULL AND (source.started OR
			series_calendar.first_at >= COALESCE(r.recurrence_started_at,r.created_at))))
		ORDER BY source.stopped, slot.scheduled_for, source.node_id COLLATE "C" LIMIT 1`,
		rule.TenantID, rule.ProjectID, rule.ID, rule.Revision, recordID, nodeID, now.UTC()).
		Scan(&result.date, &result.phase, &result.nodeID, &result.attempt, &result.instant, &result.stopped)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	return result, err
}
