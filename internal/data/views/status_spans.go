package views

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

const (
	statusSpanQueue       = "work_item_status_spans"
	statusSpanRecordBatch = 100
	statusSpanEventBatch  = 200
)

var statusSpanEventTypes = []string{
	"work_item.created",
	"work_item.status_changed",
	"work_item.workflow_migrated",
	"work_item.type_changed",
	"work_item.terminated",
	"work_item.resumed",
}

type statusSpanRow struct {
	Seq             int        `json:"seq"`
	TypeID          string     `json:"type_id"`
	StatusID        string     `json:"status_id"`
	StatusCategory  string     `json:"status_category"`
	EnteredAt       time.Time  `json:"entered_at"`
	ExitedAt        *time.Time `json:"exited_at"`
	EnteredRevision int64      `json:"entered_revision"`
	Synthetic       bool       `json:"synthetic"`
}

type statusSpanEventData struct {
	TypeID             string `json:"typeId"`
	PreviousTypeID     string `json:"previousTypeId"`
	WorkflowID         string `json:"workflowId"`
	PreviousWorkflowID string `json:"previousWorkflowId"`
	Status             string `json:"status"`
	StatusCategory     string `json:"statusCategory"`
	PreviousStatus     string `json:"previousStatus"`
	ProjectRevision    int64  `json:"projectRevision"`
}

type statusSpanRecordMeta struct {
	tenantID              string
	projectID             string
	id                    string
	typeID                string
	status                string
	createdAt             time.Time
	statusEnteredAt       sql.NullTime
	statusEnteredRevision sql.NullInt64
	terminatedAt          sql.NullTime
	configRevision        int64
	flowKey               string
	flowConfigRevision    int64
}

type statusSpanMigration struct {
	recordRevision       int64
	sourceConfigRevision int64
	sourceWorkflowID     string
	targetConfigRevision int64
	targetWorkflowID     string
}

type statusSpanAuditEvent struct {
	eventType        string
	resourceRevision sql.NullInt64
	occurredAt       time.Time
	details          []byte
}

func validStatusSpanCategory(category string) bool {
	return category == "todo" || category == "in_progress" || category == "done"
}

// RunNextStatusSpans brings the status spans of one project up to date. A new
// project starts with all its work items, later runs follow its events.
func (s *Service) RunNextStatusSpans(ctx context.Context) (bool, error) {
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT p.tenant_id, p.id, step.job_key
		FROM projects p
		LEFT JOIN metric_status_span_progress progress ON (progress.tenant_id, progress.project_id) = (p.tenant_id, p.id)
		CROSS JOIN LATERAL (SELECT CASE WHEN progress.backfilled_at IS NULL
			THEN 'records:' || COALESCE(progress.backfill_after_record_id::text, '')
			ELSE 'events:' || progress.last_sequence END AS job_key) step
		WHERE p.deleted_at IS NULL
			AND (progress.backfilled_at IS NULL OR EXISTS (
				SELECT 1 FROM unnest($2::text[]) AS kind(name)
				CROSS JOIN LATERAL (SELECT 1 FROM event_relay_queue relay
					WHERE (relay.tenant_id, relay.scope_kind, relay.scope_id, relay.event_type) = (p.tenant_id, 'project', p.id, kind.name)
						AND relay.stream_sequence > progress.last_sequence
					LIMIT 1) pending
			))
			AND NOT EXISTS (
				SELECT 1 FROM background_job_leases lease
				WHERE (lease.queue_kind, lease.tenant_id, lease.scope_id, lease.job_key) = ($1, p.tenant_id, p.id, step.job_key)
					AND (lease.blocked_at IS NOT NULL OR lease.available_at > statement_timestamp() OR lease.leased_until > statement_timestamp())
			)
		ORDER BY progress.updated_at NULLS FIRST, p.tenant_id, p.id
		LIMIT 16`, statusSpanQueue, statusSpanEventTypes)
	if err != nil {
		return false, err
	}
	keys, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (jobs.Key, error) {
		key := jobs.Key{Queue: statusSpanQueue}
		err := row.Scan(&key.TenantID, &key.ScopeID, &key.ID)
		return key, err
	})
	if err != nil {
		return false, err
	}
	store := jobs.NewStore(s.tx.DB(), jobs.Policy{RetryBase: time.Second, RetryLimit: 5 * time.Minute})
	for _, key := range keys {
		lease, err := store.Claim(ctx, key)
		if err != nil {
			return false, err
		}
		if lease != nil {
			return s.runClaimedStatusSpans(ctx, store, lease, key)
		}
	}
	return false, nil
}

func (s *Service) runClaimedStatusSpans(ctx context.Context, store *jobs.Store, lease *jobs.Lease, key jobs.Key) (bool, error) {
	ctx, stop := store.KeepAlive(ctx, lease)
	defer func() {
		stop()
		settle, cancel := jobrunner.SettlementContext(ctx)
		defer cancel()
		_ = store.Release(settle, lease)
	}()
	txErr := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := advanceStatusSpansTx(ctx, tx, key.TenantID, key.ScopeID); err != nil {
			return err
		}
		return store.Complete(ctx, tx, lease)
	})
	if txErr == nil {
		return true, nil
	}
	if errors.Is(txErr, jobs.ErrLeaseLost) {
		return false, nil
	}
	_, failErr := store.Fail(ctx, lease, "status_spans_error")
	if errors.Is(failErr, jobs.ErrLeaseLost) {
		return false, nil
	}
	return true, fmt.Errorf("status spans of project %s: %w", key.ScopeID, errors.Join(txErr, failErr))
}

// advanceStatusSpansTx rebuilds one batch of work items. The start position is
// read before the first work item, so no change can fall between the two.
func advanceStatusSpansTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO metric_status_span_progress (tenant_id, project_id, last_sequence)
		SELECT $1, $2, COALESCE((SELECT max(relay.stream_sequence) FROM event_relay_queue relay
			WHERE (relay.tenant_id, relay.scope_kind, relay.scope_id) = ($1, 'project', $2)), 0)
		ON CONFLICT (tenant_id, project_id) DO NOTHING`, tenantID, projectID); err != nil {
		return err
	}
	var sequence int64
	var after sql.NullString
	var backfilledAt sql.NullTime
	if err := tx.QueryRowContext(ctx, `SELECT last_sequence, backfill_after_record_id::text, backfilled_at
		FROM metric_status_span_progress WHERE (tenant_id, project_id) = ($1, $2) FOR UPDATE`,
		tenantID, projectID).Scan(&sequence, &after, &backfilledAt); err != nil {
		return err
	}
	if !backfilledAt.Valid {
		recordIDs, err := statusSpanRecordsTx(ctx, tx, tenantID, projectID, after)
		if err != nil {
			return err
		}
		if err := rebuildStatusSpansTx(ctx, tx, tenantID, projectID, recordIDs); err != nil {
			return err
		}
		if len(recordIDs) > 0 {
			after = sql.NullString{String: recordIDs[len(recordIDs)-1], Valid: true}
		}
		_, err = tx.ExecContext(ctx, `UPDATE metric_status_span_progress SET backfill_after_record_id = $3::uuid,
			backfilled_at = CASE WHEN $4 THEN statement_timestamp() END, updated_at = statement_timestamp()
			WHERE (tenant_id, project_id) = ($1, $2)`, tenantID, projectID, after, len(recordIDs) < statusSpanRecordBatch)
		return err
	}
	recordIDs, last, err := statusSpanEventsTx(ctx, tx, tenantID, projectID, sequence)
	if err != nil {
		return err
	}
	if err := rebuildStatusSpansTx(ctx, tx, tenantID, projectID, recordIDs); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE metric_status_span_progress SET last_sequence = $3, updated_at = statement_timestamp()
		WHERE (tenant_id, project_id) = ($1, $2)`, tenantID, projectID, last)
	return err
}

func statusSpanRecordsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, after sql.NullString) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id::text FROM records
		WHERE (tenant_id, project_id) = ($1, $2) AND ($3::uuid IS NULL OR id > $3::uuid)
		ORDER BY id LIMIT $4`, tenantID, projectID, after, statusSpanRecordBatch)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

// statusSpanEventsTx returns the work items of the next events and the position of the last one.
func statusSpanEventsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, after int64) ([]string, int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT relay.stream_sequence, COALESCE(event.resource_id, '')
		FROM (
			SELECT next.stream_sequence, next.event_id FROM unnest($3::text[]) AS kind(name)
			CROSS JOIN LATERAL (SELECT q.stream_sequence, q.event_id FROM event_relay_queue q
				WHERE (q.tenant_id, q.scope_kind, q.scope_id, q.event_type) = ($1, 'project', $2, kind.name)
					AND q.stream_sequence > $4
				ORDER BY q.stream_sequence LIMIT $5) next
			ORDER BY next.stream_sequence LIMIT $5
		) relay
		LEFT JOIN audit_events event ON event.id = relay.event_id AND event.resource_type = 'work_item'
		ORDER BY relay.stream_sequence`, tenantID, projectID, statusSpanEventTypes, after, statusSpanEventBatch)
	if err != nil {
		return nil, 0, err
	}
	last := after
	ids, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&last, &id)
		return id, err
	})
	if err != nil {
		return nil, 0, err
	}
	slices.Sort(ids)
	ids = slices.DeleteFunc(slices.Compact(ids), func(id string) bool { return id == "" })
	return ids, last, nil
}

// rebuildStatusSpansTx derives the spans of each work item from its audit events.
func rebuildStatusSpansTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) error {
	flows := make(map[flowCacheKey]map[string]string)
	for _, recordID := range recordIDs {
		var spans []statusSpanRow
		meta, found, err := loadStatusSpanRecordMetaTx(ctx, tx, tenantID, projectID, recordID)
		if err != nil {
			return err
		}
		if found {
			if spans, err = statusSpansOfRecordTx(ctx, tx, meta, flows); err != nil {
				return err
			}
		}
		if err := replaceStatusSpansTx(ctx, tx, tenantID, projectID, recordID, closeStatusSpans(spans)); err != nil {
			return err
		}
	}
	return nil
}

func statusSpansOfRecordTx(ctx context.Context, tx *sql.Tx, meta statusSpanRecordMeta, flows map[flowCacheKey]map[string]string) ([]statusSpanRow, error) {
	migrations, err := loadStatusSpanMigrationsTx(ctx, tx, meta.tenantID, meta.projectID, meta.id)
	if err != nil {
		return nil, err
	}
	events, err := loadStatusSpanAuditEventsTx(ctx, tx, meta.tenantID, meta.projectID, meta.id)
	if err != nil {
		return nil, err
	}
	spans, err := buildStatusSpansTx(ctx, tx, meta, migrations, events, flows)
	if err != nil || len(spans) > 0 {
		return spans, err
	}
	// Without events only the present status is known.
	category, err := resolveStatusSpanCategoryTx(ctx, tx, meta.tenantID, meta.projectID, meta.typeID,
		meta.flowConfigRevision, meta.flowKey, meta.status, flows)
	if err != nil || !validStatusSpanCategory(category) {
		return nil, err
	}
	span := statusSpanRow{
		TypeID: meta.typeID, StatusID: meta.status, StatusCategory: category,
		EnteredAt: meta.createdAt.UTC(), EnteredRevision: 1, Synthetic: true,
	}
	if meta.statusEnteredAt.Valid {
		span.EnteredAt = meta.statusEnteredAt.Time.UTC()
	}
	if meta.statusEnteredRevision.Valid && meta.statusEnteredRevision.Int64 > 0 {
		span.EnteredRevision = meta.statusEnteredRevision.Int64
	}
	if meta.terminatedAt.Valid {
		exitedAt := meta.terminatedAt.Time.UTC()
		if exitedAt.Before(span.EnteredAt) {
			exitedAt = span.EnteredAt
		}
		span.ExitedAt = &exitedAt
	}
	return []statusSpanRow{span}, nil
}

func buildStatusSpansTx(ctx context.Context, tx *sql.Tx, meta statusSpanRecordMeta,
	migrations []statusSpanMigration, events []statusSpanAuditEvent, cache map[flowCacheKey]map[string]string,
) ([]statusSpanRow, error) {
	if len(events) == 0 {
		return nil, nil
	}
	parsed := make([]statusSpanEventData, len(events))
	for i, ev := range events {
		_ = json.Unmarshal(ev.details, &parsed[i])
	}
	firstPreviousStatus := func(from int) string {
		for j := from; j < len(events); j++ {
			if (events[j].eventType == "work_item.status_changed" ||
				events[j].eventType == "work_item.workflow_migrated" ||
				events[j].eventType == "work_item.type_changed") &&
				parsed[j].PreviousStatus != "" {
				return parsed[j].PreviousStatus
			}
		}
		return ""
	}
	typeAt := func(rev int64) string {
		current := meta.typeID
		for i, ev := range events {
			if ev.eventType == "work_item.type_changed" && parsed[i].PreviousTypeID != "" {
				current = parsed[i].PreviousTypeID
				break
			}
			if ev.eventType == "work_item.created" && parsed[i].TypeID != "" {
				current = parsed[i].TypeID
				break
			}
		}
		for i, ev := range events {
			if ev.eventType != "work_item.type_changed" || parsed[i].TypeID == "" {
				continue
			}
			evRev := ev.resourceRevision.Int64
			if evRev < 1 {
				continue
			}
			if rev < evRev {
				break
			}
			current = parsed[i].TypeID
		}
		return current
	}
	resolveAt := func(rev int64, typeID, statusID, explicitCategory, explicitFlow string, explicitRev int64) (string, error) {
		if validStatusSpanCategory(explicitCategory) {
			return explicitCategory, nil
		}
		if statusID == "" {
			return "", nil
		}
		flowRev, flowKey := flowAtRevision(meta, migrations, events, parsed, rev)
		if explicitRev > 0 {
			flowRev = explicitRev
		}
		if explicitFlow != "" {
			flowKey = explicitFlow
		}
		return resolveStatusSpanCategoryTx(ctx, tx, meta.tenantID, meta.projectID, typeID, flowRev, flowKey, statusID, cache)
	}

	var spans []statusSpanRow
	for i, ev := range events {
		data := parsed[i]
		rev := ev.resourceRevision.Int64
		if rev < 1 {
			if ev.eventType == "work_item.created" {
				rev = 1
			} else {
				continue
			}
		}
		spanTypeID := typeAt(rev)
		switch ev.eventType {
		case "work_item.created":
			statusID := data.Status
			if statusID == "" {
				statusID = firstPreviousStatus(i + 1)
			}
			if statusID == "" {
				statusID = meta.status
			}
			cat, err := resolveAt(rev, spanTypeID, statusID, data.StatusCategory, data.WorkflowID, 0)
			if err != nil {
				return nil, err
			}
			if !configIdentifier.MatchString(statusID) || !validStatusSpanCategory(cat) {
				continue
			}
			spans = append(spans, statusSpanRow{
				TypeID:          spanTypeID,
				StatusID:        statusID,
				StatusCategory:  cat,
				EnteredAt:       ev.occurredAt.UTC(),
				EnteredRevision: rev,
				Synthetic:       false,
			})
		case "work_item.status_changed", "work_item.workflow_migrated", "work_item.type_changed":
			if len(spans) == 0 && data.PreviousStatus != "" && rev > 1 {
				initialTypeID := typeAt(1)
				prevCat, err := resolveAt(1, initialTypeID, data.PreviousStatus, "", data.PreviousWorkflowID, 0)
				if err != nil {
					return nil, err
				}
				if configIdentifier.MatchString(data.PreviousStatus) && validStatusSpanCategory(prevCat) {
					initialAt := meta.createdAt.UTC()
					if ev.occurredAt.UTC().Before(initialAt) {
						initialAt = ev.occurredAt.UTC()
					}
					spans = append(spans, statusSpanRow{
						TypeID:          initialTypeID,
						StatusID:        data.PreviousStatus,
						StatusCategory:  prevCat,
						EnteredAt:       initialAt,
						EnteredRevision: 1,
						Synthetic:       true,
					})
				}
			}
			statusID := data.Status
			cat, err := resolveAt(rev, spanTypeID, statusID, data.StatusCategory, data.WorkflowID, data.ProjectRevision)
			if err != nil {
				return nil, err
			}
			if !configIdentifier.MatchString(statusID) || !validStatusSpanCategory(cat) {
				continue
			}
			if (ev.eventType == "work_item.workflow_migrated" || ev.eventType == "work_item.type_changed") && len(spans) > 0 {
				prev := spans[len(spans)-1]
				if prev.TypeID == spanTypeID && prev.StatusID == statusID && prev.StatusCategory == cat {
					continue
				}
			}
			spans = append(spans, statusSpanRow{
				TypeID:          spanTypeID,
				StatusID:        statusID,
				StatusCategory:  cat,
				EnteredAt:       ev.occurredAt.UTC(),
				EnteredRevision: rev,
				Synthetic:       false,
			})
		case "work_item.terminated":
			// Close the active span at termination so terminated items leave open flow counts.
			if len(spans) == 0 {
				statusID := firstPreviousStatus(i + 1)
				if statusID == "" {
					statusID = meta.status
				}
				initialTypeID := typeAt(1)
				cat, err := resolveAt(1, initialTypeID, statusID, "", "", 0)
				if err != nil {
					return nil, err
				}
				if configIdentifier.MatchString(statusID) && validStatusSpanCategory(cat) {
					initialAt := meta.createdAt.UTC()
					if ev.occurredAt.UTC().Before(initialAt) {
						initialAt = ev.occurredAt.UTC()
					}
					spans = append(spans, statusSpanRow{
						TypeID:          initialTypeID,
						StatusID:        statusID,
						StatusCategory:  cat,
						EnteredAt:       initialAt,
						EnteredRevision: 1,
						Synthetic:       true,
					})
				}
			}
			if last := len(spans) - 1; last >= 0 && spans[last].ExitedAt == nil {
				exitedAt := ev.occurredAt.UTC()
				if exitedAt.Before(spans[last].EnteredAt) {
					exitedAt = spans[last].EnteredAt
				}
				spans[last].ExitedAt = &exitedAt
			}
		case "work_item.resumed":
			// Start a fresh span in the same status when a terminated item resumes.
			if len(spans) > 0 && spans[len(spans)-1].ExitedAt == nil {
				continue
			}
			var statusID, cat string
			if len(spans) > 0 {
				prev := spans[len(spans)-1]
				spanTypeID, statusID, cat = prev.TypeID, prev.StatusID, prev.StatusCategory
			} else {
				statusID = firstPreviousStatus(i + 1)
				if statusID == "" {
					statusID = meta.status
				}
				var err error
				cat, err = resolveAt(rev, spanTypeID, statusID, "", "", 0)
				if err != nil {
					return nil, err
				}
			}
			if !configIdentifier.MatchString(statusID) || !validStatusSpanCategory(cat) {
				continue
			}
			spans = append(spans, statusSpanRow{
				TypeID:          spanTypeID,
				StatusID:        statusID,
				StatusCategory:  cat,
				EnteredAt:       ev.occurredAt.UTC(),
				EnteredRevision: rev,
				Synthetic:       false,
			})
		}
	}
	return spans, nil
}

func flowAtRevision(meta statusSpanRecordMeta, migrations []statusSpanMigration,
	events []statusSpanAuditEvent, parsed []statusSpanEventData, rev int64,
) (int64, string) {
	flowRev, flowKey := meta.flowConfigRevision, meta.flowKey
	var latestChangeRev int64
	if len(migrations) > 0 {
		flowRev, flowKey = migrations[0].sourceConfigRevision, migrations[0].sourceWorkflowID
		for _, m := range migrations {
			if rev < m.recordRevision {
				break
			}
			flowRev, flowKey, latestChangeRev = m.targetConfigRevision, m.targetWorkflowID, m.recordRevision
		}
	}
	for i, ev := range events {
		if ev.eventType != "work_item.type_changed" {
			continue
		}
		evRev := ev.resourceRevision.Int64
		if evRev < 1 {
			continue
		}
		if rev < evRev {
			if latestChangeRev == 0 && (len(migrations) == 0 || evRev < migrations[0].recordRevision) && parsed[i].PreviousWorkflowID != "" {
				flowKey = parsed[i].PreviousWorkflowID
			}
			break
		}
		if evRev >= latestChangeRev {
			if parsed[i].ProjectRevision > 0 {
				flowRev = parsed[i].ProjectRevision
			}
			if parsed[i].WorkflowID != "" {
				flowKey = parsed[i].WorkflowID
			}
			latestChangeRev = evRev
		}
	}
	return flowRev, flowKey
}

// closeStatusSpans numbers the spans and ends each one where the next starts.
// Of several changes in one revision only the last counts.
func closeStatusSpans(spans []statusSpanRow) []statusSpanRow {
	closed := make([]statusSpanRow, 0, len(spans))
	for _, span := range spans {
		if last := len(closed) - 1; last >= 0 {
			if closed[last].ExitedAt != nil && span.EnteredAt.Before(*closed[last].ExitedAt) {
				span.EnteredAt = *closed[last].ExitedAt
			} else if span.EnteredAt.Before(closed[last].EnteredAt) {
				span.EnteredAt = closed[last].EnteredAt
			}
			if closed[last].EnteredRevision == span.EnteredRevision {
				closed = closed[:last]
			}
		}
		if last := len(closed) - 1; last >= 0 && closed[last].ExitedAt == nil {
			enteredAt := span.EnteredAt
			closed[last].ExitedAt = &enteredAt
		}
		if span.ExitedAt != nil && span.ExitedAt.Before(span.EnteredAt) {
			enteredAt := span.EnteredAt
			span.ExitedAt = &enteredAt
		}
		span.Seq = len(closed) + 1
		closed = append(closed, span)
	}
	return closed
}

func replaceStatusSpansTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, spans []statusSpanRow) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM metric_work_item_status_spans
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)`, tenantID, projectID, recordID); err != nil {
		return err
	}
	if len(spans) == 0 {
		return nil
	}
	raw, err := json.Marshal(spans)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO metric_work_item_status_spans
		(tenant_id, project_id, record_id, seq, type_id, status_id, status_category, entered_at, exited_at, entered_revision, synthetic)
		SELECT $1, $2, $3, row.seq, row.type_id, row.status_id, row.status_category,
			row.entered_at, row.exited_at, row.entered_revision, row.synthetic
		FROM jsonb_to_recordset($4::jsonb) AS row(
			seq integer, type_id text, status_id text, status_category text,
			entered_at timestamptz, exited_at timestamptz, entered_revision bigint, synthetic boolean
		)`, tenantID, projectID, recordID, string(raw))
	return err
}

func loadStatusSpanRecordMetaTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (statusSpanRecordMeta, bool, error) {
	return platformdb.ScanOptional(tx.QueryRowContext(ctx, `SELECT tenant_id, project_id, id, type_id, status, created_at,
			status_entered_at, status_entered_revision, terminated_at, config_revision, flow_key, flow_config_revision
		FROM records
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, tenantID, projectID, recordID), scanStatusSpanRecordMeta)
}

func scanStatusSpanRecordMeta(row platformdb.RowScanner) (statusSpanRecordMeta, error) {
	var meta statusSpanRecordMeta
	err := row.Scan(&meta.tenantID, &meta.projectID, &meta.id, &meta.typeID, &meta.status, &meta.createdAt,
		&meta.statusEnteredAt, &meta.statusEnteredRevision, &meta.terminatedAt, &meta.configRevision, &meta.flowKey, &meta.flowConfigRevision)
	return meta, err
}

func loadStatusSpanMigrationsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) ([]statusSpanMigration, error) {
	rows, err := tx.QueryContext(ctx, `SELECT record_revision, source_config_revision, source_workflow_id, target_config_revision, target_workflow_id
		FROM record_workflow_migrations
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)
		ORDER BY record_revision ASC`, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (statusSpanMigration, error) {
		var m statusSpanMigration
		err := row.Scan(&m.recordRevision, &m.sourceConfigRevision, &m.sourceWorkflowID, &m.targetConfigRevision, &m.targetWorkflowID)
		return m, err
	})
}

func loadStatusSpanAuditEventsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) ([]statusSpanAuditEvent, error) {
	rows, err := tx.QueryContext(ctx, `SELECT event_type, resource_revision, occurred_at, details
		FROM audit_events
		WHERE (tenant_id, project_id, resource_type, resource_id) = ($1, $2, 'work_item', $3)
		  AND event_type IN ('work_item.created', 'work_item.status_changed', 'work_item.workflow_migrated', 'work_item.type_changed', 'work_item.terminated', 'work_item.resumed')
		ORDER BY COALESCE(resource_revision, 0) ASC, occurred_at ASC, id ASC`, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (statusSpanAuditEvent, error) {
		var ev statusSpanAuditEvent
		err := row.Scan(&ev.eventType, &ev.resourceRevision, &ev.occurredAt, &ev.details)
		return ev, err
	})
}

type flowCacheKey struct {
	configRevision int64
	typeID         string
	flowKey        string
}

func resolveStatusSpanCategoryTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string,
	configRevision int64, flowKey, statusID string, cache map[flowCacheKey]map[string]string,
) (string, error) {
	if statusID == "" {
		return "", nil
	}
	if configRevision > 0 && typeID != "" {
		key := flowCacheKey{configRevision: configRevision, typeID: typeID, flowKey: flowKey}
		statuses, cached := cache[key]
		if !cached {
			var raw []byte
			err := tx.QueryRowContext(ctx, `SELECT snapshot FROM project_record_flows
				WHERE (tenant_id, project_id, config_revision, type_id, flow_key) = ($1, $2, $3, $4, $5)`,
				tenantID, projectID, configRevision, typeID, flowKey).Scan(&raw)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", err
			}
			statuses = parseFlowStatusCategories(raw)
			if cache != nil {
				cache[key] = statuses
			}
		}
		if cat := statuses[statusID]; validStatusSpanCategory(cat) {
			return cat, nil
		}
	}
	if typeID != "" {
		var cat string
		err := tx.QueryRowContext(ctx, `SELECT status_item->>'category'
			FROM project_record_flows f
			CROSS JOIN LATERAL jsonb_array_elements(
				CASE WHEN jsonb_typeof(f.snapshot->'statuses') = 'array' THEN f.snapshot->'statuses' ELSE '[]'::jsonb END
			) AS status_item
			WHERE (f.tenant_id, f.project_id, f.type_id) = ($1, $2, $3)
			  AND status_item->>'id' = $4
			ORDER BY f.config_revision DESC
			LIMIT 1`, tenantID, projectID, typeID, statusID).Scan(&cat)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if validStatusSpanCategory(cat) {
			return cat, nil
		}
	}
	if validStatusSpanCategory(statusID) {
		return statusID, nil
	}
	return "", nil
}

func parseFlowStatusCategories(raw []byte) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	var snapshot struct {
		Statuses []struct {
			ID       string `json:"id"`
			Category string `json:"category"`
		} `json:"statuses"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil || len(snapshot.Statuses) == 0 {
		return nil
	}
	out := make(map[string]string, len(snapshot.Statuses))
	for _, s := range snapshot.Statuses {
		if s.ID != "" && validStatusSpanCategory(s.Category) {
			out[s.ID] = s.Category
		}
	}
	return out
}
