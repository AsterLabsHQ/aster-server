package store

import (
	"context"
	"database/sql"
	"testing"
)

func TestAutomationAuditCauseIsBoundToTransactionAndTenant(t *testing.T) {
	tx := &sql.Tx{}
	tenantID := "tenant"
	cause := automationCause{ProjectID: "project", RunID: "run"}
	ctx := withAutomationCause(context.Background(), tx, tenantID, cause)
	if got := automationCauseFrom(ctx, tx, tenantID); got != cause {
		t.Fatalf("same-scope cause = %+v, want %+v", got, cause)
	}
	for _, tc := range []struct {
		name     string
		tx       *sql.Tx
		tenantID string
	}{
		{"other transaction", &sql.Tx{}, tenantID},
		{"other tenant", tx, "other"},
		{"nil transaction", nil, tenantID},
		{"empty tenant", tx, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := automationCauseFrom(ctx, tc.tx, tc.tenantID); got != (automationCause{}) {
				t.Fatalf("foreign scope retained cause %+v", got)
			}
		})
	}
	cleared := withAutomationCause(ctx, tx, tenantID, automationCause{})
	if got := automationCauseFrom(cleared, tx, tenantID); got != (automationCause{}) {
		t.Fatalf("independent event retained inherited cause %+v", got)
	}
	if got := automationCauseFrom(ctx, tx, tenantID); got != cause {
		t.Fatalf("sibling cause changed to %+v", got)
	}
}
