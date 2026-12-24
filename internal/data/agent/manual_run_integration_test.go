package agent

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

const (
	runProjectID = "019b76da-a800-7afb-8cc7-19e3a0ae7724"
	runRecordID  = "019b76da-a800-7e34-a779-9aa59db4f3b1" // SH010
)

func manualRunCommand(t *testing.T, tenant, member string) agentbiz.Command {
	t.Helper()
	subject, err := authz.NewMemberSubject(tenant, member)
	if err != nil {
		t.Fatal(err)
	}
	return agentbiz.Command{Subject: subject, RequestID: "run-request", IdempotencyKey: "delegate-sh010"}
}

func newManualRunFixture(t *testing.T) (*sql.DB, *Service, agentbiz.Command, agentbiz.StartRunInput) {
	t.Helper()
	ctx := t.Context()
	db, s, other, config := newConfigFixture(t)
	// Both organizations have a configured "reviewer". Only demo owns SH010.
	if _, err := s.Publish(ctx, other, "reviewer", config); err != nil {
		t.Fatal(err)
	}
	cmd := manualRunCommand(t, "demo", "producer")
	execRuntimeSQL(t, db, `INSERT INTO tenant_members (tenant_id,id,kind,name)
		VALUES ('demo','reviewer','agent','复核助手')`)
	execRuntimeSQL(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
		VALUES ('demo',$1,'reviewer','editor')`, runProjectID)
	issued, err := s.IssueRuntime(ctx, cmd, agentbiz.IssueInput{Name: "demo-studio"})
	if err != nil {
		t.Fatal(err)
	}
	config.RuntimeID = issued.ID
	if _, err := s.Publish(ctx, cmd, "reviewer", config); err != nil {
		t.Fatal(err)
	}
	return db, s, cmd, agentbiz.StartRunInput{AgentID: "reviewer", Instruction: "核对第一个镜头的连续性"}
}

func requireManualRunCounts(t *testing.T, db *sql.DB, count int) {
	t.Helper()
	var runs, activities int
	err := db.QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM agent_runs), (SELECT count(*) FROM agent_run_activities)`).Scan(&runs, &activities)
	if err != nil || runs != count || activities != count {
		t.Fatalf("got %d runs, %d activities, want %d of each: %v", runs, activities, count, err)
	}
}

func TestManualRunConcurrentReplayOnPostgres(t *testing.T) {
	db, s, cmd, input := newManualRunFixture(t)
	ctx := t.Context()
	type result struct {
		run agentbiz.Run
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 6)
	for range cap(results) {
		go func() {
			<-start
			run, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
			results <- result{run, err}
		}()
	}
	close(start)
	var first agentbiz.Run
	for range cap(results) {
		got := <-results
		run := got.run
		if got.err != nil || !platformid.IsValidUUIDv7(run.ID) || run.Status != "queued" || run.Mode != "consult" ||
			run.TriggerKind != "manual" || run.TriggeredBy != "producer" || run.AgentID != input.AgentID ||
			run.ProjectID != runProjectID || run.RecordID != runRecordID || run.Instruction != input.Instruction ||
			run.ConfigVersion != 1 || run.Revision != 1 || run.LastSeq != 1 || run.Attempt != 0 ||
			run.SourceEventID != "" || run.SourceCommentID != "" || run.EndedAt != nil || run.CreatedAt.IsZero() {
			t.Fatalf("start: %+v, %v", run, got.err)
		}
		if first.ID != "" && run.ID != first.ID {
			t.Fatalf("same source returned distinct runs: %s and %s", first.ID, run.ID)
		}
		first = run
	}
	explicit := input
	explicit.Mode = "consult"
	retry := cmd
	retry.RequestID = "next-request"
	if run, err := s.StartRun(ctx, retry, runProjectID, runRecordID, explicit); err != nil || run.ID != first.ID {
		t.Fatalf("normalized retry: %+v, %v", run, err)
	}
	changed := input
	changed.Instruction += "，并列出矛盾点"
	_, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, changed)
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	requireManualRunCounts(t, db, 1)

	var pinned bool
	err = db.QueryRowContext(ctx, `SELECT r.config_digest=c.digest AND r.runtime_id=c.runtime_id
		AND position($2 in to_jsonb(r)::text)=0 AND position($3 in a.payload::text)=0
		FROM agent_runs r JOIN agent_configs c ON
		(c.tenant_id,c.agent_id,c.version)=(r.tenant_id,r.agent_id,r.config_version)
		JOIN agent_run_activities a ON (a.tenant_id,a.project_id,a.run_id)=(r.tenant_id,r.project_id,r.id)
		WHERE r.id=$1`, first.ID, cmd.IdempotencyKey, input.Instruction).Scan(&pinned)
	if err != nil || !pinned {
		t.Fatalf("lost configuration or persisted raw key or instruction in activity: %v", err)
	}
}

func TestManualRunListAndPrivacyOnPostgres(t *testing.T) {
	db, s, admin, input := newManualRunFixture(t)
	ctx := t.Context()
	editor := manualRunCommand(t, "demo", "zhou")
	create := func(cmd agentbiz.Command, record string) agentbiz.Run {
		t.Helper()
		run, err := s.StartRun(ctx, cmd, runProjectID, record, input)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	first := create(admin, runRecordID)
	second := create(editor, runRecordID)
	repeat := editor
	repeat.IdempotencyKey = "second-pass"
	third := create(repeat, runRecordID)
	create(admin, "019b76da-a800-7943-939f-c3f841111e4d")
	requireManualRunCounts(t, db, 4)
	detail, err := s.Run(ctx, editor.Subject, runProjectID, second.ID)
	if err != nil || detail.Instruction != input.Instruction || detail.TriggeredBy != "zhou" {
		t.Fatalf("own instruction missing: %+v, %v", detail, err)
	}
	detail, err = s.Run(ctx, admin.Subject, runProjectID, second.ID)
	if err != nil || detail.Instruction != "" || detail.TriggeredBy != "zhou" {
		t.Fatalf("administrator reading another member's run: %+v, %v", detail, err)
	}
	agent := manualRunCommand(t, "demo", input.AgentID)
	_, err = s.Run(ctx, agent.Subject, runProjectID, second.ID)
	requireRuntimeError(t, err, 403, "human_member_required")
	otherTenant := manualRunCommand(t, "test-org", "test-admin")
	_, err = s.Run(ctx, otherTenant.Subject, runProjectID, second.ID)
	requireRuntimeError(t, err, 404, "project_not_found")
	want := map[string]bool{first.ID: true, second.ID: true, third.ID: true}
	f := agentbiz.RunFilter{RecordID: runRecordID, AgentID: input.AgentID, Status: "queued", Limit: 2}
	page, err := s.ListRuns(ctx, admin.Subject, runProjectID, f)
	if err != nil || len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatalf("first page: %+v, %v", page, err)
	}
	f.Cursor = page.NextCursor
	last, err := s.ListRuns(ctx, admin.Subject, runProjectID, f)
	if err != nil || len(last.Items) != 1 || last.NextCursor != "" {
		t.Fatalf("last page: %+v, %v", last, err)
	}
	var previous string
	for _, run := range append(page.Items, last.Items...) {
		if !want[run.ID] || (previous != "" && run.ID >= previous) ||
			(run.Instruction != "") != (run.TriggeredBy == "producer") {
			t.Fatalf("unexpected run, ordering, or disclosure: %+v", run)
		}
		delete(want, run.ID)
		previous = run.ID
	}
	page, err = s.ListRuns(ctx, editor.Subject, runProjectID, agentbiz.RunFilter{RecordID: runRecordID, TriggeredBy: "zhou"})
	if err != nil || len(page.Items) != 2 || page.Items[0].TriggeredBy != "zhou" || page.Items[1].TriggeredBy != "zhou" {
		t.Fatalf("initiator filter: %+v, %v", page, err)
	}
	for _, filter := range []agentbiz.RunFilter{{AgentID: "other"}, {Status: "failed"}, {SourceCommentID: runRecordID}} {
		filter.RecordID = runRecordID
		page, err := s.ListRuns(ctx, editor.Subject, runProjectID, filter)
		if err != nil || page.Items == nil || len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("filter %+v: %+v, %v", filter, page, err)
		}
	}
	for _, filter := range []agentbiz.RunFilter{{Cursor: "bad"}, {Status: "unknown"}, {Limit: 201}, {AgentID: strings.Repeat("x", 129)}} {
		filter.RecordID = runRecordID
		_, err := s.ListRuns(ctx, editor.Subject, runProjectID, filter)
		requireRuntimeError(t, err, 400, "invalid_run_query")
	}
}

func TestManualRunExecuteRequiresSoleAgentOnPostgres(t *testing.T) {
	db, s, cmd, input := newManualRunFixture(t)
	ctx := t.Context()
	input.Mode = "execute"
	deny := func() {
		t.Helper()
		_, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
		requireRuntimeError(t, err, 403, "trigger_denied")
		requireManualRunCounts(t, db, 0)
	}
	deny()
	const assign = `INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id)
		VALUES ('demo',$1,$2,$3)`
	execRuntimeSQL(t, db, assign, runProjectID, runRecordID, "zhou")
	deny()
	execRuntimeSQL(t, db, assign, runProjectID, runRecordID, input.AgentID)
	deny()
	execRuntimeSQL(t, db, `DELETE FROM record_assignees
		WHERE tenant_id='demo' AND project_id=$1 AND record_id=$2 AND member_id='zhou'`, runProjectID, runRecordID)
	execRuntimeSQL(t, db, `UPDATE agent_limits SET max_seconds=3600 WHERE tenant_id='demo'`)
	run, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
	if err != nil || run.Status != "queued" || run.Mode != "execute" {
		t.Fatalf("manual execution for sole agent: %+v, %v", run, err)
	}
	var seconds int
	err = db.QueryRowContext(ctx, `SELECT max_seconds FROM agent_runs WHERE id=$1`, run.ID).Scan(&seconds)
	if err != nil || seconds != 3600 {
		t.Fatalf("pinned max_seconds=%d, want 3600: %v", seconds, err)
	}
	input.Mode = "consult"
	_, err = s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	requireManualRunCounts(t, db, 1)
}

func TestManualRunInvalidOrUnauthorizedLeavesNoRunOnPostgres(t *testing.T) {
	db, s, admin, input := newManualRunFixture(t)
	ctx := t.Context()
	for _, invalid := range []agentbiz.StartRunInput{
		{AgentID: input.AgentID, Instruction: " \n"},
		{AgentID: input.AgentID, Instruction: strings.Repeat("测", 2731)},
		{AgentID: input.AgentID, Instruction: "a\x00b"},
		{AgentID: input.AgentID, Instruction: input.Instruction, Mode: "draft"},
	} {
		_, err := s.StartRun(ctx, admin, runProjectID, runRecordID, invalid)
		requireRuntimeError(t, err, 400, "invalid_run_input")
	}
	badCommand := admin
	badCommand.IdempotencyKey = ""
	_, err := s.StartRun(ctx, badCommand, runProjectID, runRecordID, input)
	requireRuntimeError(t, err, 400, "invalid_idempotency_key")
	agent := manualRunCommand(t, "demo", input.AgentID)
	_, err = s.StartRun(ctx, agent, runProjectID, runRecordID, input)
	requireRuntimeError(t, err, 403, "trigger_denied")
	other := manualRunCommand(t, "test-org", "test-admin")
	_, err = s.StartRun(ctx, other, runProjectID, runRecordID, input)
	requireRuntimeError(t, err, 404, "agent_run_not_found")
	_, err = s.StartRun(ctx, admin, "different-project", runRecordID, input)
	requireRuntimeError(t, err, 404, "agent_run_not_found")
	unknown := input
	unknown.AgentID = "unconfigured"
	_, err = s.StartRun(ctx, admin, runProjectID, runRecordID, unknown)
	requireRuntimeError(t, err, 403, "trigger_denied")
	// The administrator sees the record, but the agent has no participant role on it.
	execRuntimeSQL(t, db, `UPDATE entity_types SET visibility='participants'
		WHERE tenant_id='demo' AND project_id=$1 AND id='shot'`, runProjectID)
	_, err = s.StartRun(ctx, admin, runProjectID, runRecordID, input)
	requireRuntimeError(t, err, 403, "trigger_denied")
	requireManualRunCounts(t, db, 0)
}

func TestManualRunReauthorizesReplayAndReadOnPostgres(t *testing.T) {
	db, s, _, input := newManualRunFixture(t)
	ctx := t.Context()
	cmd := manualRunCommand(t, "demo", "zhou")
	run, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
	if err != nil {
		t.Fatal(err)
	}
	denyReplay := func(code int, reason string) {
		t.Helper()
		got, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
		requireRuntimeError(t, err, code, reason)
		if !reflect.DeepEqual(got, agentbiz.Run{}) {
			t.Fatalf("replay disclosed run after revocation: %+v", got)
		}
	}
	const setEnabled = `UPDATE agents SET enabled=$1 WHERE tenant_id='demo' AND agent_id='reviewer'`
	execRuntimeSQL(t, db, setEnabled, false)
	denyReplay(403, "trigger_denied")
	execRuntimeSQL(t, db, setEnabled, true)
	execRuntimeSQL(t, db, `DELETE FROM project_members WHERE tenant_id='demo'
		AND project_id=$1 AND member_id='reviewer'`, runProjectID)
	denyReplay(403, "trigger_denied")
	execRuntimeSQL(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
		VALUES ('demo',$1,'reviewer','editor')`, runProjectID)
	const setRole = `UPDATE project_members SET role=$2 WHERE tenant_id='demo'
		AND project_id=$1 AND member_id='zhou'`
	execRuntimeSQL(t, db, setRole, runProjectID, "viewer")
	denyReplay(403, "trigger_denied")
	detail, err := s.Run(ctx, cmd.Subject, runProjectID, run.ID)
	if err != nil || detail.ID != run.ID || detail.Instruction != input.Instruction {
		t.Fatalf("viewer with record access lost their own history: %+v, %v", detail, err)
	}
	execRuntimeSQL(t, db, setRole, runProjectID, "editor")
	execRuntimeSQL(t, db, `UPDATE entity_types SET visibility='participants'
		WHERE tenant_id='demo' AND project_id=$1 AND id='shot'`, runProjectID)
	denyReplay(404, "agent_run_not_found")
	_, err = s.Run(ctx, cmd.Subject, runProjectID, run.ID)
	requireRuntimeError(t, err, 404, "agent_run_not_found")
	_, err = s.ListRuns(ctx, cmd.Subject, runProjectID, agentbiz.RunFilter{RecordID: runRecordID})
	requireRuntimeError(t, err, 404, "agent_run_not_found")
	_, err = s.Activities(ctx, cmd.Subject, runProjectID, run.ID, 0, 5)
	requireRuntimeError(t, err, 404, "agent_run_not_found")
	requireManualRunCounts(t, db, 1)
}

func TestManualRunPinsVersionAcrossRetriesOnPostgres(t *testing.T) {
	db, s, cmd, input := newManualRunFixture(t)
	ctx := t.Context()
	initial, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
	if err != nil {
		t.Fatal(err)
	}
	configured, err := s.Agent(ctx, cmd.Subject, input.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	next := testConfig()
	next.ExpectedRevision, next.RuntimeID = configured.Revision, configured.RuntimeID
	next.Instructions = "核对场景变化"
	publish := cmd
	publish.IdempotencyKey = "publish-second"
	version, err := s.Publish(ctx, publish, input.AgentID, next)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
	if err != nil || replayed.ID != initial.ID || replayed.ConfigVersion != 1 {
		t.Fatalf("retry replaced pinned version: %+v, %v", replayed, err)
	}
	cmd.IdempotencyKey = "explicit-rerun"
	rerun, err := s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
	if err != nil || rerun.ID == initial.ID || rerun.ConfigVersion != version.Version || version.Version != 2 {
		t.Fatalf("new run did not pin current version: %+v, %v", rerun, err)
	}
	execRuntimeSQL(t, db, `UPDATE agent_runtimes SET expires_at=now()-interval '1 second'
		WHERE tenant_id='demo' AND id=$1`, configured.RuntimeID)
	cmd.IdempotencyKey = "after-expiry"
	_, err = s.StartRun(ctx, cmd, runProjectID, runRecordID, input)
	requireRuntimeError(t, err, 403, "trigger_denied")
	requireManualRunCounts(t, db, 2)
}
