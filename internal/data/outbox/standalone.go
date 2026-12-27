package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

// AuditEntry identifies the actor and optional origin of a standalone service event.
type AuditEntry struct {
	EventID                     string
	TenantID                    string
	ScopeKind                   string
	ScopeID                     string
	ActorKind                   string
	ActorID                     string
	OriginKind                  string
	OriginID                    string
	CausedByAutomationProjectID string
	CausedByAutomationRunID     string
	RequestID                   string
	EventType                   string
	ResourceType                string
	ResourceID                  string
	ResourceRevision            int64
	Details                     json.RawMessage
	PrivateChanges              json.RawMessage
	OccurredAt                  time.Time
}

// AppendAuditTx records the audit alongside the business write and its receipt.
func AppendAuditTx(ctx context.Context, tx *sql.Tx, entry AuditEntry) error {
	// Store the same UTC instant and precision as the message timestamp.
	at := entry.OccurredAt.UTC().Truncate(time.Microsecond)
	if at.IsZero() || at.Year() < 1 || at.Year() > 9999 {
		return errors.New("event occurrence time is invalid")
	}
	var privateChanges any
	if len(entry.PrivateChanges) > 0 {
		privateChanges = string(entry.PrivateChanges)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_events (id, tenant_id, scope_kind, scope_id,
		actor_kind, actor_id, origin_kind, origin_id, caused_by_automation_project_id, caused_by_automation_run_id,
		request_id, event_type, resource_type, resource_id, resource_revision, details, private_changes, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, NULLIF($15::bigint, 0), $16, $17, $18)`,
		entry.EventID, entry.TenantID, entry.ScopeKind, entry.ScopeID,
		entry.ActorKind, nullableActorID(entry.ActorID), nullableActorID(entry.OriginKind), nullableActorID(entry.OriginID),
		nullableActorID(entry.CausedByAutomationProjectID), nullableActorID(entry.CausedByAutomationRunID),
		entry.RequestID, entry.EventType, entry.ResourceType, entry.ResourceID, entry.ResourceRevision,
		string(entry.Details), privateChanges, at)
	return err
}

// GenericEventOriginSQL excludes direct and derived automation and cross-space
// events. A system action with no such origin remains eligible.
const GenericEventOriginSQL = `audit.actor_kind NOT IN ` + derivedKindsSQL + `
	AND COALESCE(audit.origin_kind, '') NOT IN ` + derivedKindsSQL + `
	AND audit.caused_by_automation_run_id IS NULL`

const derivedKindsSQL = `('automation', 'automation_run', 'cross_space', 'cross_space_sync', 'cross_space_sync_job')`

// AppendAuditMessageTx stages a standalone message with its audit's occurrence
// time. A missing, mismatched or invalidly dated audit returns sql.ErrNoRows.
func AppendAuditMessageTx(ctx context.Context, tx *sql.Tx, scopeKind string, message eventbusbiz.Message) error {
	if !validate.ConfigIdentifier(scopeKind) {
		return errors.New("event scope is invalid")
	}
	if err := message.ValidateIdentity(); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT occurred_at FROM audit_events
		WHERE (id, tenant_id, scope_kind, scope_id, event_type) = ($1, $2, $3, $4, $5)
			AND occurred_at > TIMESTAMPTZ '0001-01-01 00:00:00+00'
			AND occurred_at < TIMESTAMPTZ '10000-01-01 00:00:00+00'`,
		message.ID, message.TenantID, scopeKind, message.Subject, message.Type).Scan(&message.OccurredAt); err != nil {
		return err
	}
	return AppendMessageTx(tx, message)
}
