package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"testing"

	"github.com/google/uuid"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/agent"
	"ones.local/backend/internal/eventkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/workitemkit"
)

const (
	writeToolAgent = "shot-assistant"
	writeToolShot  = "019b76da-a800-7943-939f-c3f841111e4d" // SH020, todo
)

func startWriteToolRun(t *testing.T, mode string) (*sql.DB, *agent.Service, authz.Subject, agent.Execution) {
	t.Helper()
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	s := api.NewAgentService(platformdb.NewTxManager(db))
	const project = schema.DemoProjectID
	admin := authzWorldResult(authz.NewMemberSubject(schema.DemoTenantID, schema.DemoMemberID)).require(t)
	cmd := agent.Command{Subject: admin, RequestID: "write-tools", IdempotencyKey: "issue"}

	// Both modes have the same role, explicit grants and sole assignment.
	// Only the mode should prevent a consult run from editing the work item.
	authzWorldResult(db.ExecContext(ctx, `INSERT INTO tenant_members(tenant_id,id,kind,name)
		VALUES ('demo',$1,'agent','Shot assistant')`, writeToolAgent)).require(t)
	authzWorldResult(db.ExecContext(ctx, `INSERT INTO project_members(tenant_id,project_id,member_id,role)
		VALUES ('demo',$1,$2,'editor')`, project, writeToolAgent)).require(t)
	authzWorldResult(db.ExecContext(ctx, `INSERT INTO record_assignees(tenant_id,project_id,record_id,member_id)
		VALUES ('demo',$1,$2,$3)`, project, writeToolShot, writeToolAgent)).require(t)
	authzWorldResult(db.ExecContext(ctx, `INSERT INTO tenant_permission_groups(tenant_id,id,name)
		VALUES ('demo','writers','Shot writers')`)).require(t)
	authzWorldResult(db.ExecContext(ctx, `INSERT INTO tenant_permission_group_members(tenant_id,group_id,member_id)
		VALUES ('demo','writers',$1)`, writeToolAgent)).require(t)

	issued := authzWorldResult(s.IssueRuntime(ctx, cmd, agent.IssueInput{Name: "Studio"})).require(t)
	tools := []string{"record_read", "record_patch", "record_transition", "comment_add"}
	cmd.IdempotencyKey = "publish"
	authzWorldResult(s.Publish(ctx, cmd, writeToolAgent, agent.ConfigInput{
		Enabled: true, RuntimeID: issued.ID, Model: "local", Profile: "shot", Instructions: "Review the shot.",
		MCP: agent.MCPConfig{Tools: tools},
	})).require(t)
	cmd.IdempotencyKey = "policy"
	authzWorldResult(s.SetProjectPolicy(ctx, cmd, project, writeToolAgent, agent.ProjectPolicy{
		WriteGroups: map[string][]string{"comment": {"writers"}, "fields": {"writers"}, "transition": {"writers"}},
		Edges:       []workitemkit.ToolEdge{{TypeID: "shot", FlowConfigRevision: 1, FlowKey: "", From: "todo", To: "in_progress"}},
	})).require(t)
	cmd.IdempotencyKey = "start-run"
	run := authzWorldResult(s.StartRun(ctx, cmd, project, writeToolShot, agent.StartRunInput{
		AgentID: writeToolAgent, Mode: mode, Instruction: "Review shot lighting.",
	})).require(t)
	runtime, epoch, err := s.ResolveRuntimeToken(ctx, "demo", issued.Token)
	must(t, err)
	d := agent.RuntimeCommand{Subject: runtime, KeyEpoch: epoch, InstanceID: uuid.NewString(), RequestID: "worker", IdempotencyKey: uuid.NewString()}
	authzWorldResult(s.Register(ctx, d, agent.RegisterInput{
		ProtocolVersion: 1, Profiles: []string{"shot"}, Models: []string{"local"}, Tools: tools,
	})).require(t)
	d.IdempotencyKey = uuid.NewString()
	claim := authzWorldResult(s.Claim(ctx, d, agent.ClaimInput{ClaimKey: d.IdempotencyKey})).require(t)
	if claim == nil || claim.RunID != run.ID {
		t.Fatal("expected to claim the manual run")
	}
	d.IdempotencyKey = uuid.NewString()
	x := authzWorldResult(s.Start(ctx, d, claim.AttemptRef, agent.StartInput{ConfigDigest: claim.ConfigDigest})).require(t)
	principal := authzWorldResult(s.ResolveRunToken(ctx, "demo", x.Token)).require(t)
	return db, s, principal, x
}

// Exercise the savepoint with a real audited change followed by a late
// permission failure, as can occur during the post-write audience check.
type deniedAfterWrite struct {
	agent.ToolWriter
	wrote bool
}

func (w *deniedAfterWrite) WriteToolTx(ctx context.Context, tx *sql.Tx, sub authz.Subject, request, record string,
	edges []workitemkit.ToolEdge, in workitemkit.ToolWriteInput,
) error {
	if err := w.ToolWriter.WriteToolTx(ctx, tx, sub, request, record, edges, in); err != nil {
		return err
	}
	w.wrote = true
	return errs.Forbidden("post_write_visibility", "denied")
}

func TestAgentWriteLateDenialOnPostgres(t *testing.T) {
	ctx := t.Context()
	db, s, sub, x := startWriteToolRun(t, "execute")
	hooks := crossspacekit.Hooks{OnProjectEvent: func(context.Context, *sql.Tx, crossspacekit.Event, json.RawMessage, []crossspacekit.EventFieldChange) error {
		t.Error("delegated event reached cross-space hook")
		return nil
	}}
	ctx = crossspacekit.WithHooks(ctx, hooks)
	writer := &deniedAfterWrite{ToolWriter: api.NewWorkItemService(platformdb.NewTxManager(db), hooks)}
	result, err := s.WithToolWriter(writer).WriteTool(ctx, sub, x.Token, "denied", workitemkit.ToolWriteInput{
		Tool: "comment_add", Body: "must roll back",
	})
	requireDomainError(t, err, 403, "access_revoked")
	if !writer.wrote || result != (agent.ActionResult{}) {
		t.Fatal("late denial did not run or returned a partial result")
	}
	var clean bool
	must(t, db.QueryRowContext(ctx, `SELECT
		NOT EXISTS (SELECT FROM record_comments WHERE body='must roll back')
		AND NOT EXISTS (SELECT FROM agent_audits WHERE event_id IS NOT NULL)
		AND NOT EXISTS (SELECT FROM audit_events WHERE actor_member_id=$1)
		AND NOT EXISTS (SELECT FROM agent_receipts WHERE operation='comment_add')
		AND EXISTS (SELECT FROM agent_runs WHERE id=$2 AND status='cancelled' AND reason='access_revoked')`,
		writeToolAgent, x.RunID).Scan(&clean))
	if !clean {
		t.Fatal("late denial should commit only revocation")
	}
	_, err = s.ResolveRunToken(ctx, "demo", x.Token)
	requireDomainError(t, err, 401, errs.CodeUnauthenticated)
}

func TestAgentWriteToolsOnPostgres(t *testing.T) {
	for _, mode := range []string{"consult", "execute"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			db, s, sub, x := startWriteToolRun(t, mode)
			read := func() *workitemkit.ToolRecord {
				t.Helper()
				result := authzWorldResult(s.ReadTool(ctx, sub, x.Token, workitemkit.ToolReadInput{
					Tool: "record_read", RecordID: writeToolShot, Fields: []string{"shot_frames"},
				})).require(t)
				if result.Record == nil || result.Record.WorkItemRevision == "" {
					t.Fatal("record revision missing")
				}
				return result.Record
			}
			first := read()
			patch := workitemkit.ToolWriteInput{Tool: "record_patch", WorkItemRevision: first.WorkItemRevision,
				Values: map[string]json.RawMessage{"shot_frames": json.RawMessage("120")}}
			transition := workitemkit.ToolWriteInput{Tool: "record_transition", WorkItemRevision: first.WorkItemRevision, To: "in_progress"}
			if mode == "consult" {
				for _, input := range []workitemkit.ToolWriteInput{patch, transition} {
					_, err := s.WriteTool(ctx, sub, x.Token, input.Tool, input)
					requireDomainError(t, err, 403, "tool_forbidden")
				}
				if got := read(); got.WorkItemRevision != first.WorkItemRevision || got.Status != "todo" {
					t.Fatal("consult changed the record")
				}
			} else {
				change := authzWorldResult(s.WriteTool(ctx, sub, x.Token, "edit", patch)).require(t)
				if replay := authzWorldResult(s.WriteTool(ctx, sub, x.Token, "edit", patch)).require(t); change.EventID == "" || replay != change {
					t.Fatal("patch receipt not stable")
				}
				updated := read()
				if string(updated.Values["shot_frames"]) != "120" || updated.WorkItemRevision == first.WorkItemRevision {
					t.Fatal("field write not visible")
				}
				patch.WorkItemRevision = updated.WorkItemRevision
				_, err := s.WriteTool(ctx, sub, x.Token, "no-change", patch)
				requireDomainError(t, err, 422, "no_changes")
				transition.WorkItemRevision = updated.WorkItemRevision
				sent := authzWorldResult(s.WriteTool(ctx, sub, x.Token, "submit", transition)).require(t)
				if replay := authzWorldResult(s.WriteTool(ctx, sub, x.Token, "submit", transition)).require(t); sent.EventID == "" || replay != sent || read().Status != "in_progress" {
					t.Fatal("approved transition did not apply exactly once")
				}
				var audits, activities, eligible int
				must(t, db.QueryRowContext(ctx, `SELECT
					(SELECT count(*) FROM agent_audits a JOIN audit_events audit ON audit.id=a.event_id
						WHERE a.target->>'runId'=$1::text AND audit.resource_id=$2
						AND ((a.event_id=$3 AND audit.event_type='work_item.updated')
						OR (a.event_id=$4 AND audit.event_type='work_item.status_changed'))),
					(SELECT count(*) FROM agent_run_activities WHERE run_id=$1::uuid AND origin='server'
						AND kind='tool' AND payload->>'tool' IN ('record_patch','record_transition')),
					(SELECT count(*) FROM audit_events audit WHERE audit.id IN ($3,$4) AND `+eventkit.EventOriginSQL+`)`,
					x.RunID, writeToolShot, change.EventID, sent.EventID).Scan(&audits, &activities, &eligible))
				if audits != 2 || activities != 2 || eligible != 0 {
					t.Fatalf("writes after retries and no-op: audits=%d activities=%d automation candidates=%d", audits, activities, eligible)
				}
				return
			}

			comment := workitemkit.ToolWriteInput{Tool: "comment_add", Body: "Review notes @shot-assistant"}
			var writes [2]agent.ActionResult
			var failures [2]error
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range writes {
				wg.Go(func() {
					<-start
					writes[i], failures[i] = s.WriteTool(ctx, sub, x.Token, "comment", comment)
				})
			}
			close(start)
			wg.Wait()
			for _, err := range failures {
				must(t, err)
			}
			result := authzWorldResult(s.WriteTool(ctx, sub, x.Token, "comment", comment)).require(t)
			if result.CommentID == "" || result.EventID == "" || writes[0] != result || writes[1] != result {
				t.Fatal("concurrent calls and retry must share one comment and event")
			}
			changed := comment
			changed.Body = "Different body"
			_, err := s.WriteTool(ctx, sub, x.Token, "comment", changed)
			requireDomainError(t, err, 409, "idempotency_conflict")
			// Exercise the same predicate used by both automation eligibility and
			// execution. An absent audit cannot satisfy the attribution check.
			var comments, audits, activities, eligible, runs int
			err = db.QueryRowContext(ctx, `SELECT
				(SELECT count(*) FROM record_comments WHERE record_id=$1 AND author_member_id=$2),
				(SELECT count(*) FROM agent_audits a JOIN audit_events audit ON audit.id=a.event_id
					JOIN record_comments c ON c.id::text=audit.resource_id
					WHERE a.event_id=$3 AND a.actor_id=$2 AND audit.actor_member_id=$2
					AND audit.event_type='work_item.comment_created' AND c.id=$4 AND c.record_id=$1
					AND a.target->>'representedMemberId'=$5 AND a.target->>'runId'=$6::text
					AND (a.target->>'attempt')::integer=$7 AND a.target->>'recordId'=$1::text),
				(SELECT count(*) FROM agent_run_activities WHERE run_id=$6::uuid AND origin='server'
					AND kind='tool' AND payload->>'tool'='comment_add'),
				(SELECT count(*) FROM audit_events audit WHERE audit.id=$3 AND `+eventkit.EventOriginSQL+`),
				(SELECT count(*) FROM agent_runs WHERE record_id=$1)`,
				writeToolShot, writeToolAgent, result.EventID, result.CommentID, schema.DemoMemberID, x.RunID, x.Attempt).
				Scan(&comments, &audits, &activities, &eligible, &runs)
			must(t, err)
			if comments != 1 || audits != 1 || activities != 1 || eligible != 0 || runs != 1 {
				t.Fatalf("comments=%d audits=%d activities=%d automation candidates=%d runs=%d", comments, audits, activities, eligible, runs)
			}

			authzWorldResult(db.ExecContext(ctx, `DELETE FROM tenant_permission_group_members
				WHERE tenant_id='demo' AND group_id='writers' AND member_id=$1`, writeToolAgent)).require(t)
			_, err = s.WriteTool(ctx, sub, x.Token, "comment", comment)
			requireDomainError(t, err, 403, "access_revoked")
			_, err = s.ResolveRunToken(ctx, "demo", x.Token)
			requireDomainError(t, err, 401, errs.CodeUnauthenticated)
			admin := authzWorldResult(authz.NewMemberSubject("demo", schema.DemoMemberID)).require(t)
			run := authzWorldResult(s.Run(ctx, admin, x.ProjectID, x.RunID)).require(t)
			if run.Status != "cancelled" || run.Reason != "access_revoked" {
				t.Fatalf("revoked run still active: %s / %s", run.Status, run.Reason)
			}
		})
	}
}
