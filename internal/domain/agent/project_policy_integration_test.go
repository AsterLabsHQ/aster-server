package agent

import (
	"database/sql"
	"reflect"
	"sync"
	"testing"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/workitemkit"
)

func TestAgentProjectPolicyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db, svc, cmd, run := newManualRunFixture(t)
	const project = runProjectID
	admin, agent := cmd.Subject, run.AgentID
	load := func() ProjectPolicy {
		t.Helper()
		p, err := svc.ProjectPolicy(ctx, admin, project, agent)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	empty := ProjectPolicy{WriteGroups: map[string][]string{}, Edges: []workitemkit.ToolEdge{}}
	if got := load(); !reflect.DeepEqual(got, empty) {
		t.Fatalf("default policy: %+v", got)
	}
	editor := manualRunCommand(t, "demo", "zhou")
	_, err := svc.ProjectPolicy(ctx, editor.Subject, project, agent)
	requireRuntimeError(t, err, 403, "project_admin_required")
	_, err = svc.SetProjectPolicy(ctx, editor, project, agent, empty)
	requireRuntimeError(t, err, 403, "project_admin_required")
	_, err = svc.ProjectPolicy(ctx, admin, project, "zhou")
	requireRuntimeError(t, err, 404, "agent_not_found")

	execRuntimeSQL(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ('demo','elsewhere','其他空间')`)
	execRuntimeSQL(t, db, `INSERT INTO tenant_permission_groups(tenant_id,id,name,space_id,active) VALUES
		('demo','comment','评论',NULL,true),('demo','field','字段',NULL,true),('demo','submit','提交',NULL,true),
		('demo','elsewhere','其他','elsewhere',true),('demo','disabled','停用',NULL,false)`)
	execRuntimeSQL(t, db, `INSERT INTO tenant_permission_group_members(tenant_id,group_id,member_id)
		VALUES ('demo','comment',$1),('demo','submit',$1)`, agent)
	edge := workitemkit.ToolEdge{TypeID: "shot", FlowKey: "", FlowConfigRevision: 1, From: "todo", To: "in_progress"}
	policy := ProjectPolicy{
		WriteGroups: map[string][]string{"comment": {"comment"}, "transition": {"submit"}, "fields": {"field"}},
		Edges:       []workitemkit.ToolEdge{edge},
	}
	for _, bad := range []map[string][]string{
		nil, {"field": {"field"}}, {"fields": {}}, {"fields": {"elsewhere"}}, {"fields": {"disabled"}},
		{"fields": {"missing"}}, {"fields": {"field", "field"}}, {"link": {"comment"}},
	} {
		_, err := svc.SetProjectPolicy(ctx, cmd, project, agent, ProjectPolicy{WriteGroups: bad, Edges: policy.Edges})
		requireRuntimeError(t, err, 400, "invalid_agent_policy")
	}
	for _, bad := range [][]workitemkit.ToolEdge{
		nil, {edge, edge}, {{TypeID: "shot", FlowConfigRevision: 1, From: "in_progress", To: "done"}},
		{{TypeID: "shot", FlowConfigRevision: 1, From: "done", To: "in_progress"}},
		{{TypeID: "shot", FlowConfigRevision: 1, From: "in_progress", To: "todo"}},
		{{TypeID: "shot", FlowConfigRevision: 2, From: "todo", To: "in_progress"}},
		{{TypeID: "shot", FlowConfigRevision: 1, FlowKey: "other", From: "todo", To: "in_progress"}},
	} {
		_, err := svc.SetProjectPolicy(ctx, cmd, project, agent, ProjectPolicy{WriteGroups: policy.WriteGroups, Edges: bad})
		requireRuntimeError(t, err, 400, "invalid_agent_policy")
	}
	participant := manualRunCommand(t, "demo", agent).Subject
	subject, err := authz.NewAgentDelegatedSubject(participant, admin, project, runRecordID, 1)
	if err != nil {
		t.Fatal(err)
	}
	check := func(user authz.Subject, name string, form, allow bool) {
		t.Helper()
		var edges []workitemkit.ToolEdge
		err := svc.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			var err error
			edges, err = authorizeToolWrite(ctx, tx, user, name, form)
			return err
		})
		if !allow {
			requireRuntimeError(t, err, 403, "agent_write_forbidden")
		} else if err != nil || !reflect.DeepEqual(edges, policy.Edges) {
			t.Fatalf("%s form=%v: %v (%+v)", name, form, err, edges)
		}
	}
	check(subject, "comment_add", false, false)
	var wg sync.WaitGroup
	saved := policy
	saved.Revision = 1
	for range 2 {
		wg.Go(func() {
			got, err := svc.SetProjectPolicy(ctx, cmd, project, agent, policy)
			if err != nil || !reflect.DeepEqual(got, saved) {
				t.Errorf("concurrent set: %+v, %v", got, err)
			}
		})
	}
	wg.Wait()
	if got := load(); !reflect.DeepEqual(got, saved) {
		t.Fatalf("saved: %+v", got)
	}
	var audits int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM agent_audits WHERE operation='agent.project_policy'
		AND target->>'agentId'=$1 AND target->>'projectId'=$2 AND actor_id='producer'`, agent, project).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audits=%d, err=%v", audits, err)
	}
	_, err = svc.SetProjectPolicy(ctx, cmd, project, agent, empty)
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	change := cmd
	change.IdempotencyKey = "change"
	_, err = svc.SetProjectPolicy(ctx, change, project, agent, empty)
	requireRuntimeError(t, err, 409, "revision_conflict")
	check(admin, "comment_add", false, false)
	check(subject, "unknown", false, false)
	check(subject, "comment_add", false, true)
	check(subject, "record_patch", false, false)
	check(subject, "record_transition", false, true)
	check(subject, "record_transition", true, false)
	execRuntimeSQL(t, db, `INSERT INTO tenant_permission_group_members(tenant_id,group_id,member_id) VALUES ('demo','field',$1)`, agent)
	check(subject, "record_transition", true, true)
	check(subject, "record_patch", false, true)
	execRuntimeSQL(t, db, `UPDATE tenant_permission_groups SET active=false WHERE tenant_id='demo' AND id='field'`)
	check(subject, "record_transition", true, false)
	check(subject, "record_patch", false, false)
	execRuntimeSQL(t, db, `UPDATE tenant_permission_groups SET active=true WHERE tenant_id='demo' AND id='field'`)
	const roleSQL = `UPDATE project_members SET role=$3 WHERE (tenant_id,project_id,member_id)=('demo',$1,$2)`
	execRuntimeSQL(t, db, roleSQL, project, agent, "viewer")
	check(subject, "comment_add", false, false)
	execRuntimeSQL(t, db, roleSQL, project, agent, "editor")
	check(subject, "comment_add", false, false)
	empty.Revision = 1
	if got := load(); !reflect.DeepEqual(got, empty) {
		t.Fatalf("stale grants after re-promotion: %+v", got)
	}
	_, err = svc.SetProjectPolicy(ctx, cmd, project, agent, policy)
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	if _, err := svc.SetProjectPolicy(ctx, change, project, agent, saved); err != nil {
		t.Fatal(err)
	}
	check(subject, "comment_add", false, true)
	change.IdempotencyKey = "revoke"
	empty.Revision = 2
	if _, err := svc.SetProjectPolicy(ctx, change, project, agent, empty); err != nil {
		t.Fatal(err)
	}
	check(subject, "comment_add", false, false)
	check(subject, "record_transition", false, false)
	change.IdempotencyKey = "regrant"
	saved.Revision = 3
	if _, err := svc.SetProjectPolicy(ctx, change, project, agent, saved); err != nil {
		t.Fatal(err)
	}
	check(subject, "comment_add", false, true)
	execRuntimeSQL(t, db, `DELETE FROM project_members WHERE (tenant_id,project_id,member_id)=('demo',$1,$2)`, project, agent)
	execRuntimeSQL(t, db, `INSERT INTO project_members(tenant_id,project_id,member_id,role) VALUES ('demo',$1,$2,'editor')`, project, agent)
	check(subject, "comment_add", false, false)
}

func TestAgentProjectReviewEdge(t *testing.T) {
	edge := workitemkit.ToolEdge{From: "doing", To: "review"}
	flow := workitemkit.RecordFlowSnapshot{
		Statuses: []configmodel.WorkflowStatus{
			{ID: "doing", Category: "in_progress"},
			{ID: "review", Name: "待审", Category: "in_progress"},
		},
		Transitions: []configmodel.ProjectWorkflowTransition{{From: edge.From, To: edge.To}},
	}
	if !workitemkit.ReviewEdge(flow, edge) {
		t.Fatal("explicit review edge denied")
	}
	flow.Statuses[1].ArchiveOnEnter = true
	if workitemkit.ReviewEdge(flow, edge) {
		t.Fatal("archive on enter")
	}
	flow.Statuses[1].ArchiveOnEnter = false
	flow.Statuses[1].Category = "done"
	if workitemkit.ReviewEdge(flow, edge) {
		t.Fatal("closed despite review name")
	}
	flow.Statuses[1].Category = "in_progress"
	flow.NodeFlow = &configmodel.ProjectNodeFlow{}
	if workitemkit.ReviewEdge(flow, edge) {
		t.Fatal("node transition")
	}
	flow.NodeFlow = nil
	flow.Transitions = nil
	if workitemkit.ReviewEdge(flow, edge) {
		t.Fatal("missing transition")
	}
}
