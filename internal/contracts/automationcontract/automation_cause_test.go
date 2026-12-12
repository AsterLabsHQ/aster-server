package automationcontract

import (
	"context"
	"database/sql"
	"testing"
)

func TestAutomationAuditCauseIsBoundToTransactionAndTenant(t *testing.T) {
	tx := &sql.Tx{}
	tenantID := "tenant"
	cause := Cause{ProjectID: "project", RunID: "run"}
	ctx := WithCause(context.Background(), tx, tenantID, cause)
	if got := CauseFrom(ctx, tx, tenantID); got != cause {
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
			if got := CauseFrom(ctx, tc.tx, tc.tenantID); got != (Cause{}) {
				t.Fatalf("foreign scope retained cause %+v", got)
			}
		})
	}
	cleared := WithCause(ctx, tx, tenantID, Cause{})
	if got := CauseFrom(cleared, tx, tenantID); got != (Cause{}) {
		t.Fatalf("independent event retained inherited cause %+v", got)
	}
	if got := CauseFrom(ctx, tx, tenantID); got != cause {
		t.Fatalf("sibling cause changed to %+v", got)
	}
}
