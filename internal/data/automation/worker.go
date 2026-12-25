package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

const (
	automationEventOriginSQL    = automationtx.EventOriginSQL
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
	) next ON true
	CROSS JOIN LATERAL (SELECT '` + automationEventJobs + `' AS queue_kind,
		jsonb_build_object('ruleId',rule.id,'revision',r.revision,'sequence',next.stream_sequence)::text AS id) job`

const automationCandidateEligibilitySQL = `o.customer_visible AND ` + automationEventOriginSQL + `
	AND (o.event_type <> 'work_item.created'
		OR COALESCE((r.trigger->>'includeImported')::boolean, false)
		OR COALESCE(audit.details->>'origin', '') <> 'import')`

const automationCandidateEventCompleteSQL = `o.event_id IS NOT NULL AND audit.id IS NOT NULL AND o.event_type = r.trigger_event_type`

const automationProjectCandidateSQL = `SELECT p.tenant_id, p.id, work.job_id FROM projects p
	JOIN LATERAL (SELECT next.occurred_at, job.id AS job_id ` + automationQueue + `
		WHERE (rule.tenant_id, rule.project_id) = (p.tenant_id, p.id) AND r.enabled AND ` + automationJobAvailableSQL + `
		ORDER BY next.stream_sequence, rule.id LIMIT 1) work ON true
	WHERE p.deleted_at IS NULL AND project_scope_is_active(p.tenant_id, p.id)
	AND NOT EXISTS (SELECT 1 FROM background_job_leases active
		WHERE (active.queue_kind,active.tenant_id,active.scope_id)=('` + automationEventJobs + `',p.tenant_id,p.id)
		AND active.leased_until > statement_timestamp())
	AND NOT EXISTS (SELECT 1 FROM unnest($1::text[], $2::text[]) AS busy(tenant_id, project_id)
		WHERE (busy.tenant_id, busy.project_id) = (p.tenant_id, p.id))
	ORDER BY work.occurred_at, p.tenant_id, p.id LIMIT 1 FOR SHARE OF p SKIP LOCKED`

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
	event             eventmodel.SubscriptionEvent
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

func (trigger automationRunTrigger) notificationNodeOriginFor(rule automationRuleRevision, action automationmodel.AutomationAction, source automationWorkItem) automationmodel.NotificationNodeOrigin {
	if action.Kind != automationSendNotification {
		return automationmodel.NotificationNodeOrigin{}
	}
	origin := automationmodel.NotificationNodeOrigin{Trigger: rule.Trigger, EventID: trigger.event.ID}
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
	if json.Unmarshal(event.Data["nodeId"], &nodeID) == nil && automationmodel.ValidIdentifier(nodeID) &&
		json.Unmarshal(event.Data["workflowId"], &workflowID) == nil && automationmodel.ValidIdentifier(workflowID) &&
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
		key, err := scanAutomationJob(ctx, s.db.QueryRowContext(ctx, automationProjectCandidateSQL, busyTenants, busyProjects), automationEventJobs)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		advanced, err := s.runAutomationLease(ctx, key, func(ctx context.Context, lease *jobs.Lease) (bool, error) {
			advanced, err := s.runAutomationEventProject(ctx, key, lease, false)
			if errors.Is(err, errAutomationNeedsProjectWrite) {
				// Lock the project exclusively in a new transaction before
				// competing for the consumer fence; retain this occurrence lease.
				return s.runAutomationEventProject(ctx, key, lease, true)
			}
			return advanced, err
		}, deadLetterAutomationEvent)
		if !errors.Is(err, errAutomationProjectBusy) {
			return advanced, err
		}
		busyTenants, busyProjects = append(busyTenants, key.TenantID), append(busyProjects, key.ScopeID)
	}
	return false, nil
}

func (s *Service) runAutomationEventProject(ctx context.Context, key jobs.Key, lease *jobs.Lease, exclusive bool) (bool, error) {
	transaction, err := platformdb.BeginManaged(ctx, s.db, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer transaction.Rollback()
	tx := transaction.Tx
	var configRevision int64
	var project *sql.Row
	const projectSQL = `SELECT COALESCE(p.current_config_revision,0) FROM projects p
		WHERE (p.tenant_id,p.id)=($1,$2) AND p.deleted_at IS NULL`
	tenantID, projectID := key.TenantID, key.ScopeID
	if exclusive {
		project = tx.QueryRowContext(ctx, projectSQL+` FOR UPDATE OF p SKIP LOCKED`, tenantID, projectID)
	} else {
		project = tx.QueryRowContext(ctx, projectSQL+` FOR SHARE OF p SKIP LOCKED`, tenantID, projectID)
	}
	err = project.Scan(&configRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errAutomationProjectBusy
	}
	if err != nil {
		return false, err
	}
	var claimed bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended(
		jsonb_build_array('automation_event_project', $1::text, $2::text)::text, 0))`, tenantID, projectID).Scan(&claimed); err != nil {
		return false, err
	}
	if !claimed {
		return false, errAutomationProjectBusy
	}
	if active, err := s.collaborators.Worker.LockedProjectScopeActive(ctx, tx, tenantID, projectID); err != nil || !active {
		return false, err
	}
	var candidate automationCandidate
	err = tx.QueryRowContext(ctx, `SELECT rule.id, COALESCE(o.position,0), next.stream_sequence, next.event_id, r.trigger_event_type,
		CASE WHEN event_state.complete AND event_state.allowed THEN (`+outbox.CustomerOutboxSnapshotSQL+`) END,
		COALESCE(event_state.allowed,false), event_state.complete `+automationQueue+`
		LEFT JOIN event_outbox o ON (o.tenant_id, o.project_id, o.event_id) = (r.tenant_id, r.project_id, next.event_id)
		LEFT JOIN audit_events audit ON audit.id = o.event_id
		CROSS JOIN LATERAL (SELECT (`+automationCandidateEventCompleteSQL+`) AS complete,
			(`+automationCandidateEligibilitySQL+`) AS allowed) event_state
		WHERE rule.tenant_id = $1 AND rule.project_id = $2 AND job.id = $3 AND r.enabled
		LIMIT 1`, tenantID, projectID, key.ID).Scan(
		&candidate.ruleID, &candidate.outboxPosition, &candidate.streamSequence, &candidate.eventID, &candidate.eventType,
		&candidate.payload, &candidate.eligible, &candidate.eventComplete)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !candidate.eventComplete {
		return false, fmt.Errorf("automation relay event %s at stream sequence %d is missing its matching outbox or audit entry",
			candidate.eventID, candidate.streamSequence)
	}
	rule, err := loadAutomationRule(ctx, tx, tenantID, projectID, candidate.ruleID)
	if err != nil {
		return false, err
	}
	cursor := candidate.streamSequence
	switch {
	case !candidate.eligible:
		cursor, err = excludedAutomationPrefix(ctx, tx, rule, cursor)
	case !exclusive && !sharedAutomationEventActions(rule.EffectiveActions()):
		return false, errAutomationNeedsProjectWrite
	default:
		err = s.processAutomationCandidate(ctx, tx, rule, candidate, configRevision, !exclusive)
	}
	if errors.Is(err, automationmodel.ErrWorkerNeedsExclusiveProject) && !exclusive {
		return false, errAutomationNeedsProjectWrite
	}
	if err != nil {
		return false, err
	}
	if err := advanceAutomationEventCursor(ctx, tx, key, rule.ID, rule.Revision, cursor); err != nil {
		return false, err
	}
	if err := s.workerJobs.Complete(ctx, tx, lease); err != nil {
		return false, err
	}
	return true, transaction.Commit()
}

func deadLetterAutomationEvent(ctx context.Context, tx *sql.Tx, key jobs.Key) error {
	var occurrence struct {
		RuleID   string `json:"ruleId"`
		Revision int64  `json:"revision"`
		Sequence int64  `json:"sequence"`
	}
	if err := json.Unmarshal([]byte(key.ID), &occurrence); err != nil {
		return err
	}
	return advanceAutomationEventCursor(ctx, tx, key, occurrence.RuleID, occurrence.Revision, occurrence.Sequence)
}

func advanceAutomationEventCursor(ctx context.Context, tx *sql.Tx, key jobs.Key, ruleID string, revision, cursor int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE automation_rule_progress SET last_position = GREATEST(last_position,$5)
		WHERE (tenant_id,project_id,rule_id,rule_revision)=($1,$2,$3,$4)`,
		key.TenantID, key.ScopeID, ruleID, revision, cursor)
	return err
}

func sharedAutomationEventActions(actions []automationmodel.AutomationAction) bool {
	if len(actions) == 0 {
		return false
	}
	for _, action := range actions {
		if !sharedAutomationEventAction(action.Kind) {
			return false
		}
	}
	return true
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
	recordEvent, err := eventmodel.ProjectScopedSubscriptionEvent(candidate.payload, rule.TenantID, rule.ProjectID, candidate.eventID, candidate.eventType)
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
	if execution := automationtx.InstallationExecutionForActor(ctx, actor); execution != nil {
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
	if err := tx.QueryRowContext(ctx, `SELECT (`+outbox.CustomerOutboxPayloadSQL+`) FROM event_outbox o
		WHERE (o.tenant_id,o.project_id,o.event_id)=($1,$2,$3)`, rule.TenantID, rule.ProjectID, candidate.eventID).
		Scan(&payload); err != nil {
		return err
	}
	event, err := eventmodel.ProjectScopedSubscriptionEvent(payload, rule.TenantID, rule.ProjectID, candidate.eventID, candidate.eventType)
	if err != nil || !automationmodel.TriggerMatchesEvent(rule.Trigger, event) {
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
	return s.executeAutomationRun(ctx, tx, actor, rule, configRevision, source, runID, trigger)
}

func (s *Service) executeAutomationRun(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, configRevision int64,
	source automationWorkItem, runID string, trigger automationRunTrigger) (string, error) {
	actions := rule.EffectiveActions()
	if _, err := tx.ExecContext(ctx, `SAVEPOINT automation_action`); err != nil {
		return "", err
	}
	steps := make([]automationmodel.AutomationRunStep, len(actions))
	for i, action := range actions {
		steps[i] = automationmodel.AutomationRunStep{Kind: action.Kind, Status: "skipped"}
	}
	currentSource := source
	execution := automationtx.InstallationExecutionForActor(ctx, actor)
	sharedProject := execution != nil && execution.SharedProject
	status, reason := "succeeded", ""
	var firstCreatedID, firstResultID, firstSkippedReason string
	anyApplied := false
	failRun := func(stepIndex int, code string) error {
		// Roll back every earlier step so no partial mutations or deliveries persist.
		if _, rollbackErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT automation_action`); rollbackErr != nil {
			return rollbackErr
		}
		for j := range steps {
			steps[j].Status = "skipped"
			steps[j].ReasonCode = ""
			steps[j].ResultRecordID = ""
		}
		steps[stepIndex].Status = "failed"
		steps[stepIndex].ReasonCode = code
		status, reason = "failed", code
		firstCreatedID, firstResultID = "", ""
		anyApplied = false
		return nil
	}
	for i, action := range actions {
		if _, err := tx.ExecContext(ctx, `SAVEPOINT automation_step`); err != nil {
			return "", err
		}
		origin := trigger.notificationNodeOriginFor(rule, action, currentSource)
		stepResultID, _, err := s.applyAutomationStepAction(ctx, tx, actor, rule, configRevision, currentSource, runID, i, origin, nil, false)
		if err != nil {
			code := automationDomainCode(err)
			if code == "" {
				return "", err
			}
			if automationActionSkipped(code) {
				if _, rollbackErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT automation_step`); rollbackErr != nil {
					return "", rollbackErr
				}
				if _, releaseErr := tx.ExecContext(ctx, `RELEASE SAVEPOINT automation_step`); releaseErr != nil {
					return "", releaseErr
				}
				steps[i].Status = "skipped"
				steps[i].ReasonCode = code
				if firstSkippedReason == "" {
					firstSkippedReason = code
				}
				continue
			}
			if rollbackErr := failRun(i, code); rollbackErr != nil {
				return "", rollbackErr
			}
			break
		}
		if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT automation_step`); err != nil {
			return "", err
		}
		steps[i].Status = "succeeded"
		steps[i].ResultRecordID = stepResultID
		anyApplied = true
		if stepResultID != "" {
			if action.Kind == "create_record" && firstCreatedID == "" {
				firstCreatedID = stepResultID
			}
			if firstResultID == "" {
				firstResultID = stepResultID
			}
		}
		if (automationActionMutatesSource(action.Kind) || action.Kind == "create_record") && i+1 < len(actions) {
			// Reload under the same lock mode so later steps see the new revision and visibility.
			reloaded, err := s.collaborators.Worker.LoadSource(ctx, tx, actor, rule, currentSource.ID, sharedProject)
			if err != nil {
				code := automationDomainCode(err)
				if code == "" {
					return "", err
				}
				if rollbackErr := failRun(i, code); rollbackErr != nil {
					return "", rollbackErr
				}
				break
			}
			currentSource = reloaded
		}
	}
	if status == "succeeded" && !anyApplied {
		status, reason = "skipped", firstSkippedReason
	}
	if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT automation_action`); err != nil {
		return "", err
	}
	resultID := firstCreatedID
	if resultID == "" {
		resultID = firstResultID
	}
	stepsJSON, err := json.Marshal(steps)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `UPDATE automation_runs SET status = $4, reason_code = NULLIF($5,''), result_record_id = $6, steps = $7::jsonb
		WHERE (tenant_id, project_id, id) = ($1,$2,$3)`, rule.TenantID, rule.ProjectID, runID, status, reason,
		sql.NullString{String: resultID, Valid: resultID != ""}, string(stepsJSON))
	return status, err
}

func (s *Service) loadAutomationRuleExecution(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, lock bool) (context.Context, actor, error) {
	return s.collaborators.Worker.LoadExecution(ctx, tx, rule, lock)
}

func (s *Service) automationSourceRecord(ctx context.Context, tx *sql.Tx, actor actor, rule automationRuleRevision, recordID string) (automationWorkItem, error) {
	return s.collaborators.Worker.LoadSource(ctx, tx, actor, rule, recordID, false)
}

type automationWorkItem = automationmodel.WorkerSource

func (s *Service) evaluateAutomationRule(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, configRevision int64,
	source automationWorkItem, eventRecordRevision int64) (skipReason string, err error) {
	if eventRecordRevision > 0 && eventRecordRevision < source.RecoveredRevision {
		return "work_item_recovered_since_event", nil
	}
	actions := rule.EffectiveActions()
	// Earlier non-transition steps cannot change status, so the first transition step must match the current source.
	for _, action := range actions {
		if action.Kind != automationTransitionStatus {
			continue
		}
		if !source.TransitionSourceMatches(action) {
			return automationTransitionSourceMismatchCode, nil
		}
		current, err := automationTransitionEventCurrent(ctx, tx, rule, action, source, eventRecordRevision)
		if err != nil {
			return "", err
		}
		if !current {
			return automationTransitionSourceMismatchCode, nil
		}
		break
	}
	if err := s.collaborators.Worker.ValidateExecutionDefinition(ctx, tx, rule.TenantID, rule.ProjectID, configRevision,
		rule.Trigger, rule.EffectiveConditionMatch(), rule.Conditions, actions); err != nil {
		return "", err
	}
	matched, err := matchAutomationConditions(ctx, tx, rule, source.ID, rule.Conditions, rule.EffectiveConditionMatch())
	if err == nil && !matched {
		return "conditions_not_met", nil
	}
	return "", err
}

func automationTransitionEventCurrent(ctx context.Context, tx *sql.Tx, rule automationRuleRevision,
	action automationmodel.AutomationAction, source automationWorkItem, eventRecordRevision int64,
) (bool, error) {
	if action.Kind != automationTransitionStatus || eventRecordRevision == 0 || eventRecordRevision == source.Revision {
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

const automationConditionSingleMatchSQL = `(SELECT CASE
	WHEN condition->>'property' = 'assignee' THEN
		CASE COALESCE(NULLIF(condition->>'operator', ''), 'eq')
		WHEN 'is_empty' THEN NOT EXISTS (SELECT 1 FROM record_assignees assignee
			WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (item.tenant_id, item.project_id, item.id))
		WHEN 'is_set' THEN EXISTS (SELECT 1 FROM record_assignees assignee
			WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (item.tenant_id, item.project_id, item.id))
		WHEN 'any_of' THEN jsonb_typeof(operand.val) = 'array' AND EXISTS (SELECT 1 FROM record_assignees assignee
			WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (item.tenant_id, item.project_id, item.id)
			AND operand.val ? assignee.member_id)
		WHEN 'none_of' THEN jsonb_typeof(operand.val) = 'array' AND NOT EXISTS (SELECT 1 FROM record_assignees assignee
			WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (item.tenant_id, item.project_id, item.id)
			AND operand.val ? assignee.member_id)
		ELSE false END
	ELSE CASE COALESCE(NULLIF(condition->>'operator', ''), 'eq')
		WHEN 'is_empty' THEN
			stored.val IS NULL OR stored.val = 'null'::jsonb OR stored.val = '""'::jsonb OR stored.val = '[]'::jsonb
		WHEN 'is_set' THEN
			stored.val IS NOT NULL AND stored.val <> 'null'::jsonb AND stored.val <> '""'::jsonb AND stored.val <> '[]'::jsonb
		WHEN 'eq' THEN
			operand.val IS NOT NULL AND stored.val = operand.val
		WHEN 'ne' THEN
			stored.val IS NOT NULL AND stored.val <> 'null'::jsonb AND stored.val <> '""'::jsonb AND stored.val <> '[]'::jsonb
			AND CASE
				WHEN jsonb_typeof(stored.val) = 'string' AND jsonb_typeof(operand.val) = 'array' THEN
					NOT (operand.val ? (stored.val#>>'{}'))
				ELSE jsonb_typeof(stored.val) = jsonb_typeof(operand.val) AND stored.val <> operand.val
			END
		WHEN 'any_of' THEN
			CASE WHEN jsonb_typeof(operand.val) <> 'array' THEN false
			WHEN jsonb_typeof(stored.val) = 'array' THEN
				EXISTS (SELECT 1 FROM jsonb_array_elements_text(operand.val) AS want(v) WHERE stored.val ? want.v)
			WHEN jsonb_typeof(stored.val) = 'string' THEN
				operand.val ? (stored.val#>>'{}')
			ELSE false END
		WHEN 'none_of' THEN
			jsonb_typeof(operand.val) = 'array' AND NOT COALESCE(CASE
			WHEN jsonb_typeof(stored.val) = 'array' THEN
				EXISTS (SELECT 1 FROM jsonb_array_elements_text(operand.val) AS want(v) WHERE stored.val ? want.v)
			WHEN jsonb_typeof(stored.val) = 'string' THEN
				operand.val ? (stored.val#>>'{}')
			ELSE false END, false)
		WHEN 'gt' THEN
			CASE WHEN jsonb_typeof(stored.val) = 'number' AND jsonb_typeof(operand.val) = 'number' THEN
				stored.val > operand.val
			WHEN jsonb_typeof(stored.val) = 'string' AND jsonb_typeof(operand.val) = 'string'
				AND (stored.val#>>'{}') COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
				AND (operand.val#>>'{}') COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
				AND pg_input_is_valid(stored.val#>>'{}', 'pg_catalog.date')
				AND pg_input_is_valid(operand.val#>>'{}', 'pg_catalog.date') THEN
				(stored.val#>>'{}')::date > (operand.val#>>'{}')::date
			ELSE false END
		WHEN 'lt' THEN
			CASE WHEN jsonb_typeof(stored.val) = 'number' AND jsonb_typeof(operand.val) = 'number' THEN
				stored.val < operand.val
			WHEN jsonb_typeof(stored.val) = 'string' AND jsonb_typeof(operand.val) = 'string'
				AND (stored.val#>>'{}') COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
				AND (operand.val#>>'{}') COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
				AND pg_input_is_valid(stored.val#>>'{}', 'pg_catalog.date')
				AND pg_input_is_valid(operand.val#>>'{}', 'pg_catalog.date') THEN
				(stored.val#>>'{}')::date < (operand.val#>>'{}')::date
			ELSE false END
		WHEN 'contains' THEN
			jsonb_typeof(stored.val) = 'string' AND jsonb_typeof(operand.val) = 'string'
			AND strpos(lower(stored.val#>>'{}'), lower(operand.val#>>'{}')) > 0
		ELSE false END
	END
	FROM (SELECT CASE COALESCE(condition->>'property', '')
		WHEN '' THEN item.attributes -> (condition->>'fieldId')
		WHEN 'status' THEN to_jsonb(item.status)
		WHEN 'type' THEN to_jsonb(item.type_id)
		WHEN 'due_date' THEN CASE WHEN item.planned_due_date IS NOT NULL THEN to_jsonb(to_char(item.planned_due_date, 'YYYY-MM-DD')) END
		END AS val) stored
	CROSS JOIN (SELECT COALESCE(condition->'value', condition->'equals') AS val) operand)`

const automationConditionsPredicateSQL = `(CASE WHEN jsonb_typeof(automation_condition.predicates) = 'array'
	THEN jsonb_array_length(automation_condition.predicates) ELSE 0 END = 0 OR
	CASE COALESCE(NULLIF(automation_condition.match_mode, ''), 'all')
	WHEN 'any' THEN EXISTS (SELECT 1 FROM jsonb_array_elements(COALESCE(NULLIF(automation_condition.predicates, 'null'::jsonb), '[]'::jsonb)) condition
		WHERE COALESCE(` + automationConditionSingleMatchSQL + `, false))
	ELSE NOT EXISTS (SELECT 1 FROM jsonb_array_elements(COALESCE(NULLIF(automation_condition.predicates, 'null'::jsonb), '[]'::jsonb)) condition
		WHERE NOT COALESCE(` + automationConditionSingleMatchSQL + `, false))
	END)`

func expandAutomationConditionOptions(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string,
	predicates []AutomationCondition,
) ([]AutomationCondition, error) {
	if len(predicates) == 0 || typeID == "" {
		return predicates, nil
	}
	var fieldIDs []string
	for _, cond := range predicates {
		if cond.Property != "" || cond.FieldID == "" {
			continue
		}
		switch cond.EffectiveOperator() {
		case automationmodel.ConditionOperatorEquals, automationmodel.ConditionOperatorNotEquals,
			automationmodel.ConditionOperatorAnyOf, automationmodel.ConditionOperatorNoneOf:
			if !slices.Contains(fieldIDs, cond.FieldID) {
				fieldIDs = append(fieldIDs, cond.FieldID)
			}
		}
	}
	if len(fieldIDs) == 0 {
		return predicates, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT f.id, f.kind, o.id, COALESCE(o.parent_id, '')
		FROM field_defs f
		JOIN field_options o
		  ON (o.tenant_id, o.project_id, o.type_id, o.field_id) = (f.tenant_id, f.project_id, f.type_id, f.id)
		WHERE (f.tenant_id, f.project_id, f.type_id) = ($1, $2, $3)
		  AND f.id = ANY($4::text[])
		  AND f.kind IN ('select', 'multi_select')
		ORDER BY f.id, o.position, o.id`, tenantID, projectID, typeID, fieldIDs)
	if err != nil {
		return nil, err
	}
	type optionRow struct {
		fieldID, fieldKind, optionID, parentID string
	}
	loaded, err := platformdb.ScanRows(rows, func(row scanner) (optionRow, error) {
		var item optionRow
		err := row.Scan(&item.fieldID, &item.fieldKind, &item.optionID, &item.parentID)
		return item, err
	})
	if err != nil {
		return nil, err
	}
	type fieldOptionsTree struct {
		kind     string
		children map[string][]string
	}
	trees := make(map[string]*fieldOptionsTree)
	hasAnyParent := false
	for _, row := range loaded {
		tree := trees[row.fieldID]
		if tree == nil {
			tree = &fieldOptionsTree{kind: row.fieldKind, children: make(map[string][]string)}
			trees[row.fieldID] = tree
		}
		if row.parentID != "" {
			hasAnyParent = true
			tree.children[row.parentID] = append(tree.children[row.parentID], row.optionID)
		}
	}
	if !hasAnyParent {
		return predicates, nil
	}
	expand := func(children map[string][]string, selected []string) ([]string, bool) {
		seen := make(map[string]bool, len(selected))
		out := make([]string, 0, len(selected))
		var walk func(id string, depth int)
		walk = func(id string, depth int) {
			if seen[id] || depth > 6 {
				return
			}
			seen[id] = true
			out = append(out, id)
			for _, childID := range children[id] {
				walk(childID, depth+1)
			}
		}
		for _, id := range selected {
			walk(id, 1)
		}
		return out, len(out) > len(selected)
	}
	cloned := slices.Clone(predicates)
	for i := range cloned {
		cond := &cloned[i]
		if cond.Property != "" {
			continue
		}
		tree := trees[cond.FieldID]
		if tree == nil || len(tree.children) == 0 {
			continue
		}
		op := cond.EffectiveOperator()
		operand := cond.EffectiveOperand()
		switch op {
		case automationmodel.ConditionOperatorAnyOf, automationmodel.ConditionOperatorNoneOf:
			var ids []string
			if json.Unmarshal(operand, &ids) == nil {
				if expanded, added := expand(tree.children, ids); added {
					raw, err := json.Marshal(expanded)
					if err != nil {
						return nil, err
					}
					cond.Value, cond.Equals = raw, nil
				}
			}
		case automationmodel.ConditionOperatorEquals, automationmodel.ConditionOperatorNotEquals:
			if tree.kind != "select" {
				continue
			}
			var id string
			if json.Unmarshal(operand, &id) == nil {
				if expanded, added := expand(tree.children, []string{id}); added {
					raw, err := json.Marshal(expanded)
					if err != nil {
						return nil, err
					}
					cond.Value, cond.Equals = raw, nil
					if op == automationmodel.ConditionOperatorEquals {
						cond.Operator = automationmodel.ConditionOperatorAnyOf
					} else {
						cond.Operator = automationmodel.ConditionOperatorNotEquals
					}
				}
			}
		}
	}
	return cloned, nil
}

func matchAutomationConditions(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, recordID string, predicates []AutomationCondition, matchMode string) (bool, error) {
	if len(predicates) == 0 {
		return true, nil
	}
	if matchMode == "" {
		matchMode = automationmodel.ConditionMatchAll
	}
	expanded, err := expandAutomationConditionOptions(ctx, tx, rule.TenantID, rule.ProjectID, rule.Trigger.TypeID, predicates)
	if err != nil {
		return false, err
	}
	conditions, err := json.Marshal(expanded)
	if err != nil {
		return false, err
	}
	var matched bool
	// PostgreSQL JSON equality preserves Boolean/string distinctions and exact numeric equality, while ISO dates compare as date.
	err = tx.QueryRowContext(ctx, `SELECT `+automationConditionsPredicateSQL+`
		FROM records item CROSS JOIN (SELECT $4::jsonb AS predicates, $5::text AS match_mode) automation_condition
		WHERE (item.tenant_id, item.project_id, item.id) = ($1,$2,$3)`,
		rule.TenantID, rule.ProjectID, recordID, string(conditions), matchMode).Scan(&matched)
	return matched, err
}

func automationDomainCode(err error) string {
	return previewDomainCode(err)
}
