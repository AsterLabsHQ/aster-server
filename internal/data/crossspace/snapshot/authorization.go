// Package snapshot captures the authorization evidence shared by the event
// outbox and cross-space links. The caller holds both project locks.
package snapshot

import (
	"context"
	"database/sql"
	"encoding/json"
)

const captureSQL = `SELECT capture_cross_space_event_authorizations($1, $2,
    $3::jsonb #>> '{data,sourceProjectId}', $3::jsonb #>> '{data,targetProjectId}')`

// CaptureAuthorizations uses the caller's transaction so the grants and event
// either commit together or both roll back.
func CaptureAuthorizations(ctx context.Context, tx *sql.Tx, tenantID, eventID string, payload json.RawMessage) error {
	_, err := tx.ExecContext(ctx, captureSQL, tenantID, eventID, string(payload))
	return err
}
