package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"ones.local/backend/internal/eventkit"
)

// Automations ignore both direct and system-derived effects of automation runs.
// An independently triggered system action can still start an automation.
const automationEventOriginSQL = `audit.actor_automation_run_id IS NULL
	AND audit.caused_by_automation_run_id IS NULL AND audit.actor_cross_space_sync_job_id IS NULL`

// Use the project lock before selecting the current rule revision and processing its next event.
// A project command and its outbox position commit together under the same lock.
const automationQueue = `FROM automation_rules rule
	JOIN automation_rule_revisions r ON (r.tenant_id, r.project_id, r.rule_id, r.revision)
		= (rule.tenant_id, rule.project_id, rule.id, rule.current_revision)
		AND rule.deleted_at IS NULL
		AND r.trigger_event_type NOT IN ('work_item.date_reached', 'work_item.dwell_elapsed', 'automation.collection_scheduled', 'automation.recurring_scheduled')
	JOIN automation_rule_progress progress ON (progress.tenant_id, progress.project_id, progress.rule_id, progress.rule_revision)
		= (r.tenant_id, r.project_id, r.rule_id, r.revision)
	JOIN LATERAL (
		SELECT event.position FROM event_outbox event JOIN audit_events audit ON audit.id = event.event_id
		WHERE (event.tenant_id, event.project_id, event.event_type) = (r.tenant_id, r.project_id, r.trigger_event_type)
		AND event.position > progress.last_position AND event.customer_visible
		AND ` + automationEventOriginSQL + `
		AND (r.trigger_event_type <> 'work_item.created'
			OR COALESCE((r.trigger->>'includeImported')::boolean, false)
			OR COALESCE(audit.details->>'origin', '') <> 'import')
		ORDER BY event.position LIMIT 1
	) next ON true`

type automationCandidate struct {
	ruleID    string
	position  int64
	eventID   string
	eventType string
	payload   []byte
}

type automationRunTrigger struct {
	// Event node provenance comes from this scoped projection. The node fields
	// below belong to scheduled occurrences and are stored only for those runs.
	event             eventkit.SubscriptionEvent
	position          int64
	scheduledFor      *time.Time
	nodeID            string
	nodeAttempt       int
	statusID          string
	enteredAt         *time.Time
	occurrenceDate    string
	datePhase         string
	collectionBatchID string
}

func (trigger automationRunTrigger) notificationNodeOrigin(rule automationRuleRevision, source Record) automationNotificationNodeOrigin {
	if rule.Action.Kind != automationSendNotification {
		return automationNotificationNodeOrigin{}
	}
	origin := automationNotificationNodeOrigin{trigger: rule.Trigger, eventID: trigger.event.ID}
	if isAutomationNodeDeadline(rule.Trigger) || isAutomationNodeDwell(rule.Trigger) {
		if trigger.scheduledFor != nil && source.WorkflowID == rule.Trigger.WorkflowID {
			origin.nodeID, origin.workflowID, origin.attempt = trigger.nodeID, source.WorkflowID, trigger.nodeAttempt
		}
		return origin
	}
	event := trigger.event
	if (rule.Trigger.EventType != "work_item.node_completed" && rule.Trigger.EventType != "work_item.node_activated") ||
		event.Type != rule.Trigger.EventType ||
		event.Resource.Type != "work_item" || event.Resource.ID != source.ID {
		return origin
	}
	var nodeID, workflowID string
	var attempt int
	if json.Unmarshal(event.Data["nodeId"], &nodeID) == nil && configIdentifier.MatchString(nodeID) &&
		json.Unmarshal(event.Data["workflowId"], &workflowID) == nil && configIdentifier.MatchString(workflowID) &&
		json.Unmarshal(event.Data["attempt"], &attempt) == nil && attempt > 0 {
		origin.nodeID, origin.workflowID, origin.attempt = nodeID, workflowID, attempt
	}
	return origin
}

// RunNextAutomation processes one candidate and reports whether the cursor advanced.
func (s *Store) RunNextAutomation(ctx context.Context) (bool, error) {
	ctx = s.withNotificationChannelWriter(ctx)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var tenantID, projectID string
	var configRevision int64
	err = tx.QueryRowContext(ctx, `SELECT p.tenant_id, p.id, COALESCE(p.current_config_revision, 0) FROM projects p
		JOIN LATERAL (SELECT next.position `+automationQueue+`
			WHERE (rule.tenant_id, rule.project_id) = (p.tenant_id, p.id) AND r.enabled
			ORDER BY next.position, rule.id LIMIT 1) work ON true
		WHERE p.deleted_at IS NULL AND project_scope_is_active(p.tenant_id, p.id)
		ORDER BY work.position, p.tenant_id, p.id LIMIT 1 FOR UPDATE OF p SKIP LOCKED`).Scan(&tenantID, &projectID, &configRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if active, err := lockedProjectScopeActive(ctx, tx, tenantID, projectID); err != nil || !active {
		return false, err
	}
	var candidate automationCandidate
	err = tx.QueryRowContext(ctx, `SELECT rule.id, o.position, o.event_id, o.event_type, (`+eventkit.CustomerOutboxPayloadSQL+`) `+automationQueue+`
		JOIN event_outbox o ON o.position = next.position
		WHERE rule.tenant_id = $1 AND rule.project_id = $2 AND r.enabled
		ORDER BY next.position, rule.id LIMIT 1`, tenantID, projectID).Scan(
		&candidate.ruleID, &candidate.position, &candidate.eventID, &candidate.eventType, &candidate.payload)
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
	if err := processAutomationCandidate(ctx, tx, rule, candidate, configRevision); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE automation_rule_progress SET last_position = $5
		WHERE (tenant_id, project_id, rule_id, rule_revision) = ($1, $2, $3, $4)`,
		tenantID, projectID, rule.ID, rule.Revision, candidate.position); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func processAutomationCandidate(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, candidate automationCandidate, configRevision int64) error {
	if len(candidate.payload) == 0 {
		return nil
	}
	event, err := eventkit.ProjectScopedSubscriptionEvent(candidate.payload, rule.TenantID, rule.ProjectID, candidate.eventID, candidate.eventType)
	if err != nil || !automationTriggerMatches(rule.Trigger, event) {
		return nil
	}
	ctx, actor, err := loadAutomationRuleExecution(ctx, tx, rule, true)
	if err != nil {
		if automationDomainCode(err) != "" {
			return nil
		}
		return err
	}
	source, err := automationSourceRecord(ctx, tx, actor, rule, event.Resource.ID)
	if automationDomainCode(err) == "record_not_found" {
		return nil
	}
	if err != nil || source.TypeID != rule.Trigger.TypeID {
		return err
	}
	return processAutomationRun(ctx, tx, actor, rule, configRevision, source,
		automationRunTrigger{event: event, position: candidate.position})
}

func processAutomationRun(ctx context.Context, tx *sql.Tx, actor Principal, rule automationRuleRevision, configRevision int64,
	source Record, trigger automationRunTrigger) error {
	_, err := processAutomationRunWithStatus(ctx, tx, actor, rule, configRevision, source, trigger)
	return err
}

func processAutomationRunWithStatus(ctx context.Context, tx *sql.Tx, actor Principal, rule automationRuleRevision, configRevision int64,
	source Record, trigger automationRunTrigger) (string, error) {
	status, reason := "succeeded", ""
	skipReason, err := evaluateAutomationRule(ctx, tx, rule, configRevision, source, trigger.event.Resource.Revision)
	if err != nil {
		reason = automationDomainCode(err)
		if reason == "" {
			return "", err
		}
		status = "failed"
	} else if skipReason != "" {
		status, reason = "skipped", skipReason
	}
	runID := uuid.NewString()
	var inserted string
	err = tx.QueryRowContext(ctx, `INSERT INTO automation_runs (tenant_id, project_id, id, rule_id, rule_revision,
		trigger_event_id, trigger_position, status, reason_code, source_record_id, scheduled_for, source_node_id, source_node_attempt,
		source_status_id, source_entered_at, occurrence_date, date_phase, collection_batch_id)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),COALESCE(NULLIF($7::bigint,0), nextval(pg_get_serial_sequence('event_outbox','position'))),
			$8,NULLIF($9,''),$10,$11,NULLIF($12,''),NULLIF($13::integer,0),NULLIF($14,''),$15,
			NULLIF($16,'')::date,NULLIF($17,''),NULLIF($18,'')::uuid) ON CONFLICT DO NOTHING RETURNING id`,
		rule.TenantID, rule.ProjectID, runID, rule.ID, rule.Revision, trigger.event.ID, trigger.position,
		status, reason, source.ID, trigger.scheduledFor, trigger.nodeID, trigger.nodeAttempt, trigger.statusID, trigger.enteredAt,
		trigger.occurrenceDate, trigger.datePhase, trigger.collectionBatchID).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		if trigger.occurrenceDate != "" {
			return "", errors.New("recurring deadline occurrence receipt was not inserted")
		}
		if trigger.collectionBatchID != "" {
			return "", errors.New("collection occurrence receipt was not inserted")
		}
		return "", nil
	}
	if err != nil || status != "succeeded" {
		return status, err
	}
	return executeAutomationRun(ctx, tx, actor, rule, configRevision, source, runID, trigger.notificationNodeOrigin(rule, source))
}

func executeAutomationRun(ctx context.Context, tx *sql.Tx, actor Principal, rule automationRuleRevision, configRevision int64,
	source Record, runID string, notificationOrigin automationNotificationNodeOrigin) (string, error) {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT automation_action`); err != nil {
		return "", err
	}
	result, err := applyAutomationRecordAction(ctx, tx, actor, rule, configRevision, source, runID, notificationOrigin, false, nil)
	status, reason := "succeeded", ""
	if err != nil {
		reason = automationDomainCode(err)
		if reason == "" {
			return "", err
		}
		if _, rollbackErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT automation_action`); rollbackErr != nil {
			return "", rollbackErr
		}
		status = "failed"
		if automationActionSkipped(reason) {
			status = "skipped"
		}
		result = Record{}
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT automation_action`); err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `UPDATE automation_runs SET status = $4, reason_code = NULLIF($5,''), result_record_id = $6
		WHERE (tenant_id, project_id, id) = ($1,$2,$3)`, rule.TenantID, rule.ProjectID, runID, status, reason,
		sql.NullString{String: result.ID, Valid: result.ID != ""})
	return status, err
}

func automationTriggerMatches(trigger AutomationTrigger, event eventkit.SubscriptionEvent) bool {
	if event.Type != trigger.EventType {
		return false
	}
	if trigger.EventType == "work_item.created" && !trigger.IncludeImported {
		var origin string
		if json.Unmarshal(event.Data["origin"], &origin) == nil && origin == "import" {
			return false
		}
	}
	for _, selector := range []struct{ key, value string }{
		{"status", trigger.StatusID}, {"nodeId", trigger.NodeID}, {"workflowId", trigger.WorkflowID},
	} {
		if selector.value != "" {
			var actual string
			if json.Unmarshal(event.Data[selector.key], &actual) != nil || actual != selector.value {
				return false
			}
		}
	}
	if trigger.FieldID == "" {
		return true
	}
	var changed []string
	return json.Unmarshal(event.Data["fieldIds"], &changed) == nil && slices.Contains(changed, trigger.FieldID)
}

func automationSourceRecord(ctx context.Context, tx *sql.Tx, actor Principal, rule automationRuleRevision, recordID string) (Record, error) {
	if !ValidWorkItemID(recordID) {
		return Record{}, invisibleRecord()
	}
	access, err := loadRecordAccess(ctx, tx, actor, rule.ProjectID)
	if err != nil {
		return Record{}, err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return Record{}, err
	}
	return findRecord(ctx, tx, actor.TenantID, rule.ProjectID, recordID)
}

func evaluateAutomationRule(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, configRevision int64,
	source Record, eventRecordRevision int64) (skipReason string, err error) {
	if eventRecordRevision > 0 && eventRecordRevision < source.recoveredRevision {
		return "work_item_recovered_since_event", nil
	}
	if !automationTransitionSourceMatches(rule.Action, source) {
		return automationTransitionSourceMismatchCode, nil
	}
	current, err := automationTransitionEventCurrent(ctx, tx, rule, source, eventRecordRevision)
	if err != nil {
		return "", err
	}
	if !current {
		return automationTransitionSourceMismatchCode, nil
	}
	if err := validateAutomationExecutionDefinition(ctx, tx, rule.TenantID, rule.ProjectID, configRevision, rule.Trigger, rule.Conditions, rule.Action); err != nil {
		return "", err
	}
	matched, err := matchAutomationConditions(ctx, tx, rule, source.ID, rule.Conditions)
	if err == nil && !matched {
		return "conditions_not_met", nil
	}
	return "", err
}

func matchAutomationConditions(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, recordID string, predicates []AutomationCondition) (bool, error) {
	if len(predicates) == 0 {
		return true, nil
	}
	conditions, err := json.Marshal(predicates)
	if err != nil {
		return false, err
	}
	var matched bool
	// PostgreSQL JSON equality preserves Boolean/string distinctions and exact numeric equality.
	err = tx.QueryRowContext(ctx, `SELECT `+automationConditionsMatchSQL("r", "$4::jsonb")+`
		FROM records r WHERE (r.tenant_id, r.project_id, r.id) = ($1,$2,$3)`,
		rule.TenantID, rule.ProjectID, recordID, string(conditions)).Scan(&matched)
	return matched, err
}

func automationConditionsMatchSQL(record, conditions string) string {
	return `NOT EXISTS (SELECT 1 FROM jsonb_array_elements(` + conditions + `) condition
		WHERE (` + record + `.attributes -> (condition->>'fieldId')) IS DISTINCT FROM (condition->'equals'))`
}

func automationDomainCode(err error) string {
	var domain *Error
	if errors.As(err, &domain) && domain.Status >= 400 && domain.Status < 500 {
		return domain.Code
	}
	return ""
}
