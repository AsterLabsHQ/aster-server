package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
)

type automationCause = automationkit.Cause

func withAutomationCause(ctx context.Context, tx *sql.Tx, tenantID string, cause automationCause) context.Context {
	return automationkit.WithCause(ctx, tx, tenantID, cause)
}

func automationCauseFrom(ctx context.Context, tx *sql.Tx, tenantID string) automationCause {
	return automationkit.CauseFrom(ctx, tx, tenantID)
}

func mergeAutomationCause(a, b automationCause) automationCause {
	return automationkit.MergeCause(a, b)
}
