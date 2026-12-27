package workitem

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestValidateAssigneesOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := new(pgfixture.QueryTrace)
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const tenant, project = schema.DemoTenantID, schema.DemoProjectID
	statements, err := trace.Capture(func() error {
		return (*recordFacts)(nil).validateAssignees(ctx, tx, tenant, project, []string{"chen", "zhou", "chen"})
	})
	if err != nil || len(statements) != 1 {
		t.Fatalf("expected one query for all assignees, got %d, %v", len(statements), err)
	}
	if err := (*recordFacts)(nil).validateAssignees(ctx, tx, tenant, project, []string{}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tenant_members SET disabled_at = now() WHERE tenant_id = $1 AND id = 'zhou'`, tenant); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tenant, project string
		ids             []string
	}{
		{tenant, project, []string{"chen", "zhou"}},
		{tenant, project, []string{"chen", "unknown"}},
		{"other", project, []string{"chen"}},
		{tenant, "other", []string{"chen"}},
	} {
		if err := (*recordFacts)(nil).validateAssignees(ctx, tx, tc.tenant, tc.project, tc.ids); !errs.HasCode(err, "invalid_assignee") {
			t.Errorf("assignment %+v got %v", tc, err)
		}
	}
}
