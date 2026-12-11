package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/eventkit"
	platformdb "ones.local/backend/internal/platform/db"
)

const (
	automationEventOriginSQL    = automationkit.EventOriginSQL
	automationExcludedScanLimit = 128
	automationProjectProbeLimit = 8
)

var (
	errAutomationProjectBusy       = errors.New("automation event project is being processed")
	errAutomationNeedsProjectWrite = errors.New("automation action needs the exclusive project lock")
)

// The project lock pins the current rule revision. Raw outbox positions
// identify events, and the relay sequence determines their commit order.
const automationQueue = `FROM automation_rules rule
	JOIN automation_rule_revisions r ON (r.tenant_id, r.project_id, r.rule_id, r.revision)
		= (rule.tenant_id, rule.project_id, rule.id, rule.current_revision)
		AND rule.deleted_at IS NULL
		AND r.trigger_event_type NOT IN ('work_item.date_reached', 'work_item.dwell_elapsed', 'automation.collection_scheduled', 'automation.recurring_scheduled')
	JOIN automation_rule_progress progress ON (progress.tenant_id, progress.project_id, progress.rule_id, progress.rule_revision)
		= (r.tenant_id, r.project_id, r.rule_id, r.revision)
	JOIN LATERAL (
		SELECT relay.event_id, relay.stream_sequence, relay.occurred_at
		FROM event_relay_queue relay
		WHERE (relay.tenant_id, relay.scope_kind, relay.scope_id, relay.event_type)
			= (r.tenant_id, 'project', r.project_id, r.trigger_event_type)
		AND relay.stream_sequence > progress.last_position
		ORDER BY relay.stream_sequence LIMIT 1
	) next ON true`

const automationCandidateEligibilitySQL = `o.customer_visible AND ` + automationEventOriginSQL + `
	AND (o.event_type <> 'work_item.created'
		OR COALESCE((r.trigger->>'includeImported')::boolean, false)
		OR COALESCE(audit.details->>'origin', '') <> 'import')`

const automationCandidateEventCompleteSQL = `o.event_id IS NOT NULL AND audit.id IS NOT NULL AND o.event_type = r.trigger_event_type`

const automationProjectCandidateSQL = `SELECT p.tenant_id, p.id, COALESCE(p.current_config_revision, 0) FROM projects p
	JOIN LATERAL (SELECT next.occurred_at ` + automationQueue + `
		WHERE (rule.tenant_id, rule.project_id) = (p.tenant_id, p.id) AND r.enabled
		ORDER BY next.stream_sequence, rule.id LIMIT 1) work ON true
	WHERE p.deleted_at IS NULL AND project_scope_is_active(p.tenant_id, p.id)
	AND NOT EXISTS (SELECT 1 FROM unnest($1::text[], $2::text[]) AS busy(tenant_id, project_id)
		WHERE (busy.tenant_id, busy.project_id) = (p.tenant_id, p.id))
	AND ($3='' OR (p.tenant_id,p.id)=($3,$4))
	ORDER BY work.occurred_at, p.tenant_id, p.id LIMIT 1`

type automationProjectScope struct {
	tenantID  string
	projectID string
}

type automationCandidate struct {
	ruleID         string
	outboxPosition int64
	streamSequence int64
	eventID        string
	eventType      string
	payload        []byte
	eligible       bool
	eventComplete  bool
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

func (trigger automationRunTrigger) notificationNodeOrigin(rule automationRuleRevision, source automationWorkItem) automationkit.NotificationNodeOrigin {
	if rule.Action.Kind != automationSendNotification {
		return automationkit.NotificationNodeOrigin{}
	}
	origin := automationkit.NotificationNodeOrigin{Trigger: rule.Trigger, EventID: trigger.event.ID}
	if isAutomationNodeDeadline(rule.Trigger) || isAutomationNodeDwell(rule.Trigger) {
		if trigger.scheduledFor != nil && source.WorkflowID == rule.Trigger.WorkflowID {
			origin.NodeID, origin.WorkflowID, origin.Attempt = trigger.nodeID, source.WorkflowID, trigger.nodeAttempt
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
	if json.Unmarshal(event.Data["nodeId"], &nodeID) == nil && automationkit.ValidIdentifier(nodeID) &&
		json.Unmarshal(event.Data["workflowId"], &workflowID) == nil && automationkit.ValidIdentifier(workflowID) &&
		json.Unmarshal(event.Data["attempt"], &attempt) == nil && attempt > 0 {
		origin.NodeID, origin.WorkflowID, origin.Attempt = nodeID, workflowID, attempt
	}
	return origin
}

// RunNextAutomation processes one eligible event or advances past a bounded
// prefix of excluded events. Busy projects do not prevent probing other work.
func (s *Service) RunNextAutomation(ctx context.Context) (bool, error) {
	var busyTenants, busyProjects []string
	for i := 0; i < automationProjectProbeLimit; i++ {
		scope, advanced, err := s.runAutomationEventProject(ctx, busyTenants, busyProjects, automationProjectScope{})
		if errors.Is(err, errAutomationNeedsProjectWrite) {
			// A new transaction must acquire the exclusive project lock before
			// competing for the consumer fence, and recalculate the candidate.
			_, advanced, err = s.runAutomationEventProject(ctx, nil, nil, scope)
			if !advanced && err == nil {
				err = errAutomationProjectBusy
			}
		}
		if !errors.Is(err, errAutomationProjectBusy) {
			return advanced, err
		}
		busyTenants, busyProjects = append(busyTenants, scope.tenantID), append(busyProjects, scope.projectID)
	}
	return false, nil
}

func (s *Service) runAutomationEventProject(ctx context.Context, busyTenants, busyProjects []string, exclusive automationProjectScope) (automationProjectScope, bool, error) {
	var scope automationProjectScope
	transaction, err := platformdb.BeginManaged(ctx, s.db, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return scope, false, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	var configRevision int64
	var project *sql.Row
	if exclusive.projectID != "" {
		project = tx.QueryRowContext(ctx, automationProjectCandidateSQL+` FOR UPDATE OF p SKIP LOCKED`,
			busyTenants, busyProjects, exclusive.tenantID, exclusive.projectID)
	} else {
		project = tx.QueryRowContext(ctx, automationProjectCandidateSQL+` FOR SHARE OF p SKIP LOCKED`,
			busyTenants, busyProjects, "", "")
	}
	err = project.Scan(&scope.tenantID, &scope.projectID, &configRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return scope, false, nil
	}
	if err != nil {
		return scope, false, err
	}
	tenantID, projectID := scope.tenantID, scope.projectID
	var claimed bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended(
		jsonb_build_array('automation_event_project', $1::text, $2::text)::text, 0))`, tenantID, projectID).Scan(&claimed); err != nil {
		return scope, false, err
	}
	if !claimed {
		return scope, false, errAutomationProjectBusy
	}
	if active, err := s.collaborators.Worker.LockedProjectScopeActive(ctx, tx, tenantID, projectID); err != nil || !active {
		return scope, false, err
	}
	var candidate automationCandidate
	err = tx.QueryRowContext(ctx, `SELECT rule.id, COALESCE(o.position,0), next.stream_sequence, next.event_id, r.trigger_event_type,
		CASE WHEN event_state.complete AND event_state.allowed THEN (`+eventkit.CustomerOutboxSnapshotSQL+`) END,
		COALESCE(event_state.allowed,false), event_state.complete `+automationQueue+`
		LEFT JOIN event_outbox o ON (o.tenant_id, o.project_id, o.event_id) = (r.tenant_id, r.project_id, next.event_id)
		LEFT JOIN audit_events audit ON audit.id = o.event_id
		CROSS JOIN LATERAL (SELECT (`+automationCandidateEventCompleteSQL+`) AS complete,
			(`+automationCandidateEligibilitySQL+`) AS allowed) event_state
		WHERE rule.tenant_id = $1 AND rule.project_id = $2 AND r.enabled
		ORDER BY next.stream_sequence, rule.id LIMIT 1`, tenantID, projectID).Scan(
		&candidate.ruleID, &candidate.outboxPosition, &candidate.streamSequence, &candidate.eventID, &candidate.eventType,
		&candidate.payload, &candidate.eligible, &candidate.eventComplete)
	if errors.Is(err, sql.ErrNoRows) {
		return scope, false, nil
	}
	if err != nil {
		return scope, false, err
	}
	if !candidate.eventComplete {
		return scope, false, fmt.Errorf("automation relay event %s at stream sequence %d is missing its matching outbox or audit entry",
			candidate.eventID, candidate.streamSequence)
	}
	rule, err := loadAutomationRule(ctx, tx, tenantID, projectID, candidate.ruleID)
	if err != nil {
		return scope, false, err
	}
	cursor := candidate.streamSequence
	switch {
	case !candidate.eligible:
		cursor, err = excludedAutomationPrefix(ctx, tx, rule, cursor)
	case exclusive.projectID == "" && !sharedAutomationEventAction(rule.Action.Kind):
		return scope, false, errAutomationNeedsProjectWrite
	default:
		err = s.processAutomationCandidate(ctx, tx, rule, candidate, configRevision, exclusive.projectID == "")
	}
	if errors.Is(err, automationkit.ErrWorkerNeedsExclusiveProject) && exclusive.projectID == "" {
		return scope, false, errAutomationNeedsProjectWrite
	}
	if err != nil {
		return scope, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE automation_rule_progress SET last_position = GREATEST(last_position,$5)
		WHERE (tenant_id, project_id, rule_id, rule_revision) = ($1, $2, $3, $4)`,
		tenantID, projectID, rule.ID, rule.Revision, cursor); err != nil {
		return scope, false, err
	}
	if err := transaction.Commit(); err != nil {
		return scope, false, err
	}
	return scope, true, nil
}

func sharedAutomationEventAction(kind string) bool {
	return kind == automationSendNotification || kind == automationSendChannelMessage || kind == "set_fields"
}

func excludedAutomationPrefix(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, first int64) (int64, error) {
	var last int64
	err := tx.QueryRowContext(ctx, `WITH candidates AS MATERIALIZED (
		SELECT relay.event_id, relay.stream_sequence FROM event_relay_queue relay
		WHERE (relay.tenant_id, relay.scope_kind, relay.scope_id, relay.event_type) = ($1,'project',$2,$3)
		AND relay.stream_sequence >= $4 ORDER BY relay.stream_sequence LIMIT $5
	), scanned AS (
		SELECT candidate.stream_sequence, bool_or(NOT (`+automationCandidateEventCompleteSQL+`) OR (`+automationCandidateEligibilitySQL+`))
			OVER (ORDER BY candidate.stream_sequence) AS must_stop
		FROM candidates candidate
		JOIN automation_rule_revisions r ON (r.tenant_id,r.project_id,r.rule_id,r.revision)=($1,$2,$6,$7)
		LEFT JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=($1,$2,candidate.event_id)
		LEFT JOIN audit_events audit ON audit.id=o.event_id
	) SELECT COALESCE(max(stream_sequence),$4) FROM scanned WHERE NOT must_stop`,
		rule.TenantID, rule.ProjectID, rule.Trigger.EventType, first, automationExcludedScanLimit, rule.ID, rule.Revision).Scan(&last)
	return last, err
}

func (s *Service) processAutomationCandidate(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, candidate automationCandidate, configRevision int64, sharedProject bool) error {
	if len(candidate.payload) == 0 {
		return nil
	}
	recordEvent, err := eventkit.ProjectScopedSubscriptionEvent(candidate.payload, rule.TenantID, rule.ProjectID, candidate.eventID, candidate.eventType)
	if err != nil {
		return nil
	}
	ctx, actor, err := s.loadAutomationRuleExecution(ctx, tx, rule, true)
	if err != nil {
		if automationDomainCode(err) != "" {
			return nil
		}
		return err
	}
	if execution := automationkit.InstallationExecutionForActor(ctx, actor); execution != nil {
		execution.SharedProject = sharedProject
	}
	source, err := s.collaborators.Worker.LoadSource(ctx, tx, actor, rule, recordEvent.Resource.ID, sharedProject)
	if automationDomainCode(err) == "record_not_found" {
		return nil
	}
	if err != nil || source.TypeID != rule.Trigger.TypeID {
		return err
	}
	// Customer projection also checks the live audience. Rebuild it only after
	// fencing and refreshing the work item, using the emit-time customer facts.
	var payload []byte
	if err := tx.QueryRowContext(ctx, `SELECT (`+eventkit.CustomerOutboxPayloadSQL+`) FROM event_outbox o
		WHERE (o.tenant_id,o.project_id,o.event_id)=($1,$2,$3)`, rule.TenantID, rule.ProjectID, candidate.eventID).
		Scan(&payload); err != nil {
		return err
	}
	event, err := eventkit.ProjectScopedSubscriptionEvent(payload, rule.TenantID, rule.ProjectID, candidate.eventID, candidate.eventType)
	if err != nil || !automationkit.TriggerMatchesEvent(rule.Trigger, event) {
		return nil
	}
	return s.processAutomationRun(ctx, tx, actor, rule, configRevision, source,
		automationRunTrigger{event: event, position: candidate.outboxPosition})
}

func (s *Service) processAutomationRun(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, configRevision int64,
	source automationWorkItem, trigger automationRunTrigger) error {
	_, err := s.processAutomationRunWithStatus(ctx, tx, actor, rule, configRevision, source, trigger)
	return err
}

func (s *Service) processAutomationRunWithStatus(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, configRevision int64,
	source automationWorkItem, trigger automationRunTrigger) (string, error) {
	status, reason := "succeeded", ""
	skipReason, err := s.evaluateAutomationRule(ctx, tx, rule, configRevision, source, trigger.event.Resource.Revision)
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
	return s.executeAutomationRun(ctx, tx, actor, rule, configRevision, source, runID, trigger.notificationNodeOrigin(rule, source))
}

func (s *Service) executeAutomationRun(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, configRevision int64,
	source automationWorkItem, runID string, notificationOrigin automationkit.NotificationNodeOrigin) (string, error) {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT automation_action`); err != nil {
		return "", err
	}
	resultID, _, err := s.applyAutomationRecordAction(ctx, tx, actor, rule, configRevision, source, runID, notificationOrigin, false)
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
		resultID = ""
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT automation_action`); err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `UPDATE automation_runs SET status = $4, reason_code = NULLIF($5,''), result_record_id = $6
		WHERE (tenant_id, project_id, id) = ($1,$2,$3)`, rule.TenantID, rule.ProjectID, runID, status, reason,
		sql.NullString{String: resultID, Valid: resultID != ""})
	return status, err
}

func (s *Service) loadAutomationRuleExecution(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, lock bool) (context.Context, actor, error) {
	return s.collaborators.Worker.LoadExecution(ctx, tx, rule, lock)
}

func (s *Service) automationSourceRecord(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, recordID string) (automationWorkItem, error) {
	return s.collaborators.Worker.LoadSource(ctx, tx, actor, rule, recordID, false)
}

type automationWorkItem = automationkit.WorkerSource

func (s *Service) evaluateAutomationRule(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, configRevision int64,
	source automationWorkItem, eventRecordRevision int64) (skipReason string, err error) {
	if eventRecordRevision > 0 && eventRecordRevision < source.RecoveredRevision {
		return "work_item_recovered_since_event", nil
	}
	if !source.TransitionSourceMatches(rule.Action) {
		return automationTransitionSourceMismatchCode, nil
	}
	current, err := automationTransitionEventCurrent(ctx, tx, rule, source, eventRecordRevision)
	if err != nil {
		return "", err
	}
	if !current {
		return automationTransitionSourceMismatchCode, nil
	}
	if err := s.collaborators.Worker.ValidateExecutionDefinition(ctx, tx, rule.TenantID, rule.ProjectID, configRevision, rule.Trigger, rule.Conditions, rule.Action); err != nil {
		return "", err
	}
	matched, err := matchAutomationConditions(ctx, tx, rule, source.ID, rule.Conditions)
	if err == nil && !matched {
		return "conditions_not_met", nil
	}
	return "", err
}

func automationTransitionEventCurrent(ctx context.Context, tx *sql.Tx, rule automationRuleRevision,
	source automationWorkItem, eventRecordRevision int64,
) (bool, error) {
	if rule.Action.Kind != automationTransitionStatus || eventRecordRevision == 0 || eventRecordRevision == source.Revision {
		return true, nil
	}
	if eventRecordRevision < 1 || eventRecordRevision > source.Revision {
		return false, nil
	}
	// Unrelated record edits may follow the trigger. Re-entering a status or
	// adopting a different pin starts a new occurrence and supersedes old events.
	var current bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(status_entered_revision <= $4, false)
		FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`, rule.TenantID, rule.ProjectID, source.ID, eventRecordRevision).Scan(&current)
	return current, err
}

const automationConditionsPredicateSQL = `NOT EXISTS (SELECT 1 FROM jsonb_array_elements(automation_condition.predicates) condition
	WHERE (item.attributes -> (condition->>'fieldId')) IS DISTINCT FROM (condition->'equals'))`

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
	err = tx.QueryRowContext(ctx, `SELECT `+automationConditionsPredicateSQL+`
		FROM records item CROSS JOIN (SELECT $4::jsonb AS predicates) automation_condition
		WHERE (item.tenant_id, item.project_id, item.id) = ($1,$2,$3)`,
		rule.TenantID, rule.ProjectID, recordID, string(conditions)).Scan(&matched)
	return matched, err
}

func automationDomainCode(err error) string {
	return previewDomainCode(err)
}
