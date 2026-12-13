package bench

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const sq6CommentCreated = "work_item.comment_created"

// A receipt records one committed event. Recipient and rule facts come from
// the operation input and fixture, independently of the database observations.
type sq6ExpectedEffect struct {
	ProjectID, RequestID, Type, ResourceID        string
	MentionRecipient, RuleID, AutomationRecipient string
	RuleRevision                                  int64
}

type sq6RuleKey struct {
	projectID, ruleID string
	revision          int64
}

type sq6RuleProgress struct {
	eventType string
	sequence  int64
}

type sq6Checkpoint struct {
	StartedAt       time.Time
	OutboxPosition  int64
	StreamSequences map[string]int64
	rules           map[sq6RuleKey]sq6RuleProgress
}

type sq6Reconciliation struct {
	ExpectedEffects         int      `json:"expectedEffects"`
	AuditEvents             int      `json:"auditEvents"`
	OutboxEvents            int      `json:"outboxEvents"`
	RelayEvents             int      `json:"relayEvents"`
	RelayPublished          int      `json:"relayPublished"`
	PullEvents              int      `json:"pullEvents"`
	WebhookEvents           int      `json:"webhookEvents"`
	WebhookDelivered        int      `json:"webhookDelivered"`
	MentionNotifications    int      `json:"mentionNotifications"`
	AutomationRuns          int      `json:"automationRuns"`
	AutomationNotifications int      `json:"automationNotifications"`
	MismatchCount           int      `json:"mismatchCount"`
	Reconciled              bool     `json:"reconciled"`
	Notes                   []string `json:"notes,omitempty"`
}

func (r *sq6Reconciliation) mismatch(format string, args ...any) {
	r.MismatchCount++
	if len(r.Notes) < 40 {
		r.Notes = append(r.Notes, fmt.Sprintf(format, args...))
	}
}

func takeSQ6Checkpoint(ctx context.Context, db *sql.DB, tenantID string, projectIDs []string) (sq6Checkpoint, error) {
	var checkpoint sq6Checkpoint
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return checkpoint, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp(), COALESCE(max(position),0) FROM event_outbox`).
		Scan(&checkpoint.StartedAt, &checkpoint.OutboxPosition); err != nil {
		return checkpoint, err
	}
	checkpoint.StreamSequences, err = readSQ6StreamSequences(ctx, tx, tenantID, projectIDs)
	if err != nil {
		return checkpoint, err
	}
	checkpoint.rules, err = readSQ6RuleProgress(ctx, tx, tenantID, projectIDs)
	if err != nil {
		return checkpoint, err
	}
	return checkpoint, tx.Commit()
}

func readSQ6StreamSequences(ctx context.Context, tx *sql.Tx, tenantID string, projectIDs []string) (map[string]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT scope_id,last_sequence FROM event_relay_streams
		WHERE tenant_id=$1 AND scope_kind='project' AND scope_id=ANY($2::text[])`, tenantID, projectIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]int64, len(projectIDs))
	for _, id := range projectIDs {
		result[id] = 0
	}
	for rows.Next() {
		var id string
		var sequence int64
		if err := rows.Scan(&id, &sequence); err != nil {
			return nil, err
		}
		result[id] = sequence
	}
	return result, rows.Err()
}

func readSQ6RuleProgress(ctx context.Context, tx *sql.Tx, tenantID string, projectIDs []string) (map[sq6RuleKey]sq6RuleProgress, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.project_id,r.rule_id,r.revision,r.trigger_event_type,COALESCE(p.last_position,-1)
		FROM automation_rules current_rule
		JOIN automation_rule_revisions r ON (r.tenant_id,r.project_id,r.rule_id,r.revision)=
			(current_rule.tenant_id,current_rule.project_id,current_rule.id,current_rule.current_revision)
		LEFT JOIN automation_rule_progress p ON (p.tenant_id,p.project_id,p.rule_id,p.rule_revision)=
			(r.tenant_id,r.project_id,r.rule_id,r.revision)
		WHERE r.tenant_id=$1 AND r.project_id=ANY($2::text[]) AND current_rule.deleted_at IS NULL AND r.enabled
			AND r.trigger_event_type NOT IN ('work_item.date_reached','work_item.dwell_elapsed',
				'automation.collection_scheduled','automation.recurring_scheduled')`, tenantID, projectIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[sq6RuleKey]sq6RuleProgress)
	for rows.Next() {
		var key sq6RuleKey
		var progress sq6RuleProgress
		if err := rows.Scan(&key.projectID, &key.ruleID, &key.revision, &progress.eventType, &progress.sequence); err != nil {
			return nil, err
		}
		result[key] = progress
	}
	return result, rows.Err()
}

type sq6EffectKey struct {
	projectID, requestID, eventType, resourceID string
}

func (effect sq6ExpectedEffect) key() sq6EffectKey {
	return sq6EffectKey{effect.ProjectID, effect.RequestID, effect.Type, effect.ResourceID}
}

type sq6ObservedEvent struct {
	key                                                              sq6EffectKey
	id, outboxType, relayType, commentID                             string
	position, sequence                                               int64
	hasAudit, hasOutbox, hasRelay, validEnvelope, visible, published bool
}

// The three independent scopes retain orphan rows. The outbox allocation
// watermark and per-project relay sequence cannot stand in for each other.
const sq6EventsSQL = `WITH scope AS (
		SELECT project, sequence FROM unnest($2::text[], $5::bigint[]) AS p(project,sequence)
	), audit AS (
		SELECT a.* FROM audit_events a JOIN scope s ON s.project=a.project_id
		WHERE a.tenant_id=$1 AND a.occurred_at >= $3
	), outbox AS (
		SELECT o.* FROM event_outbox o JOIN scope s ON s.project=o.project_id
		WHERE o.tenant_id=$1 AND (o.position > $4 OR o.occurred_at >= $3)
	), relay AS (
		SELECT q.* FROM event_relay_queue q JOIN scope s ON s.project=q.scope_id
		WHERE (q.tenant_id,q.scope_kind)=($1,'project') AND q.stream_sequence > s.sequence
	)
	SELECT COALESCE(a.project_id,o.project_id,q.scope_id),COALESCE(a.request_id,''),
		COALESCE(a.event_type,''),COALESCE(a.resource_id,''), COALESCE(a.id,o.event_id,q.event_id),
		COALESCE(o.event_type,''),COALESCE(q.event_type,''),COALESCE(a.details->>'commentId',''),
		COALESCE(o.position,0),COALESCE(q.stream_sequence,0),
		a.id IS NOT NULL,o.event_id IS NOT NULL,q.event_id IS NOT NULL,
		COALESCE(o.payload->>'event_id'=o.event_id AND o.payload->>'tenant_id'=o.tenant_id
			AND o.payload->>'project_id'=o.project_id AND o.payload->>'type'=o.event_type
			AND o.payload#>>'{resource,id}'=a.resource_id AND o.payload#>>'{resource,type}'=a.resource_type
			AND o.payload->'schema_version'=to_jsonb(o.schema_version)
			AND o.occurred_at=a.occurred_at AND o.occurred_at=q.occurred_at
			AND o.position=q.outbox_position
			AND o.schema_version=q.schema_version
			AND CASE WHEN o.customer_visible THEN
				o.customer_payload->>'event_id'=o.event_id AND o.customer_payload->>'tenant_id'=o.tenant_id
				AND o.customer_payload->>'project_id'=o.project_id AND o.customer_payload->>'type'=o.event_type
				AND o.customer_payload#>>'{resource,id}'=a.resource_id AND o.customer_payload#>>'{resource,type}'=a.resource_type
			ELSE o.customer_payload IS NULL END,false),
		COALESCE(o.customer_visible,false),COALESCE(q.published_at IS NOT NULL AND q.blocked_at IS NULL,false)
	FROM audit a FULL JOIN outbox o ON (a.project_id,a.id)=(o.project_id,o.event_id)
	FULL JOIN relay q ON (q.scope_id,q.event_id)=(COALESCE(a.project_id,o.project_id),COALESCE(a.id,o.event_id))
	ORDER BY 1,10,5`

func readSQ6Events(ctx context.Context, tx *sql.Tx, tenantID string, projectIDs []string, checkpoint sq6Checkpoint) ([]sq6ObservedEvent, error) {
	sequences := make([]int64, len(projectIDs))
	for i, projectID := range projectIDs {
		sequences[i] = checkpoint.StreamSequences[projectID]
	}
	rows, err := tx.QueryContext(ctx, sq6EventsSQL, tenantID, projectIDs, checkpoint.StartedAt, checkpoint.OutboxPosition, sequences)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (sq6ObservedEvent, error) {
		var event sq6ObservedEvent
		err := row.Scan(&event.key.projectID, &event.key.requestID, &event.key.eventType, &event.key.resourceID,
			&event.id, &event.outboxType, &event.relayType, &event.commentID, &event.position, &event.sequence,
			&event.hasAudit, &event.hasOutbox, &event.hasRelay, &event.validEnvelope, &event.visible, &event.published)
		return event, err
	})
}

type sq6MentionKey struct {
	projectID, eventID, recordID, commentID, recipient string
}

type sq6RunKey struct {
	rule    sq6RuleKey
	eventID string
}

type sq6RunExpectation struct {
	recordID, recipient string
	position            int64
}

type sq6EventLedger struct {
	relay, customer []sq6DeliveryEvent
	mentions        map[sq6MentionKey]bool
	runs            map[sq6RunKey]sq6RunExpectation
	rules           map[sq6RuleKey]sq6RuleProgress
	tails           map[string]int64
}

func (r *sq6Reconciliation) checkEvents(checkpoint sq6Checkpoint, streams map[string]int64, expected []sq6ExpectedEffect, events []sq6ObservedEvent) sq6EventLedger {
	ledger := sq6EventLedger{
		mentions: make(map[sq6MentionKey]bool), runs: make(map[sq6RunKey]sq6RunExpectation),
		rules: make(map[sq6RuleKey]sq6RuleProgress), tails: make(map[string]int64, len(checkpoint.StreamSequences)),
	}
	for project, sequence := range checkpoint.StreamSequences {
		ledger.tails[project] = sequence
	}
	for rule, checkpointProgress := range checkpoint.rules {
		ledger.rules[rule] = checkpointProgress
	}
	type requestKey struct{ projectID, requestID string }
	pending := make(map[sq6EffectKey]int, len(expected))
	listByKey := make(map[sq6EffectKey][]sq6ExpectedEffect, len(expected))
	comments := make(map[requestKey]string)
	for _, effect := range expected {
		key := effect.key()
		listByKey[key] = append(listByKey[key], effect)
		if effect.ProjectID == "" || effect.RequestID == "" || effect.Type == "" || effect.ResourceID == "" {
			r.mismatch("incomplete receipt: %+v", effect)
		}
		if effect.Type == sq6CommentCreated {
			comments[requestKey{effect.ProjectID, effect.RequestID}] = effect.ResourceID
		}
	}
	r.ExpectedEffects = len(expected)
	seenIDs := make(map[string]bool, len(events))
	for _, event := range events {
		if event.hasAudit {
			r.AuditEvents++
		}
		if event.hasOutbox {
			r.OutboxEvents++
		}
		if event.hasRelay {
			r.RelayEvents++
		}
		if event.id == "" || seenIDs[event.id] || !event.hasAudit || !event.hasOutbox || !event.hasRelay {
			r.mismatch("duplicate or unpaired audit/outbox/relay %s/%s: %t/%t/%t",
				event.key.projectID, event.id, event.hasAudit, event.hasOutbox, event.hasRelay)
		}
		seenIDs[event.id] = true
		if event.hasRelay {
			if want := ledger.tails[event.key.projectID] + 1; event.sequence != want {
				r.mismatch("relay sequence %s/%s = %d, want %d", event.key.projectID, event.id, event.sequence, want)
			}
			ledger.tails[event.key.projectID] = event.sequence
			if !event.published {
				r.mismatch("relay event %s/%s was not published", event.key.projectID, event.id)
			}
		}
		matched := listByKey[event.key]
		index := pending[event.key]
		if index >= len(matched) {
			r.mismatch("unexpected event %s/%s (%+v)", event.key.projectID, event.id, event.key)
			continue
		}
		pending[event.key]++
		effect := matched[index]
		customer := eventmodel.Supports(effect.Type)
		if !event.validEnvelope || event.outboxType != effect.Type || event.relayType != effect.Type || event.visible != customer {
			r.mismatch("invalid event envelope or customer visibility for %s/%s (%s)", effect.ProjectID, event.id, effect.Type)
		}
		deliverable := sq6DeliveryEvent{ProjectID: effect.ProjectID, EventID: event.id, Sequence: event.sequence}
		ledger.relay = append(ledger.relay, deliverable)
		if customer {
			ledger.customer = append(ledger.customer, deliverable)
		}
		if effect.MentionRecipient != "" {
			comment := comments[requestKey{effect.ProjectID, effect.RequestID}]
			if comment == "" || event.commentID != comment || effect.Type != eventmodel.RecordCommentMentionedEvent {
				r.mismatch("mention %s/%s has wrong comment %q, want %q", effect.ProjectID, event.id, event.commentID, comment)
			}
			ledger.mentions[sq6MentionKey{effect.ProjectID, event.id, effect.ResourceID, comment, effect.MentionRecipient}] = true
		}
		if effect.RuleID != "" {
			key := sq6RuleKey{effect.ProjectID, effect.RuleID, effect.RuleRevision}
			if rule, found := checkpoint.rules[key]; !found || rule.eventType != effect.Type {
				r.mismatch("expected automation rule %+v was not active for %s at checkpoint", key, effect.Type)
			}
			ledger.runs[sq6RunKey{key, event.id}] = sq6RunExpectation{effect.ResourceID, effect.AutomationRecipient, event.position}
		}
	}
	for _, effect := range expected {
		key := effect.key()
		if pending[key] == 0 {
			r.mismatch("missing event for %+v", key)
			continue
		}
		pending[key]--
	}
	for project, tail := range ledger.tails {
		if streams[project] != tail {
			r.mismatch("relay watermark %s = %d, observed tail %d", project, streams[project], tail)
		}
	}
	lastByType := make(map[[2]string]int64)
	for _, event := range events {
		key := [2]string{event.key.projectID, event.relayType}
		lastByType[key] = max(lastByType[key], event.sequence)
	}
	for key, progress := range ledger.rules {
		progress.sequence = max(progress.sequence, lastByType[[2]string{key.projectID, progress.eventType}])
		ledger.rules[key] = progress
	}
	return ledger
}

func (r *sq6Reconciliation) checkDeliverySet(name string, want, actual []sq6DeliveryEvent, ordered bool) {
	expected := make(map[sq6DeliveryEvent]bool, len(want))
	for _, event := range want {
		expected[event] = true
	}
	tails := make(map[string]int64)
	for _, event := range actual {
		if !expected[event] {
			r.mismatch("%s unexpected or duplicate event %s/%s@%d", name, event.ProjectID, event.EventID, event.Sequence)
		}
		delete(expected, event)
		if ordered && event.Sequence <= tails[event.ProjectID] {
			r.mismatch("%s out-of-order event %s/%s@%d", name, event.ProjectID, event.EventID, event.Sequence)
		}
		tails[event.ProjectID] = event.Sequence
	}
	for _, event := range want {
		if expected[event] {
			r.mismatch("%s missing event %s/%s@%d", name, event.ProjectID, event.EventID, event.Sequence)
		}
	}
}

func (r *sq6Reconciliation) checkDelivery(checkpoint sq6Checkpoint, ledger sq6EventLedger, delivery sq6DeliveryEvidence) {
	r.RelayPublished = len(delivery.RelayPublished)
	r.PullEvents = len(delivery.Pull)
	r.WebhookEvents = len(delivery.Webhook)
	r.WebhookDelivered = len(delivery.WebhookDelivered)
	r.checkDeliverySet("relay receiver", ledger.relay, delivery.Relay, true)
	r.checkDeliverySet("relay published", ledger.relay, delivery.RelayPublished, false)
	r.checkDeliverySet("pull", ledger.customer, delivery.Pull, true)
	r.checkDeliverySet("webhook receiver", ledger.customer, delivery.Webhook, false)
	r.checkDeliverySet("webhook delivered", ledger.customer, delivery.WebhookDelivered, false)
	lastPull := make(map[string]int64)
	for _, event := range ledger.customer {
		lastPull[event.ProjectID] = max(lastPull[event.ProjectID], event.Sequence)
	}
	for project, sequence := range checkpoint.StreamSequences {
		if base, ok := delivery.BaselineSequence[project]; !ok || base != sequence {
			r.mismatch("delivery baseline %s = %d, want %d", project, base, sequence)
		}
		if cutoff, ok := delivery.CutoffSequence[project]; !ok || cutoff != ledger.tails[project] {
			r.mismatch("delivery cutoff %s = %d, want %d", project, cutoff, ledger.tails[project])
		}
		wantPull := max(sequence, lastPull[project])
		if ack, ok := delivery.PullAckSequence[project]; !ok || ack != wantPull {
			r.mismatch("pull acknowledge %s = %d, want %d", project, ack, wantPull)
		}
		if progress, ok := delivery.WebhookProgress[project]; !ok || progress != ledger.tails[project] {
			r.mismatch("webhook dispatch watermark %s = %d, want %d", project, progress, ledger.tails[project])
		}
	}
	if delivery.RelayPending != 0 || delivery.WebhookPending != 0 {
		r.mismatch("delivery backlog relay=%d webhook=%d", delivery.RelayPending, delivery.WebhookPending)
	}
	for _, anomaly := range delivery.Anomalies {
		r.mismatch("delivery evidence: %s", anomaly)
	}
	if delivery.AnomalyCount > int64(len(delivery.Anomalies)) {
		r.mismatch("delivery sampler reported %d further anomalies", delivery.AnomalyCount-int64(len(delivery.Anomalies)))
	}
}

type sq6ObservedMention struct {
	key         sq6MentionKey
	headerValid bool
}

type sq6ObservedRun struct {
	key                  sq6RunKey
	id, recordID, status string
	position             int64
}

type sq6ObservedAutomationNotification struct {
	projectID, runID, recipient string
	headerValid                 bool
}

func (r *sq6Reconciliation) reconcileNotifications(ctx context.Context, tx *sql.Tx, tenantID string, projectIDs []string,
	checkpoint sq6Checkpoint, ledger sq6EventLedger) error {
	rows, err := tx.QueryContext(ctx, `SELECT m.project_id,m.event_id,m.record_id::text,m.comment_id::text,m.recipient_member_id,
		COALESCE(n.kind='comment_mention' AND n.recipient_member_id=m.recipient_member_id,false)
		FROM member_comment_mention_notifications m
		LEFT JOIN member_notifications n ON (n.tenant_id,n.id)=(m.tenant_id,m.notification_id)
		LEFT JOIN audit_events a ON (a.tenant_id,a.project_id,a.id)=(m.tenant_id,m.project_id,m.event_id)
		WHERE m.tenant_id=$1 AND m.project_id=ANY($2::text[]) AND (a.occurred_at >= $3 OR n.created_at >= $3)
		ORDER BY m.project_id,m.event_id,m.recipient_member_id`, tenantID, projectIDs, checkpoint.StartedAt)
	if err != nil {
		return fmt.Errorf("query mention notifications: %w", err)
	}
	mentions, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (sq6ObservedMention, error) {
		var observed sq6ObservedMention
		err := row.Scan(&observed.key.projectID, &observed.key.eventID, &observed.key.recordID, &observed.key.commentID,
			&observed.key.recipient, &observed.headerValid)
		return observed, err
	})
	if err != nil {
		return fmt.Errorf("read mention notifications: %w", err)
	}
	rows, err = tx.QueryContext(ctx, `SELECT project_id,rule_id,rule_revision,COALESCE(trigger_event_id,''),id,
		COALESCE(source_record_id::text,''),status,trigger_position
		FROM automation_runs WHERE tenant_id=$1 AND project_id=ANY($2::text[]) AND processed_at >= $3
		ORDER BY project_id,trigger_position,id`, tenantID, projectIDs, checkpoint.StartedAt)
	if err != nil {
		return fmt.Errorf("query automation runs: %w", err)
	}
	runs, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (sq6ObservedRun, error) {
		var observed sq6ObservedRun
		err := row.Scan(&observed.key.rule.projectID, &observed.key.rule.ruleID, &observed.key.rule.revision,
			&observed.key.eventID, &observed.id, &observed.recordID, &observed.status, &observed.position)
		return observed, err
	})
	if err != nil {
		return fmt.Errorf("read automation runs: %w", err)
	}
	rows, err = tx.QueryContext(ctx, `SELECT m.project_id,m.run_id,m.recipient_member_id,
		COALESCE(n.kind='automation_work_item' AND n.recipient_member_id=m.recipient_member_id
			AND latest.run_id IS NOT NULL,false)
		FROM member_automation_notifications m
		LEFT JOIN member_notifications n ON (n.tenant_id,n.id)=(m.tenant_id,m.notification_id)
		LEFT JOIN member_automation_notifications latest ON (latest.tenant_id,latest.notification_id,latest.run_id)=
			(n.tenant_id,n.id,n.latest_source_id) AND (latest.project_id,latest.recipient_member_id)=(m.project_id,m.recipient_member_id)
		LEFT JOIN automation_runs run ON (run.tenant_id,run.project_id,run.id)=(m.tenant_id,m.project_id,m.run_id)
		WHERE m.tenant_id=$1 AND m.project_id=ANY($2::text[]) AND (run.processed_at >= $3 OR n.created_at >= $3)
		ORDER BY m.project_id,m.run_id,m.recipient_member_id`, tenantID, projectIDs, checkpoint.StartedAt)
	if err != nil {
		return fmt.Errorf("query automation notifications: %w", err)
	}
	automation, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (sq6ObservedAutomationNotification, error) {
		var observed sq6ObservedAutomationNotification
		err := row.Scan(&observed.projectID, &observed.runID, &observed.recipient, &observed.headerValid)
		return observed, err
	})
	if err != nil {
		return fmt.Errorf("read automation notifications: %w", err)
	}
	r.checkNotifications(ledger, mentions, runs, automation)
	return nil
}

func (r *sq6Reconciliation) checkNotifications(ledger sq6EventLedger, mentions []sq6ObservedMention,
	runs []sq6ObservedRun, notifications []sq6ObservedAutomationNotification) {
	r.MentionNotifications = len(mentions)
	for _, observed := range mentions {
		if !ledger.mentions[observed.key] || !observed.headerValid {
			r.mismatch("unexpected or invalid mention notification %+v (header valid: %t)", observed.key, observed.headerValid)
		}
		delete(ledger.mentions, observed.key)
	}
	for key := range ledger.mentions {
		r.mismatch("missing mention notification %+v", key)
	}

	r.AutomationRuns = len(runs)
	type notificationKey struct{ projectID, runID, recipient string }
	expectedNotifications := make(map[notificationKey]bool)
	for _, observed := range runs {
		want, found := ledger.runs[observed.key]
		if !found || observed.status != "succeeded" || observed.recordID != want.recordID || observed.position != want.position {
			r.mismatch("unexpected or invalid automation run %+v (record=%q position=%d status=%q)",
				observed.key, observed.recordID, observed.position, observed.status)
		}
		if found && want.recipient != "" {
			expectedNotifications[notificationKey{observed.key.rule.projectID, observed.id, want.recipient}] = true
		}
		delete(ledger.runs, observed.key)
	}
	for key := range ledger.runs {
		r.mismatch("missing automation run %+v", key)
	}

	r.AutomationNotifications = len(notifications)
	for _, observed := range notifications {
		key := notificationKey{observed.projectID, observed.runID, observed.recipient}
		if !expectedNotifications[key] || !observed.headerValid {
			r.mismatch("unexpected or invalid automation notification %+v (header valid: %t)", key, observed.headerValid)
		}
		delete(expectedNotifications, key)
	}
	for key := range expectedNotifications {
		r.mismatch("missing automation notification %+v", key)
	}
}

func reconcileSQ6(ctx context.Context, db *sql.DB, tenantID string, projectIDs []string, checkpoint sq6Checkpoint,
	expected []sq6ExpectedEffect, delivery sq6DeliveryEvidence) (sq6Reconciliation, error) {
	var report sq6Reconciliation
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	projects := slices.Compact(slices.Sorted(slices.Values(projectIDs)))
	streams, err := readSQ6StreamSequences(ctx, tx, tenantID, projects)
	if err != nil {
		return report, fmt.Errorf("read stream watermarks: %w", err)
	}
	events, err := readSQ6Events(ctx, tx, tenantID, projects, checkpoint)
	if err != nil {
		return report, fmt.Errorf("read audit, outbox and relay: %w", err)
	}
	ledger := report.checkEvents(checkpoint, streams, expected, events)
	report.checkDelivery(checkpoint, ledger, delivery)
	if err := report.reconcileNotifications(ctx, tx, tenantID, projects, checkpoint, ledger); err != nil {
		return report, err
	}
	progress, err := readSQ6RuleProgress(ctx, tx, tenantID, projects)
	if err != nil {
		return report, fmt.Errorf("read automation watermarks: %w", err)
	}
	for key, want := range ledger.rules {
		if observed, found := progress[key]; !found || observed != want || want.sequence < 0 {
			report.mismatch("automation watermark %+v = %+v, want %+v", key, observed, want)
		}
		delete(progress, key)
	}
	for key := range progress {
		report.mismatch("unexpected active automation watermark %+v", key)
	}
	report.Reconciled = report.MismatchCount == 0
	return report, tx.Commit()
}
