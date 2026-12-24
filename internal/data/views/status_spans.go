package views

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	// StatusSpanProjectionConsumer identifies this projection in event_projection_inbox
	// and event_projection_partition_offsets.
	StatusSpanProjectionConsumer = "work-item-status-spans-v1"

	statusSpanBackfillBatchSize = 100
)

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

type statusSpanEventEnvelope struct {
	Resource struct {
		Type     string `json:"type"`
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
	} `json:"resource"`
	Data statusSpanEventData `json:"data"`
}

type statusSpanEventData struct {
	TypeID          string `json:"typeId"`
	WorkflowID      string `json:"workflowId"`
	Status          string `json:"status"`
	StatusCategory  string `json:"statusCategory"`
	PreviousStatus  string `json:"previousStatus"`
	ProjectRevision int64  `json:"projectRevision"`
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

// ProjectStatusSpanEventTx updates metric_work_item_status_spans for one verified
// work-item event inside the consumer's inbox transaction.
func ProjectStatusSpanEventTx(ctx context.Context, tx *sql.Tx, event eventbusbiz.Event, payload json.RawMessage) error {
	if event.ScopeKind != eventbusbiz.ProjectScope {
		return nil
	}
	switch event.Type {
	case "work_item.created", "work_item.status_changed", "work_item.workflow_migrated":
	default:
		return nil
	}
	if len(payload) == 0 {
		return nil
	}
	var env statusSpanEventEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil
	}
	if env.Resource.Type != "work_item" || !platformid.IsValidUUIDv7(env.Resource.ID) || env.Resource.Revision < 1 {
		return nil
	}
	tenantID, projectID, recordID := event.TenantID, event.ScopeID, env.Resource.ID
	if err := lockStatusSpanRecordTx(ctx, tx, tenantID, projectID, recordID); err != nil {
		return err
	}
	existing, err := loadStatusSpansTx(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return err
	}
	for _, span := range existing {
		if span.EnteredRevision == env.Resource.Revision && !span.Synthetic {
			return nil
		}
	}

	typeID := env.Data.TypeID
	if typeID == "" && len(existing) > 0 {
		typeID = existing[0].TypeID
	}
	statusID := env.Data.Status
	category := env.Data.StatusCategory
	if typeID == "" || statusID == "" || !validStatusSpanCategory(category) {
		meta, found, err := loadStatusSpanRecordMetaTx(ctx, tx, tenantID, projectID, recordID)
		if err != nil {
			return err
		}
		if found {
			if typeID == "" {
				typeID = meta.typeID
			}
			if statusID == "" && event.Type == "work_item.created" {
				statusID = meta.status
			}
			if !validStatusSpanCategory(category) && statusID != "" {
				flowRev := meta.flowConfigRevision
				if env.Data.ProjectRevision > 0 {
					flowRev = env.Data.ProjectRevision
				}
				flowKey := meta.flowKey
				if env.Data.WorkflowID != "" {
					flowKey = env.Data.WorkflowID
				}
				category, err = resolveStatusSpanCategoryTx(ctx, tx, tenantID, projectID, typeID, flowRev, flowKey, statusID, nil)
				if err != nil {
					return err
				}
			}
		} else if !validStatusSpanCategory(category) && statusID != "" && typeID != "" {
			category, err = resolveStatusSpanCategoryTx(ctx, tx, tenantID, projectID, typeID, env.Data.ProjectRevision, env.Data.WorkflowID, statusID, nil)
			if err != nil {
				return err
			}
		}
	}
	if !configIdentifier.MatchString(typeID) || !configIdentifier.MatchString(statusID) || !validStatusSpanCategory(category) {
		return nil
	}

	enteredAt := event.OccurredAt.UTC()
	incoming := statusSpanRow{
		TypeID:          typeID,
		StatusID:        statusID,
		StatusCategory:  category,
		EnteredAt:       enteredAt,
		EnteredRevision: env.Resource.Revision,
		Synthetic:       false,
	}

	// Fast path: first span for this record.
	if len(existing) == 0 {
		_, err := tx.ExecContext(ctx, `INSERT INTO metric_work_item_status_spans
			(tenant_id, project_id, record_id, seq, type_id, status_id, status_category, entered_at, exited_at, entered_revision, synthetic)
			VALUES ($1, $2, $3, 1, $4, $5, $6, $7, NULL, $8, false)`,
			tenantID, projectID, recordID, incoming.TypeID, incoming.StatusID, incoming.StatusCategory, incoming.EnteredAt, incoming.EnteredRevision)
		return err
	}

	last := existing[len(existing)-1]
	// Fast path: in-order append after the current open span.
	if incoming.EnteredRevision > last.EnteredRevision {
		if event.Type == "work_item.workflow_migrated" && last.StatusID == incoming.StatusID && last.StatusCategory == incoming.StatusCategory {
			return nil
		}
		if incoming.EnteredAt.Before(last.EnteredAt) {
			incoming.EnteredAt = last.EnteredAt
		}
		if _, err := tx.ExecContext(ctx, `UPDATE metric_work_item_status_spans SET exited_at = $4
			WHERE (tenant_id, project_id, record_id, seq) = ($1, $2, $3, $5)`,
			tenantID, projectID, recordID, incoming.EnteredAt, last.Seq); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO metric_work_item_status_spans
			(tenant_id, project_id, record_id, seq, type_id, status_id, status_category, entered_at, exited_at, entered_revision, synthetic)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULL, $9, false)`,
			tenantID, projectID, recordID, last.Seq+1, incoming.TypeID, incoming.StatusID, incoming.StatusCategory, incoming.EnteredAt, incoming.EnteredRevision)
		return err
	}

	// Out-of-order delivery or replacement of a synthetic span at the same revision.
	merged := mergeStatusSpans(existing, []statusSpanRow{incoming}, event.Type == "work_item.workflow_migrated")
	return replaceStatusSpansTx(ctx, tx, tenantID, projectID, recordID, merged)
}

// RunNextStatusSpanBackfill backfills one bounded batch of existing work items
// that lack complete status span history. It returns true when work was done.
func (s *Service) RunNextStatusSpanBackfill(ctx context.Context) (bool, error) {
	processed, err := s.RunStatusSpanBackfillBatch(ctx, statusSpanBackfillBatchSize)
	return processed > 0, err
}

// RunStatusSpanBackfillBatch backfills up to limit work items from audit_events
// (falling back to one synthetic span from status_entered_at) and returns the
// number of items updated.
func (s *Service) RunStatusSpanBackfillBatch(ctx context.Context, limit int) (int, error) {
	if s == nil || s.tx == nil || s.tx.DB() == nil {
		return 0, platformdb.ErrNilDB
	}
	if limit <= 0 {
		limit = statusSpanBackfillBatchSize
	}
	var candidates []statusSpanRecordMeta
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.status, r.created_at,
				r.status_entered_at, r.status_entered_revision, r.config_revision, r.flow_key, r.flow_config_revision
			FROM records r
			WHERE NOT EXISTS (
				SELECT 1 FROM metric_work_item_status_spans s
				WHERE (s.tenant_id, s.project_id, s.record_id) = (r.tenant_id, r.project_id, r.id)
				  AND s.seq = 1
				  AND (s.entered_revision = 1 OR s.synthetic)
			)
			ORDER BY r.tenant_id, r.project_id, r.id
			LIMIT $1`, limit)
		if err != nil {
			return err
		}
		candidates, err = platformdb.ScanRows(rows, scanStatusSpanRecordMeta)
		return err
	})
	if err != nil {
		return 0, err
	}
	processed := 0
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return processed, err
		}
		updated, err := s.backfillStatusSpanRecord(ctx, candidate)
		if err != nil {
			return processed, err
		}
		if updated {
			processed++
		}
	}
	return processed, nil
}

func (s *Service) backfillStatusSpanRecord(ctx context.Context, meta statusSpanRecordMeta) (bool, error) {
	var updated bool
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockStatusSpanRecordTx(ctx, tx, meta.tenantID, meta.projectID, meta.id); err != nil {
			return err
		}
		existing, err := loadStatusSpansTx(ctx, tx, meta.tenantID, meta.projectID, meta.id)
		if err != nil {
			return err
		}
		// Another worker or live creation event already established the initial span.
		if len(existing) > 0 && (existing[0].EnteredRevision == 1 || existing[0].Synthetic) {
			return nil
		}
		migrations, err := loadStatusSpanMigrationsTx(ctx, tx, meta.tenantID, meta.projectID, meta.id)
		if err != nil {
			return err
		}
		events, err := loadStatusSpanAuditEventsTx(ctx, tx, meta.tenantID, meta.projectID, meta.id)
		if err != nil {
			return err
		}
		flowCache := make(map[flowCacheKey]map[string]string)
		built, err := buildBackfillSpansTx(ctx, tx, meta, migrations, events, flowCache)
		if err != nil {
			return err
		}
		if len(built) == 0 {
			if len(existing) == 0 {
				cat, err := resolveStatusSpanCategoryTx(ctx, tx, meta.tenantID, meta.projectID, meta.typeID,
					meta.flowConfigRevision, meta.flowKey, meta.status, flowCache)
				if err != nil {
					return err
				}
				if !validStatusSpanCategory(cat) {
					return nil
				}
				enteredAt := meta.createdAt.UTC()
				if meta.statusEnteredAt.Valid {
					enteredAt = meta.statusEnteredAt.Time.UTC()
				}
				enteredRev := int64(1)
				if meta.statusEnteredRevision.Valid && meta.statusEnteredRevision.Int64 > 0 {
					enteredRev = meta.statusEnteredRevision.Int64
				}
				built = []statusSpanRow{{
					TypeID:          meta.typeID,
					StatusID:        meta.status,
					StatusCategory:  cat,
					EnteredAt:       enteredAt,
					EnteredRevision: enteredRev,
					Synthetic:       true,
				}}
			} else {
				// Live spans exist without earlier audit events; avoid inventing a fake status.
				return nil
			}
		}
		merged := mergeStatusSpans(existing, built, false)
		if len(merged) == 0 {
			return nil
		}
		if err := replaceStatusSpansTx(ctx, tx, meta.tenantID, meta.projectID, meta.id, merged); err != nil {
			return err
		}
		updated = true
		return nil
	})
	return updated, err
}

func buildBackfillSpansTx(ctx context.Context, tx *sql.Tx, meta statusSpanRecordMeta,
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
			if (events[j].eventType == "work_item.status_changed" || events[j].eventType == "work_item.workflow_migrated") &&
				parsed[j].PreviousStatus != "" {
				return parsed[j].PreviousStatus
			}
		}
		return ""
	}
	resolveAt := func(rev int64, statusID, explicitCategory, explicitFlow string, explicitRev int64) (string, error) {
		if validStatusSpanCategory(explicitCategory) {
			return explicitCategory, nil
		}
		if statusID == "" {
			return "", nil
		}
		flowRev, flowKey := flowAtRevision(meta, migrations, rev)
		if explicitRev > 0 {
			flowRev = explicitRev
		}
		if explicitFlow != "" {
			flowKey = explicitFlow
		}
		return resolveStatusSpanCategoryTx(ctx, tx, meta.tenantID, meta.projectID, meta.typeID, flowRev, flowKey, statusID, cache)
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
		switch ev.eventType {
		case "work_item.created":
			statusID := data.Status
			if statusID == "" {
				statusID = firstPreviousStatus(i + 1)
			}
			if statusID == "" {
				statusID = meta.status
			}
			cat, err := resolveAt(rev, statusID, data.StatusCategory, data.WorkflowID, 0)
			if err != nil {
				return nil, err
			}
			if !configIdentifier.MatchString(statusID) || !validStatusSpanCategory(cat) {
				continue
			}
			spans = append(spans, statusSpanRow{
				TypeID:          meta.typeID,
				StatusID:        statusID,
				StatusCategory:  cat,
				EnteredAt:       ev.occurredAt.UTC(),
				EnteredRevision: rev,
				Synthetic:       false,
			})
		case "work_item.status_changed", "work_item.workflow_migrated":
			if len(spans) == 0 && data.PreviousStatus != "" && rev > 1 {
				prevCat, err := resolveAt(1, data.PreviousStatus, "", "", 0)
				if err != nil {
					return nil, err
				}
				if configIdentifier.MatchString(data.PreviousStatus) && validStatusSpanCategory(prevCat) {
					initialAt := meta.createdAt.UTC()
					if ev.occurredAt.UTC().Before(initialAt) {
						initialAt = ev.occurredAt.UTC()
					}
					spans = append(spans, statusSpanRow{
						TypeID:          meta.typeID,
						StatusID:        data.PreviousStatus,
						StatusCategory:  prevCat,
						EnteredAt:       initialAt,
						EnteredRevision: 1,
						Synthetic:       true,
					})
				}
			}
			statusID := data.Status
			cat, err := resolveAt(rev, statusID, data.StatusCategory, data.WorkflowID, data.ProjectRevision)
			if err != nil {
				return nil, err
			}
			if !configIdentifier.MatchString(statusID) || !validStatusSpanCategory(cat) {
				continue
			}
			if ev.eventType == "work_item.workflow_migrated" && len(spans) > 0 {
				prev := spans[len(spans)-1]
				if prev.StatusID == statusID && prev.StatusCategory == cat {
					continue
				}
			}
			spans = append(spans, statusSpanRow{
				TypeID:          meta.typeID,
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

func flowAtRevision(meta statusSpanRecordMeta, migrations []statusSpanMigration, rev int64) (int64, string) {
	if len(migrations) == 0 {
		return meta.flowConfigRevision, meta.flowKey
	}
	flowRev, flowKey := migrations[0].sourceConfigRevision, migrations[0].sourceWorkflowID
	for _, m := range migrations {
		if rev < m.recordRevision {
			break
		}
		flowRev, flowKey = m.targetConfigRevision, m.targetWorkflowID
	}
	return flowRev, flowKey
}

// mergeStatusSpans combines existing and incoming spans by entered_revision,
// preferring non-synthetic spans when both exist for the same revision, and
// recomputes contiguous seq and exited_at bounds.
func mergeStatusSpans(existing, incoming []statusSpanRow, collapseMatchingMigration bool) []statusSpanRow {
	byRev := make(map[int64]statusSpanRow, len(existing)+len(incoming))
	for _, span := range existing {
		byRev[span.EnteredRevision] = span
	}
	for _, span := range incoming {
		prev, exists := byRev[span.EnteredRevision]
		if !exists || (prev.Synthetic && !span.Synthetic) {
			byRev[span.EnteredRevision] = span
		}
	}
	merged := make([]statusSpanRow, 0, len(byRev))
	for _, span := range byRev {
		merged = append(merged, span)
	}
	slices.SortFunc(merged, func(a, b statusSpanRow) int {
		return cmp.Compare(a.EnteredRevision, b.EnteredRevision)
	})
	if collapseMatchingMigration && len(merged) > 1 {
		collapsed := merged[:1]
		for _, span := range merged[1:] {
			prev := collapsed[len(collapsed)-1]
			if prev.StatusID == span.StatusID && prev.StatusCategory == span.StatusCategory {
				continue
			}
			collapsed = append(collapsed, span)
		}
		merged = collapsed
	}
	for i := range merged {
		merged[i].Seq = i + 1
		merged[i].EnteredAt = merged[i].EnteredAt.UTC()
		if i > 0 && merged[i].EnteredAt.Before(merged[i-1].EnteredAt) {
			merged[i].EnteredAt = merged[i-1].EnteredAt
		}
		merged[i].ExitedAt = nil
	}
	for i := 0; i < len(merged)-1; i++ {
		nextAt := merged[i+1].EnteredAt
		merged[i].ExitedAt = &nextAt
	}
	return merged
}

func lockStatusSpanRecordTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('metric_work_item_status_spans:' || $1 || '/' || $2 || '/' || $3, 0))`,
		tenantID, projectID, recordID)
	return err
}

func loadStatusSpansTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) ([]statusSpanRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT seq, type_id, status_id, status_category, entered_at, exited_at, entered_revision, synthetic
		FROM metric_work_item_status_spans
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)
		ORDER BY seq ASC`, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (statusSpanRow, error) {
		var span statusSpanRow
		var exited sql.NullTime
		if err := row.Scan(&span.Seq, &span.TypeID, &span.StatusID, &span.StatusCategory,
			&span.EnteredAt, &exited, &span.EnteredRevision, &span.Synthetic); err != nil {
			return statusSpanRow{}, err
		}
		if exited.Valid {
			t := exited.Time.UTC()
			span.ExitedAt = &t
		}
		span.EnteredAt = span.EnteredAt.UTC()
		return span, nil
	})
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
			status_entered_at, status_entered_revision, config_revision, flow_key, flow_config_revision
		FROM records
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, tenantID, projectID, recordID), scanStatusSpanRecordMeta)
}

func scanStatusSpanRecordMeta(row platformdb.RowScanner) (statusSpanRecordMeta, error) {
	var meta statusSpanRecordMeta
	err := row.Scan(&meta.tenantID, &meta.projectID, &meta.id, &meta.typeID, &meta.status, &meta.createdAt,
		&meta.statusEnteredAt, &meta.statusEnteredRevision, &meta.configRevision, &meta.flowKey, &meta.flowConfigRevision)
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
		  AND event_type IN ('work_item.created', 'work_item.status_changed', 'work_item.workflow_migrated')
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
