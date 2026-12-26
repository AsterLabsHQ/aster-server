package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

const automationCollectionChunkSize = 50

// Include unfinished batches regardless of whether their rule or application
// is still enabled, so the worker can mark them canceled without running them.
const automationCollectionCandidatesSQL = `
	SELECT work.rule_id, work.batch_id, work.occurrence_date, work.scheduled_for, job.id AS job_id
	FROM (
		SELECT batch.rule_id, batch.id::text AS batch_id, batch.occurrence_date, batch.scheduled_for,
			jsonb_build_array('page',batch.id,batch.rule_revision,batch.cursor_position)::text AS occurrence_key
		FROM automation_collection_batches batch
		WHERE (batch.tenant_id, batch.project_id) = (p.tenant_id, p.id) AND batch.status = 'running'
		AND batch.scheduled_for <= $1::timestamptz
		UNION ALL
		SELECT r.rule_id, ''::text, slot.local_date, slot.scheduled_for,
			jsonb_build_array('open',r.rule_id,r.revision,r.collection_generation,to_char(slot.local_date,'YYYY-MM-DD'))::text
		` + automationScheduledQueueRulesSQL + `
		JOIN LATERAL automation_collection_occurrence(r.trigger->'collection', r.collection_active_since,
			$1::timestamptz, ` + automationCollectionLastDateSQL + `, false) slot ON true
		WHERE (h.tenant_id, h.project_id) = (p.tenant_id, p.id)
		AND r.enabled AND r.trigger_event_type = 'automation.collection_scheduled'
		AND NOT EXISTS (SELECT 1 FROM automation_collection_batches open_batch
			WHERE (open_batch.tenant_id, open_batch.project_id, open_batch.rule_id) = (r.tenant_id, r.project_id, r.rule_id)
			AND open_batch.status = 'running')
	) work
	CROSS JOIN LATERAL (SELECT '` + automationCollectionJobs + `' AS queue_kind, work.occurrence_key AS id) job`

const automationCollectionQueueSQL = automationCollectionCandidatesSQL + `
	WHERE ` + scheduledAutomationJobSelectedSQL + `
	ORDER BY work.scheduled_for, work.rule_id, work.batch_id LIMIT 1`

type automationCollectionCandidate struct {
	ruleID, batchID string
	occurrenceDate  time.Time
	scheduledFor    time.Time
}

func (candidate automationCollectionCandidate) ruleIdentifier() string { return candidate.ruleID }

type automationCollectionBatchState struct {
	generation       int64
	ruleRevision     int64
	enrollmentCutoff int64
	cursor           int64
}

// RunNextAutomationCollection opens a due batch or advances one bounded page.
// The project lock covers selection, permission checks, receipts and progress.
func (s *Service) RunNextAutomationCollection(ctx context.Context, now time.Time) (bool, error) {
	now = now.UTC()
	key, err := scanAutomationJob(ctx, s.db.QueryRowContext(ctx,
		selectScheduledAutomationJobStart+automationCollectionQueueSQL+selectScheduledAutomationJobEnd, now, automationExecutorScopes, ""), automationCollectionJobs)
	return runScheduledCandidate(s, ctx, key, err, now, loadAutomationCollectionCandidate,
		func(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, configRevision int64, candidate automationCollectionCandidate) (bool, error) {
			if candidate.batchID == "" {
				return s.openAutomationCollection(ctx, tx, rule, configRevision, candidate)
			}
			return s.advanceAutomationCollection(ctx, tx, rule, configRevision, candidate)
		},
		func(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, candidate automationCollectionCandidate) error {
			if candidate.batchID == "" {
				_, err := recordAutomationCollectionBatch(ctx, tx, rule, candidate, 0, "canceled")
				return err
			}
			_, err := cancelAutomationCollection(ctx, tx, rule, candidate.batchID)
			return err
		})
}

func loadAutomationCollectionCandidate(ctx context.Context, tx *sql.Tx, key jobs.Key, now time.Time) (automationCollectionCandidate, error) {
	var candidate automationCollectionCandidate
	err := tx.QueryRowContext(ctx, `SELECT due.rule_id, due.batch_id, due.occurrence_date, due.scheduled_for FROM projects p
		JOIN LATERAL (`+automationCollectionQueueSQL+`) due ON true
		WHERE (p.tenant_id, p.id) = ($4,$5)`, now, automationExecutorScopes, key.ID, key.TenantID, key.ScopeID).
		Scan(&candidate.ruleID, &candidate.batchID, &candidate.occurrenceDate, &candidate.scheduledFor)
	return candidate, err
}

func (s *Service) openAutomationCollection(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, configRevision int64,
	candidate automationCollectionCandidate) (bool, error) {
	if err := s.collaborators.LockExistingRuleGrant(ctx, tx, rule); err != nil {
		if automationDomainCode(err) == "automation_authority_unavailable" {
			return false, nil
		}
		return false, err
	}
	var cutoff int64
	status := "running"
	definitionErr := s.collaborators.Worker.ValidateExecutionDefinition(ctx, tx, rule.TenantID, rule.ProjectID, configRevision,
		rule.Trigger, rule.EffectiveConditionMatch(), rule.Conditions, rule.EffectiveActions())
	if definitionErr != nil {
		if automationDomainCode(definitionErr) == "" {
			return false, definitionErr
		}
		status = "canceled"
	} else {
		var err error
		cutoff, err = automationCollectionCutoff(ctx, tx, rule)
		if err != nil {
			return false, err
		}
	}
	return recordAutomationCollectionBatch(ctx, tx, rule, candidate, cutoff, status)
}

func recordAutomationCollectionBatch(ctx context.Context, tx *sql.Tx, rule automationRuleRevision,
	candidate automationCollectionCandidate, cutoff int64, status string) (bool, error) {
	batchID, err := id.NewString()
	if err != nil {
		return false, err
	}
	var inserted int
	err = tx.QueryRowContext(ctx, `INSERT INTO automation_collection_batches
		(tenant_id, project_id, id, rule_id, generation, rule_revision, occurrence_date, scheduled_for, enrollment_cutoff, status, started_at, finished_at)
		VALUES ($1,$2,$3::uuid,$4,$5,$6,$7,$8,$9,$10,statement_timestamp(),
			CASE WHEN $10 = 'canceled' THEN statement_timestamp() END)
		ON CONFLICT (tenant_id, project_id, rule_id, generation, occurrence_date) DO NOTHING RETURNING 1`,
		rule.TenantID, rule.ProjectID, batchID, rule.ID, rule.CollectionGeneration.Int64, rule.Revision,
		candidate.occurrenceDate, candidate.scheduledFor, cutoff, status).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func automationCollectionCutoff(ctx context.Context, tx *sql.Tx, rule automationRuleRevision) (int64, error) {
	var cutoff int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(collection_position),0) FROM records
		WHERE (tenant_id,project_id,type_id) = ($1,$2,$3)`, rule.TenantID, rule.ProjectID, rule.Trigger.TypeID).Scan(&cutoff)
	return cutoff, err
}

func (s *Service) advanceAutomationCollection(ctx context.Context, tx *sql.Tx, current automationRuleRevision, configRevision int64,
	candidate automationCollectionCandidate) (bool, error) {
	var batch automationCollectionBatchState
	err := tx.QueryRowContext(ctx, `SELECT generation,rule_revision,enrollment_cutoff,cursor_position FROM automation_collection_batches
		WHERE (tenant_id,project_id,id) = ($1,$2,$3::uuid) AND status = 'running'`, current.TenantID, current.ProjectID, candidate.batchID).
		Scan(&batch.generation, &batch.ruleRevision, &batch.enrollmentCutoff, &batch.cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !current.Enabled || current.CollectionGeneration.Int64 != batch.generation {
		return cancelAutomationCollection(ctx, tx, current, candidate.batchID)
	}
	pinned := current
	if current.Revision != batch.ruleRevision {
		pinned, err = scanAutomationRule(tx.QueryRowContext(ctx, `SELECT `+automationRuleColumns+` FROM automation_rule_revisions r
			WHERE (r.tenant_id,r.project_id,r.rule_id,r.revision) = ($1,$2,$3,$4)`,
			current.TenantID, current.ProjectID, current.ID, batch.ruleRevision))
		if err != nil {
			return false, err
		}
	}
	// A pause and resume could both happen between worker passes. The changed
	// activation floor distinguishes that case from a continuously enabled edit.
	if !current.CollectionActiveSince.Time.Equal(pinned.CollectionActiveSince.Time) ||
		current.InstallationID != pinned.InstallationID || current.AuthorizationID != pinned.AuthorizationID {
		return cancelAutomationCollection(ctx, tx, current, candidate.batchID)
	}
	ctx, actor, err := s.loadAutomationRuleExecution(ctx, tx, pinned, true)
	if err != nil {
		if automationDomainCode(err) == "automation_authority_unavailable" {
			return cancelAutomationCollection(ctx, tx, current, candidate.batchID)
		}
		return false, err
	}
	if pinned.AssignmentGeneration > 0 {
		execution := automationtx.InstallationExecutionForActor(ctx, actor)
		if execution == nil || execution.AssignmentGeneration != pinned.AssignmentGeneration {
			return cancelAutomationCollection(ctx, tx, current, candidate.batchID)
		}
	}
	// Validate current field policy before reading attributes for matching.
	if err := s.collaborators.Worker.ValidateExecutionDefinition(ctx, tx, pinned.TenantID, pinned.ProjectID, configRevision,
		pinned.Trigger, pinned.EffectiveConditionMatch(), pinned.Conditions, pinned.EffectiveActions()); err != nil {
		if automationDomainCode(err) != "" {
			return cancelAutomationCollection(ctx, tx, current, candidate.batchID)
		}
		return false, err
	}
	return s.processAutomationCollectionPage(ctx, tx, actor, pinned, configRevision, candidate, batch)
}

func cancelAutomationCollection(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, id string) (bool, error) {
	_, err := tx.ExecContext(ctx, `UPDATE automation_collection_batches SET status = 'canceled', finished_at = clock_timestamp()
		WHERE (tenant_id,project_id,id) = ($1,$2,$3::uuid) AND status = 'running'`, rule.TenantID, rule.ProjectID, id)
	return err == nil, err
}

type automationCollectionScannedRecord struct {
	position int64
	recordID string
}

func scanAutomationCollectionRecord(row scanner) (automationCollectionScannedRecord, error) {
	var result automationCollectionScannedRecord
	err := row.Scan(&result.position, &result.recordID)
	return result, err
}

// Limit the raw page before evaluating public conditions or audience rules.
// Positions for filtered rows advance the private cursor and never leave it.
func (s *Service) automationCollectionRecords(ctx context.Context, tx *sql.Tx, rule automationRuleRevision,
	after, cutoff int64, limit int, occurrenceDate time.Time) ([]automationCollectionScannedRecord, error) {
	expandedConditions, err := s.expandAutomationConditionOptions(ctx, tx, rule, rule.Conditions)
	if err != nil {
		return nil, err
	}
	conditions, err := json.Marshal(expandedConditions)
	if err != nil {
		return nil, err
	}
	filters, err := json.Marshal(rule.Trigger.Collection.Filters)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `WITH page AS MATERIALIZED (
		SELECT tenant_id,project_id,id,type_id,attributes,created_by_member_id,collection_position,archived_at,deleted_at,terminated_at,frozen_at,
			status,config_revision,flow_key,flow_config_revision,planned_start_date,planned_due_date FROM records
		WHERE (tenant_id,project_id,type_id) = ($1,$2,$3)
		AND collection_position > $4 AND collection_position <= $5 ORDER BY collection_position LIMIT $6
	) SELECT item.collection_position, CASE WHEN matched.visible THEN item.id::text ELSE '' END FROM page item
	CROSS JOIN (SELECT $7::jsonb AS predicates, $11::text AS match_mode) automation_condition
	CROSS JOIN (SELECT $8::jsonb AS filters, $9::date AS anchor_date, $10::text AS time_zone) collection_input
	CROSS JOIN LATERAL (SELECT item.terminated_at IS NULL AND item.frozen_at IS NULL AND `+authzsql.PublicRowVisible(authzsql.Table("item"), authzsql.Active)+`
		AND `+automationConditionsPredicateSQL+`
		AND `+automationCollectionFilterPredicateSQL+` AS visible) matched
	ORDER BY item.collection_position`, rule.TenantID, rule.ProjectID, rule.Trigger.TypeID, after, cutoff, limit,
		string(conditions), string(filters), occurrenceDate.Format(time.DateOnly), rule.Trigger.Collection.TimeZone,
		rule.EffectiveConditionMatch())
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanAutomationCollectionRecord)
}

func (s *Service) processAutomationCollectionPage(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, configRevision int64,
	candidate automationCollectionCandidate, batch automationCollectionBatchState) (bool, error) {
	rows, err := s.automationCollectionRecords(ctx, tx, rule, batch.cursor, batch.enrollmentCutoff, automationCollectionChunkSize, candidate.occurrenceDate)
	if err != nil {
		return false, err
	}
	counts := map[string]int{"succeeded": 0, "failed": 0, "skipped": 0}
	for _, row := range rows {
		batch.cursor = row.position
		if row.recordID == "" {
			continue
		}
		source, err := s.automationSourceRecord(ctx, tx, actor, rule, row.recordID)
		if automationDomainCode(err) == "record_not_found" {
			continue
		}
		if err != nil {
			return false, err
		}
		if source.ArchivedAt != nil || source.TerminatedAt != nil || source.FrozenAt != nil || source.TypeID != rule.Trigger.TypeID {
			continue
		}
		status, err := s.processAutomationRunWithStatus(ctx, tx, actor, rule, configRevision, source, automationRunTrigger{
			scheduledFor: &candidate.scheduledFor, collectionBatchID: candidate.batchID,
		})
		if err != nil {
			return false, err
		}
		counts[status]++
	}
	finished := len(rows) < automationCollectionChunkSize || batch.cursor >= batch.enrollmentCutoff
	_, err = tx.ExecContext(ctx, `UPDATE automation_collection_batches SET cursor_position = $4,
		matched_count = matched_count + $5 + $6 + $7, succeeded_count = succeeded_count + $5,
		failed_count = failed_count + $6, skipped_count = skipped_count + $7,
		status = CASE WHEN $8::boolean THEN 'completed' ELSE 'running' END,
		finished_at = CASE WHEN $8::boolean THEN clock_timestamp() END
		WHERE (tenant_id,project_id,id) = ($1,$2,$3::uuid) AND status = 'running'`,
		rule.TenantID, rule.ProjectID, candidate.batchID, batch.cursor, counts["succeeded"], counts["failed"], counts["skipped"], finished)
	return err == nil, err
}
