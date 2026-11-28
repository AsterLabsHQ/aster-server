package store

import (
	"context"
	"database/sql"
)

func appendRecordRoleAppearanceChanged(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, record Record, activated, deactivated []string) error {
	if activated == nil {
		activated = []string{}
	}
	if deactivated == nil {
		deactivated = []string{}
	}
	return appendEvent(ctx, tx, actor, projectID, recordRoleAppearanceChangedEvent, recordResource(record),
		map[string][]string{"activatedRoleIds": activated, "deactivatedRoleIds": deactivated})
}
