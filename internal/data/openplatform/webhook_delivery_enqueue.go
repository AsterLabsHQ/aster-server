package openplatform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// s is always the scoped subscription row.
const webhookSubscriptionGrantActiveSQL = `EXISTS (SELECT 1 FROM application_installations i
		JOIN application_project_grants g ON (g.tenant_id, g.installation_id) = (i.tenant_id, i.id)
		WHERE i.tenant_id = s.tenant_id AND i.id = s.installation_id AND i.revoked_at IS NULL
		AND g.project_id = s.project_id AND g.authorization_id = s.authorization_id
		AND '` + openplatformbiz.ApplicationScopeEventsRead + `' = ANY(i.authorized_scopes))`

const webhookSubscriptionAuthorized = `s.state = 'active' AND s.endpoint_url IS NOT NULL AND s.signing_seed IS NOT NULL
	AND ` + webhookSubscriptionGrantActiveSQL

const webhookEnqueueBatch = 100

type webhookOutboxRow struct {
	Position   int64
	Sequence   int64
	EventID    string
	EventType  string
	OccurredAt time.Time
	Payload    []byte
}

type webhookQueuedEvent struct {
	ID         string          `json:"id"`
	Position   int64           `json:"position"`
	EventID    string          `json:"event_id"`
	EventType  string          `json:"event_type"`
	OccurredAt time.Time       `json:"occurred_at"`
	Payload    json.RawMessage `json:"payload"`
}

// Recovery can enqueue the same event again when the outbox survived but the
// delivery row did not. Preserve the identity the receiver uses for deduplication.
func webhookDeliveryID(tenantID, subscriptionID, eventID string) string {
	name := "ones:webhook-delivery:v1\x00" + tenantID + "\x00" + subscriptionID + "\x00" + eventID
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(name)).String()
}

// EnqueueWebhookDeliveries processes at most one subscription batch. If
// snapshot validation fails, the valid prefix commits before reporting the diagnostic.
func (s *Service) EnqueueWebhookDeliveries(ctx context.Context) error {
	var snapshotErr error
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var tenantID, subscriptionID, projectID string
		var start int64
		err := tx.QueryRowContext(ctx, `SELECT s.tenant_id, s.id, s.project_id, s.start_sequence
		FROM event_subscriptions s LEFT JOIN event_webhook_dispatch_progress p
			ON (p.tenant_id, p.subscription_id) = (s.tenant_id, s.id)
		WHERE `+webhookSubscriptionAuthorized+`
		AND EXISTS (SELECT 1 FROM active_projects project WHERE (project.tenant_id, project.id) = (s.tenant_id, s.project_id))
		AND EXISTS (SELECT 1 FROM `+projectEventLogSQL+`
				WHERE (q.tenant_id, q.scope_kind, q.scope_id) = (s.tenant_id, 'project', s.project_id)
				AND q.stream_sequence > COALESCE(p.position, s.start_sequence))
		ORDER BY p.scanned_at NULLS FIRST, s.activated_at, s.tenant_id, s.id
		LIMIT 1 FOR UPDATE OF s SKIP LOCKED`).Scan(&tenantID, &subscriptionID, &projectID, &start)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// Re-read progress after locking the selected subscription so concurrent batches never regress it.
		var after int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT position FROM event_webhook_dispatch_progress
		WHERE tenant_id = $1 AND subscription_id = $2), $3)`, tenantID, subscriptionID, start).Scan(&after); err != nil {
			return err
		}
		rawRows, err := tx.QueryContext(ctx, `SELECT o.position, q.stream_sequence, o.event_id, o.event_type, o.occurred_at,
		CASE WHEN o.event_type = ANY(s.event_types) AND `+webhookSubscriptionGrantActiveSQL+`
            AND (`+subscriptionAccessSQL+`) IS NOT NULL THEN o.customer_payload END
		FROM event_subscriptions s JOIN (`+projectEventLogSQL+`) ON (q.tenant_id, q.scope_id) = (s.tenant_id, s.project_id)
		WHERE (s.tenant_id, s.id, q.scope_kind, q.scope_id) = ($1, $2, 'project', $3) AND q.stream_sequence > $4
		ORDER BY q.stream_sequence LIMIT $5`, tenantID, subscriptionID, projectID, after, webhookEnqueueBatch)
		if err != nil {
			return err
		}
		rows, err := platformdb.ScanRows(rawRows, func(row platformdb.RowScanner) (webhookOutboxRow, error) {
			var event webhookOutboxRow
			err := row.Scan(&event.Position, &event.Sequence, &event.EventID, &event.EventType, &event.OccurredAt, &event.Payload)
			return event, err
		})
		if err != nil || len(rows) == 0 {
			return err
		}
		batch := make([]webhookQueuedEvent, 0, len(rows))
		lastSequence := after
		for _, row := range rows {
			if row.Payload == nil {
				lastSequence = row.Sequence
				continue
			}
			// Keep the sealed envelope for source equality. The lease and
			// preflight each intersect it with their own live permissions.
			_, err := eventmodel.ReadSnapshot(row.Payload, tenantID, projectID, row.EventID, row.EventType)
			if err != nil {
				// Retain the unread event for diagnosis and let other subscriptions take the next turn.
				snapshotErr = fmt.Errorf("read webhook snapshot %s: %w", row.EventID, err)
				break
			}
			batch = append(batch, webhookQueuedEvent{
				ID: webhookDeliveryID(tenantID, subscriptionID, row.EventID), Position: row.Position,
				EventID: row.EventID, EventType: row.EventType,
				OccurredAt: row.OccurredAt, Payload: row.Payload,
			})
			lastSequence = row.Sequence
		}
		if len(batch) > 0 {
			raw, err := json.Marshal(batch)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO event_webhook_deliveries
			(tenant_id, subscription_id, id, event_id, event_type, outbox_position, payload, occurred_at, status, next_attempt_at)
			SELECT $1, $2, queued.id, queued.event_id, queued.event_type, queued.position, queued.payload, queued.occurred_at,
				'pending', statement_timestamp()
			FROM jsonb_to_recordset($3::jsonb) AS queued(id text, event_id text, event_type text, position bigint, payload jsonb, occurred_at timestamptz)
			ON CONFLICT (tenant_id, subscription_id, event_id) DO NOTHING`, tenantID, subscriptionID, string(raw)); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO event_webhook_dispatch_progress (tenant_id, subscription_id, position, scanned_at)
		VALUES ($1, $2, $3, statement_timestamp()) ON CONFLICT (tenant_id, subscription_id)
		DO UPDATE SET position = EXCLUDED.position, scanned_at = EXCLUDED.scanned_at`, tenantID, subscriptionID, lastSequence)
		return err
	})
	if err != nil {
		return err
	}
	return snapshotErr
}
