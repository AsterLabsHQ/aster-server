package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"ones.local/backend/internal/authzsql"
)

const automationCollectionChunkSize = 50

const automationCollectionLastDateSQL = `(SELECT max(previous.occurrence_date) FROM automation_collection_batches previous
	WHERE (previous.tenant_id, previous.project_id, previous.rule_id, previous.generation) =
	(r.tenant_id, r.project_id, r.rule_id, r.collection_generation))`

// Include unfinished batches regardless of whether their rule or application
// is still enabled, so the worker can mark them canceled without running them.
var automationCollectionQueueSQL = `
	SELECT work.rule_id, work.batch_id, work.occurrence_date, work.scheduled_for
	FROM (
		SELECT batch.rule_id, batch.id::text AS batch_id, batch.occurrence_date, batch.scheduled_for
		FROM automation_collection_batches batch
		WHERE (batch.tenant_id, batch.project_id) = (p.tenant_id, p.id) AND batch.status = 'running'
		AND batch.scheduled_for <= $1::timestamptz
		UNION ALL
		SELECT r.rule_id, ''::text, slot.local_date, slot.scheduled_for
		` + automationScheduledQueueRulesSQL + `
		JOIN LATERAL automation_collection_occurrence(r.trigger->'collection', r.collection_active_since,
			$1::timestamptz, ` + automationCollectionLastDateSQL + `, false) slot ON true
		WHERE (h.tenant_id, h.project_id) = (p.tenant_id, p.id)
		AND r.enabled AND r.trigger_event_type = 'automation.collection_scheduled'
		AND NOT EXISTS (SELECT 1 FROM automation_collection_batches open_batch
			WHERE (open_batch.tenant_id, open_batch.project_id, open_batch.rule_id) = (r.tenant_id, r.project_id, r.rule_id)
			AND open_batch.status = 'running')
	) work
	ORDER BY work.scheduled_for, work.rule_id, work.batch_id LIMIT 1`

type automationCollectionCandidate struct {
	ruleID, batchID string
	occurrenceDate  time.Time
	scheduledFor    time.Time
}

type automationCollectionBatchState struct {
	generation       int64
	ruleRevision     int64
	enrollmentCutoff int64
	cursor           int64
}

// RunNextAutomationCollection opens a due batch or advances one bounded page.
// The project lock covers selection, permission checks, receipts and progress.
func (s *Store) RunNextAutomationCollection(ctx context.Context, now time.Time) (bool, error) {
	ctx = s.withNotificationChannelWriter(ctx)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now = now.UTC()
	tenantID, projectID, err := lockScheduledAutomationProject(ctx, tx, automationCollectionQueueSQL, now)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var candidate automationCollectionCandidate
	var configRevision int64
	err = tx.QueryRowContext(ctx, `SELECT due.rule_id, due.batch_id, due.occurrence_date, due.scheduled_for,
		COALESCE(p.current_config_revision,0) FROM projects p
		JOIN LATERAL (`+automationCollectionQueueSQL+`) due ON true
		WHERE (p.tenant_id, p.id) = ($3,$4)`, now, automationExecutorScopes, tenantID, projectID).
		Scan(&candidate.ruleID, &candidate.batchID, &candidate.occurrenceDate, &candidate.scheduledFor, &configRevision)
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
	var advanced bool
	if candidate.batchID == "" {
		advanced, err = openAutomationCollection(ctx, tx, rule, configRevision, candidate)
	} else {
		advanced, err = advanceAutomationCollection(ctx, tx, rule, configRevision, candidate)
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return advanced, nil
}

func openAutomationCollection(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, configRevision int64,
	candidate automationCollectionCandidate) (bool, error) {
	if _, err := readAutomationRuleGrant(ctx, tx, rule, true); err != nil {
		if automationDomainCode(err) == "automation_authority_unavailable" {
			return false, nil
		}
		return false, err
	}
	var cutoff int64
	status := "running"
	definitionErr := validateAutomationExecutionDefinition(ctx, tx, rule.TenantID, rule.ProjectID, configRevision,
		rule.Trigger, rule.Conditions, rule.Action)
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
	id, err := newSystemID()
	if err != nil {
		return false, err
	}
	var inserted int
	err = tx.QueryRowContext(ctx, `INSERT INTO automation_collection_batches
		(tenant_id, project_id, id, rule_id, generation, rule_revision, occurrence_date, scheduled_for, enrollment_cutoff, status, started_at, finished_at)
		VALUES ($1,$2,$3::uuid,$4,$5,$6,$7,$8,$9,$10,statement_timestamp(),
			CASE WHEN $10 = 'canceled' THEN statement_timestamp() END)
		ON CONFLICT (tenant_id, project_id, rule_id, generation, occurrence_date) DO NOTHING RETURNING 1`,
		rule.TenantID, rule.ProjectID, id, rule.ID, rule.CollectionGeneration.Int64, rule.Revision,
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

func advanceAutomationCollection(ctx context.Context, tx *sql.Tx, current automationRuleRevision, configRevision int64,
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
	ctx, actor, err := loadAutomationRuleExecution(ctx, tx, pinned, true)
	if err != nil {
		if automationDomainCode(err) == "automation_authority_unavailable" {
			return cancelAutomationCollection(ctx, tx, current, candidate.batchID)
		}
		return false, err
	}
	// Validate current field policy before reading attributes for matching.
	if err := validateAutomationExecutionDefinition(ctx, tx, pinned.TenantID, pinned.ProjectID, configRevision,
		pinned.Trigger, pinned.Conditions, pinned.Action); err != nil {
		if automationDomainCode(err) != "" {
			return cancelAutomationCollection(ctx, tx, current, candidate.batchID)
		}
		return false, err
	}
	return processAutomationCollectionPage(ctx, tx, actor, pinned, configRevision, candidate, batch)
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
func automationCollectionRecords(ctx context.Context, tx *sql.Tx, rule automationRuleRevision,
	after, cutoff int64, limit int, occurrenceDate time.Time) ([]automationCollectionScannedRecord, error) {
	conditions, err := json.Marshal(rule.Conditions)
	if err != nil {
		return nil, err
	}
	filters, err := json.Marshal(rule.Trigger.Collection.Filters)
	if err != nil {
		return nil, err
	}
	return queryRows(ctx, tx, scanAutomationCollectionRecord, `WITH page AS MATERIALIZED (
		SELECT tenant_id,project_id,id,type_id,attributes,created_by_member_id,collection_position,archived_at,deleted_at,
			status,config_revision,flow_key,flow_config_revision,planned_start_date,planned_due_date FROM records
		WHERE (tenant_id,project_id,type_id) = ($1,$2,$3)
		AND collection_position > $4 AND collection_position <= $5 ORDER BY collection_position LIMIT $6
	) SELECT item.collection_position, CASE WHEN matched.visible THEN item.id::text ELSE '' END FROM page item
	CROSS JOIN LATERAL (SELECT `+authzsql.PublicRowVisible(authzsql.Table("item"), authzsql.Active)+`
		AND `+automationConditionsMatchSQL("item", "$7::jsonb")+`
		AND `+automationCollectionFiltersMatchSQL("$8::jsonb", "$9::date", "$10::text")+` AS visible) matched
	ORDER BY item.collection_position`, rule.TenantID, rule.ProjectID, rule.Trigger.TypeID, after, cutoff, limit,
		string(conditions), string(filters), occurrenceDate.Format(time.DateOnly), rule.Trigger.Collection.TimeZone)
}

func processAutomationCollectionPage(ctx context.Context, tx *sql.Tx, actor Principal, rule automationRuleRevision, configRevision int64,
	candidate automationCollectionCandidate, batch automationCollectionBatchState) (bool, error) {
	rows, err := automationCollectionRecords(ctx, tx, rule, batch.cursor, batch.enrollmentCutoff, automationCollectionChunkSize, candidate.occurrenceDate)
	if err != nil {
		return false, err
	}
	counts := map[string]int{"succeeded": 0, "failed": 0, "skipped": 0}
	for _, row := range rows {
		batch.cursor = row.position
		if row.recordID == "" {
			continue
		}
		source, err := automationSourceRecord(ctx, tx, actor, rule, row.recordID)
		if automationDomainCode(err) == "record_not_found" {
			continue
		}
		if err != nil {
			return false, err
		}
		if source.ArchivedAt != nil || source.TypeID != rule.Trigger.TypeID {
			continue
		}
		status, err := processAutomationRunWithStatus(ctx, tx, actor, rule, configRevision, source, automationRunTrigger{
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
