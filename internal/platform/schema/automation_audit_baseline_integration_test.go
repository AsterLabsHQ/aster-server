package schema_test

import (
	"testing"

	"ones.local/backend/internal/testworld/pgfixture"
)

func TestScheduledAutomationCreationAuditIndexOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	var matches bool
	err := db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM pg_index
			WHERE indrelid = 'audit_events'::regclass
				AND indisvalid
				AND pg_get_indexdef(indexrelid) LIKE '% (tenant_id, project_id, resource_id) INCLUDE (actor_automation_run_id) WHERE %'
				AND pg_get_expr(indpred, indrelid) LIKE '%resource_type = ''work_item''%event_type = ''work_item.created''%actor_automation_run_id IS NOT NULL%'
		)`).Scan(&matches)
	if err != nil {
		t.Fatal(err)
	}
	if !matches {
		t.Fatal("expected a scoped partial index for automation work item creation provenance")
	}
}
