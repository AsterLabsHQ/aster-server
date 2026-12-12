package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

type readFunc func(context.Context, *sql.Tx, authz.Subject, workitemkit.ToolReadInput) (workitemkit.ToolReadResult, error)

func (f readFunc) ReadToolTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, in workitemkit.ToolReadInput) (workitemkit.ToolReadResult, error) {
	return f(ctx, tx, subject, in)
}

func TestToolReadAuthorizationAndEvidence(t *testing.T) {
	db, s, cmd, r, x := runningReportFixture(t)
	ctx := t.Context()
	principal, err := s.ResolveRunToken(ctx, "demo", x.Token)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	s = s.WithToolReader(readFunc(func(_ context.Context, _ *sql.Tx, subject authz.Subject, in workitemkit.ToolReadInput) (workitemkit.ToolReadResult, error) {
		if subject != principal || subject.ProjectID() != r.ProjectID || in.RecordID != r.RecordID {
			t.Fatal("lost delegation binding")
		}
		calls++
		return workitemkit.ToolReadResult{Record: &workitemkit.ToolRecord{RecordID: in.RecordID,
			WorkItemRevision: "opaque", Values: map[string]json.RawMessage{"plot": json.RawMessage(`"private text"`)}}}, nil
	}))
	names, err := s.ListTools(ctx, principal, x.Token)
	if err != nil || !slices.Equal(names, []string{"ask_human", "record_read"}) {
		t.Fatalf("tool list = %v, %v", names, err)
	}
	in := workitemkit.ToolReadInput{Tool: "comment_read", RecordID: r.RecordID}
	_, err = s.ReadTool(ctx, principal, x.Token, in)
	requireRuntimeError(t, err, 403, "tool_forbidden")
	in.Tool = "record_read"
	cmd.IdempotencyKey = uuid.NewString()
	y, err := s.RotateRunToken(ctx, cmd, x.AttemptRef, RotateTokenInput{ExpectedTokenEpoch: x.TokenEpoch})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ReadTool(ctx, principal, x.Token, in)
	requireRuntimeError(t, err, 401, errs.CodeUnauthenticated)
	if _, err = s.ReadTool(ctx, principal, y.Token, in); err != nil {
		t.Fatal(err)
	}
	var payload string
	err = db.QueryRowContext(ctx, `SELECT payload FROM agent_run_activities
		WHERE run_id=$1 AND kind='tool' AND origin='server'`, r.ID).Scan(&payload)
	if err != nil || strings.Contains(payload, "private") || !strings.Contains(payload, "plot") || !strings.Contains(payload, "opaque") {
		t.Fatalf("read evidence: %v %v", payload, err)
	}
	// The HTTP principal is still in memory when the human loses access.
	execRuntimeSQL(t, db, `UPDATE project_members SET role='viewer'
		WHERE tenant_id='demo' AND project_id=$1 AND member_id='producer'`, r.ProjectID)
	_, err = s.ReadTool(ctx, principal, y.Token, in)
	requireRuntimeError(t, err, 401, errs.CodeUnauthenticated)
	got, err := s.Run(ctx, manualRunCommand(t, "demo", r.TriggeredBy).Subject, r.ProjectID, r.ID)
	if err != nil || got.Status != "cancelled" || got.Reason != "access_revoked" || got.LastSeq != got.Revision+1 {
		t.Fatalf("expected a revoked run with one read activity: %+v %v", got, err)
	}
	requireRetired(t, db, r)
	if calls != 1 {
		t.Fatalf("reader called %d times", calls)
	}
}

func TestToolReadDenialStopsAttempt(t *testing.T) {
	for _, denial := range []error{errs.Forbidden("field_not_readable", "private"), runNotFound()} {
		db, s, _, r, x := runningReportFixture(t)
		ctx := t.Context()
		sub, err := s.ResolveRunToken(ctx, "demo", x.Token)
		if err != nil {
			t.Fatal(err)
		}
		s = s.WithToolReader(readFunc(func(context.Context, *sql.Tx, authz.Subject, workitemkit.ToolReadInput) (workitemkit.ToolReadResult, error) {
			return workitemkit.ToolReadResult{Record: &workitemkit.ToolRecord{Title: "private"}}, denial
		}))
		result, err := s.ReadTool(ctx, sub, x.Token, workitemkit.ToolReadInput{Tool: "record_read", RecordID: r.RecordID})
		requireRuntimeError(t, err, 403, "access_revoked")
		if result.Record != nil || strings.Contains(err.Error(), "private") {
			t.Fatal("partial response or reason exposed")
		}
		requireRunState(t, s, r, "cancelled", "access_revoked", 1)
		requireRetired(t, db, r)
		requireInvalidRunToken(t, s, "demo", x.Token)
	}
}

func TestToolArguments(t *testing.T) {
	for _, input := range []workitemkit.ToolReadInput{
		{Tool: "record_read", RecordID: runRecordID, Fields: []string{"a", "a"}},
		{Tool: "comment_read", RecordID: runRecordID, Fields: []string{"a"}},
		{Tool: "record_search", RecordID: runRecordID, Query: "SH010"},
		{Tool: "record_search", Query: "  "},
		{Tool: "record_search", Query: "SH010", Limit: 51},
		{Tool: "comment_read", RecordID: runRecordID, Cursor: strings.Repeat("x", 513)},
		{Tool: "record_patch", RecordID: runRecordID},
	} {
		if validRead(input) {
			t.Errorf("accepted %+v", input)
		}
	}
}
