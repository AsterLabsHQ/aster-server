package workitem_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordBatchGroupProjectsOnlyAcceptedItemsOnPostgres(t *testing.T) {
	ctx := t.Context()
	f := newBatchUpdateFixture(t)
	items := []workitemmodel.WorkItemBatchItem{f.create(t, "story"), f.create(t, "story"), f.create(t, "bug")}
	items[1].Revision = workitemmodel.WorkItemRevision(strings.Repeat("0", 64))
	rejected := []string{items[1].ID}
	before := f.snapshot(t, rejected)
	job, err := f.WorkItems.CreateRecordBatch(ctx, f.actor, f.project, workitemmodel.RecordBatchInput{
		Action: workitemmodel.RecordBatchUpdate, ExpectedConfigRevision: f.revision, Items: items,
		RecordBatchChanges: workitemmodel.RecordBatchChanges{Values: map[string]workitemmodel.RecordBatchFieldChange{
			"notes": {Set: json.RawMessage(`"新备注"`)}, "launch": {Set: json.RawMessage(`"2030-02-03"`)},
			"labels": {Add: []string{"blue", "green"}, Remove: []string{"red"}},
		}, AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Add: []string{"zhou"}}, SprintID: workitemmodel.RecordBatchSprint{Clear: true}},
	})
	mustWI(t, err)
	var stored bool
	mustWI(t, f.DB().QueryRowContext(ctx, `SELECT changes->'sprintId'='null'::jsonb AND changes#>>'{values,notes,set}'='新备注'
		AND changes#>'{values,labels,add}'='["blue","green"]'::jsonb AND changes#>'{assigneeIds,add}'='["zhou"]'::jsonb
		FROM record_batches WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, f.actor.TenantID(), f.project, job.ID).Scan(&stored))
	if !stored {
		t.Fatal("stored job lost explicit operations")
	}
	statements, err := f.trace.Capture(func() error {
		_, err := f.WorkItems.RunNextRecordBatch(ctx)
		return err
	})
	mustWI(t, err)
	done, err := f.WorkItems.RecordBatch(ctx, f.actor, f.project, job.ID)
	mustWI(t, err)
	if done.Status != workitemmodel.RecordBatchCompleted || done.ChangedItems != 2 || done.RejectedItems != 1 || f.snapshot(t, rejected) != before {
		t.Fatalf("unexpected partial update: %+v", done)
	}
	for _, i := range []int{0, 2} {
		after, err := f.WorkItems.Record(ctx, f.actor, f.project, items[i].ID)
		mustWI(t, err)
		var labels []string
		mustWI(t, json.Unmarshal(after.Values["labels"], &labels))
		if !slices.Equal(after.AssigneeIDs, []string{"zhou"}) || !slices.Equal(labels, []string{"blue", "green"}) || after.SprintID != "" {
			t.Fatalf("worker did not resolve stored operations for %s", after.ID)
		}
	}
	var dates, texts int
	for _, statement := range statements {
		if strings.Contains(statement.SQL, "INSERT INTO automation_record_date_values") {
			dates++
		}
		if strings.Contains(statement.SQL, "INSERT INTO search_documents") {
			texts++
		}
	}
	if dates != 1 || texts != 1 {
		t.Fatalf("one group ran %d date inserts and %d search writes", dates, texts)
	}
	var projected int
	mustWI(t, f.DB().QueryRowContext(ctx, `SELECT count(*) FROM automation_record_date_values d
		JOIN search_documents s ON (s.tenant_id,s.project_id,s.object_id)=(d.tenant_id,d.project_id,d.record_id::text)
		WHERE (d.tenant_id,d.project_id,d.field_id,d.value_date)=($1,$2,'launch','2030-02-03')
		  AND (s.object_kind,s.fragment_kind,s.fragment_id,s.content)=('work_item','description','notes','新备注')`,
		f.actor.TenantID(), f.project).Scan(&projected))
	if projected != 2 {
		t.Fatalf("the group committed %d matching dates and search texts, want 2", projected)
	}
}

func TestMemberHandoverDisabledOwnerOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := workitemmodel.Actor{Subject: personalSub(t, schema.DemoTenantID, schema.DemoMemberID)}
	source := workitemmodel.Actor{Subject: personalSub(t, admin.TenantID(), "zhou")}
	manager := configmodel.Actor{Subject: admin.Subject}
	space, err := world.Definition.CreateSpace(ctx, manager, "交接空间")
	mustWI(t, err)
	def := projectfixture.BatchWorkflowMigrationDefinition()
	nodes := def.Workflows[0].NodeFlow.Nodes
	nodes[0].AssigneeMode, nodes[0].RoleIDs = workitemmodel.NodeAssigneeModeDirect, nil
	nodes[1].AssigneeMode = workitemmodel.NodeAssigneeModeRoleScope
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, manager,
		configmodel.CreateProjectInput{Name: "交接项目", SpaceID: space.ID}, def)
	mustWI(t, err)
	for _, id := range []string{"zhou", "chen"} {
		_, err := world.Definition.SetProjectMember(ctx, manager, project.ID, id, "editor")
		mustWI(t, err)
	}
	item, err := world.WorkItems.CreateWorkItem(ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "交付工作", AssigneeIDs: []string{"zhou", "chen", admin.MemberID()},
		RoleAssignments: map[string][]string{"lead": {admin.MemberID()}, "qa": {"zhou"}},
	}, "")
	mustWI(t, err)
	assign := func(index int) {
		t.Helper()
		flow, err := world.Nodes.RecordNodeFlow(ctx, admin, project.ID, item.ID)
		mustWI(t, err)
		node := flow.Nodes[index]
		_, err = world.WorkItems.SetRecordNodeAssignees(ctx, admin, project.ID, item.ID, node.NodeID,
			workitemmodel.SetRecordNodeAssigneesInput{Revision: node.AssigneeRevision, MemberIDs: []string{"zhou"}})
		mustWI(t, err)
	}
	assign(0)
	flow, err := world.Nodes.RecordNodeFlow(ctx, source, project.ID, item.ID)
	mustWI(t, err)
	_, err = world.Nodes.ActOnRecordNode(ctx, source, project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: flow.Nodes[0].ActionRevision, Attempt: flow.Nodes[0].Attempt, Action: "confirm",
	})
	mustWI(t, err)
	assign(1)
	comment, err := world.WorkItems.CreateRecordComment(ctx, source, project.ID, item.ID,
		workitemmodel.CreateRecordCommentInput{Body: "交接前评论"}, "")
	mustWI(t, err)
	_, err = world.Identity.SetTenantMemberActive(ctx, admin.Subject, "handover", "zhou", false)
	mustWI(t, err)
	requireWIErr(t, world.Definition.RemoveProjectMember(ctx, manager, project.ID, "zhou"), http.StatusConflict, "member_has_assignments")

	// The review requires a role which the successor only gets in the full handover.
	input := workitembiz.MemberHandoverInput{MemberID: "zhou", SuccessorID: "chen", Kinds: []string{"nodeOwners"}}
	preview, err := world.WorkItemProjects.PreviewMemberHandover(ctx, admin, project.ID, input)
	mustWI(t, err)
	if preview.BlockedItems != 1 || preview.EligibleItems != 0 || len(preview.Rejections) != 1 || preview.Rejections[0].ID != item.ID {
		t.Fatalf("node scope ignored the required role: %+v", preview)
	}
	input.Kinds = nil
	preview, err = world.WorkItemProjects.PreviewMemberHandover(ctx, admin, project.ID, input)
	mustWI(t, err)
	if preview.AssigneeItems != 1 || preview.RoleItems != 1 || preview.NodeOwnerItems != 1 || preview.SoleActiveNodeItems != 1 ||
		preview.EligibleItems != 1 || preview.BlockedItems != 0 || preview.HiddenItems != 0 || len(preview.PreviewHash) != 64 {
		t.Fatalf("unexpected handover preview: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	batch, err := world.WorkItems.CreateMemberHandover(ctx, admin, project.ID, input)
	mustWI(t, err)
	again, err := world.WorkItems.CreateMemberHandover(ctx, admin, project.ID, input)
	mustWI(t, err)
	if batch.ID != again.ID || !batch.Handover || batch.Action != workitemmodel.RecordBatchUpdate || batch.TotalItems != 1 {
		t.Fatalf("unexpected handover replay: %+v, %+v", batch, again)
	}

	// Fail the last write to exercise rollback of the earlier assignments and events.
	before, err := world.WorkItems.Record(ctx, admin, project.ID, item.ID)
	mustWI(t, err)
	execWI(t, db, `ALTER TABLE record_node_assignees ADD CONSTRAINT reject_handover CHECK (member_id <> 'chen') NOT VALID`)
	_, err = world.WorkItems.RunNextRecordBatch(ctx)
	execWI(t, db, `ALTER TABLE record_node_assignees DROP CONSTRAINT reject_handover`)
	if err == nil || !strings.Contains(err.Error(), "reject_handover") {
		t.Fatalf("expected the node assignment to fail: %v", err)
	}
	rolledBack, err := world.WorkItems.Record(ctx, admin, project.ID, item.ID)
	mustWI(t, err)
	if rolledBack.Revision != before.Revision || !slices.Equal(rolledBack.AssigneeIDs, before.AssigneeIDs) ||
		!slices.Equal(rolledBack.RoleAssignments["qa"], []string{"zhou"}) {
		t.Fatalf("partial handover: %+v", rolledBack)
	}
	execWI(t, db, `UPDATE background_job_leases SET available_at=now() WHERE queue_kind='record_batch' AND job_key=$1`, batch.ID)
	_, err = world.WorkItems.RunNextRecordBatch(ctx)
	mustWI(t, err)
	done, err := world.WorkItems.RecordBatch(ctx, admin, project.ID, batch.ID)
	mustWI(t, err)
	after, err := world.WorkItems.Record(ctx, admin, project.ID, item.ID)
	mustWI(t, err)
	if done.Status != workitemmodel.RecordBatchCompleted || done.ChangedItems != 1 || done.RejectedItems != 0 ||
		!slices.Equal(after.AssigneeIDs, []string{"chen", admin.MemberID()}) || !slices.Equal(after.RoleAssignments["qa"], []string{"chen"}) ||
		!slices.Equal(after.RoleAssignments["lead"], []string{admin.MemberID()}) {
		t.Fatalf("unexpected handover: %+v, %+v", done, after)
	}
	var intake, review string
	mustWI(t, db.QueryRowContext(ctx, `SELECT string_agg(member_id,',') FILTER (WHERE node_id='intake'), string_agg(member_id,',') FILTER (WHERE node_id='review')
		FROM record_node_assignees WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, admin.TenantID(), project.ID, item.ID).Scan(&intake, &review))
	if intake != "zhou" || review != "chen" {
		t.Fatalf("completed and active owners = %q and %q", intake, review)
	}
	var commentAuthor string
	mustWI(t, db.QueryRowContext(ctx, `SELECT author_member_id FROM record_comments
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4)`, admin.TenantID(), project.ID, item.ID, comment.ID).Scan(&commentAuthor))
	if commentAuthor != "zhou" {
		t.Fatalf("comment author changed to %q", commentAuthor)
	}
	var events, kinds int
	mustWI(t, db.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT a.event_type) FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.actor_member_id,a.resource_id,a.request_id)=($1,$2,$3,$4,$5)
		AND a.event_type IN ('work_item.assignees_changed','work_item.roles_changed','work_item.node_assignees_changed')`,
		admin.TenantID(), project.ID, admin.MemberID(), item.ID, batch.ID).Scan(&events, &kinds))
	if events != 3 || kinds != 3 {
		t.Fatalf("expected one event per assignment kind, got %d events of %d kinds", events, kinds)
	}
	members, err := world.Definition.ProjectMembers(ctx, manager, project.ID)
	mustWI(t, err)
	if !slices.ContainsFunc(members, func(m definitionbiz.ProjectMember) bool { return m.ID == "zhou" && m.Disabled }) {
		t.Fatal("handover changed the source membership")
	}
	mustWI(t, world.Definition.RemoveProjectMember(ctx, manager, project.ID, "zhou"))
}

func TestMemberHandoverPreviewAndRejectionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	f := newBatchUpdateFixture(t)
	create := func(kind string) workitemmodel.Record {
		t.Helper()
		item, err := f.WorkItems.CreateWorkItem(ctx, f.actor, f.project, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: "待交接", AssigneeIDs: []string{"zhou"},
		}, "")
		mustWI(t, err)
		return item
	}
	accepted, changed, other := create("story"), create("story"), create("bug")
	frozen, terminated, archived := create("story"), create("story"), create("story")
	input := workitembiz.MemberHandoverInput{
		MemberID: "zhou", SuccessorID: f.actor.MemberID(), Kinds: []string{"assignee"}, TypeIDs: []string{"story"},
	}
	old, err := f.WorkItemProjects.PreviewMemberHandover(ctx, f.actor, f.project, input)
	mustWI(t, err)
	if old.AssigneeItems != 5 || old.EligibleItems != 5 {
		t.Fatalf("preview crossed the type filter: %+v", old)
	}
	_, err = f.WorkItems.FreezeRecord(ctx, f.actor, f.project, frozen.ID, workitemmodel.FreezeRecordInput{Revision: frozen.WorkItemRevision})
	mustWI(t, err)
	_, err = f.WorkItems.TerminateRecord(ctx, f.actor, f.project, terminated.ID, workitemmodel.TerminateRecordInput{Revision: terminated.WorkItemRevision})
	mustWI(t, err)
	_, err = f.WorkItems.SetRecordArchived(ctx, f.actor, f.project, archived.ID, archived.WorkItemRevision, true)
	mustWI(t, err)
	preview, err := f.WorkItemProjects.PreviewMemberHandover(ctx, f.actor, f.project, input)
	mustWI(t, err)
	if preview.BlockedItems != 3 || len(preview.Rejections) != 3 || preview.EligibleItems != 2 || preview.PreviewHash == old.PreviewHash {
		t.Fatalf("unexpected lifecycle preview: %+v", preview)
	}
	reasons := make(map[string]string)
	for _, rejection := range preview.Rejections {
		if rejection.Message == "" {
			t.Errorf("no reason for %s", rejection.ID)
		}
		reasons[rejection.ID] = rejection.Code
	}
	if reasons[frozen.ID] == "" || reasons[terminated.ID] == "" || reasons[archived.ID] == "" {
		t.Fatalf("missing blocked work item: %v", reasons)
	}
	input.PreviewHash = old.PreviewHash
	_, err = f.WorkItems.CreateMemberHandover(ctx, f.actor, f.project, input)
	requireWIErr(t, err, http.StatusConflict, "invalid_handover_preview")
	input.PreviewHash = preview.PreviewHash
	batch, err := f.WorkItems.CreateMemberHandover(ctx, f.actor, f.project, input)
	mustWI(t, err)
	_, err = f.WorkItems.FreezeRecord(ctx, f.actor, f.project, changed.ID, workitemmodel.FreezeRecordInput{Revision: changed.WorkItemRevision})
	mustWI(t, err)
	protected := []string{other.ID, changed.ID, frozen.ID, terminated.ID, archived.ID}
	before := f.snapshot(t, protected)
	_, err = f.WorkItems.RunNextRecordBatch(ctx)
	mustWI(t, err)
	done, err := f.WorkItems.RecordBatch(ctx, f.actor, f.project, batch.ID)
	mustWI(t, err)
	rejected, err := f.WorkItems.RecordBatchRejections(ctx, f.actor, f.project, batch.ID)
	mustWI(t, err)
	item, err := f.WorkItems.Record(ctx, f.actor, f.project, accepted.ID)
	mustWI(t, err)
	if done.Status != workitemmodel.RecordBatchCompleted || done.ChangedItems != 1 || done.RejectedItems != 1 ||
		len(rejected.Items) != 1 || rejected.Items[0].ID != changed.ID || rejected.Items[0].Code == "" ||
		!slices.Equal(item.AssigneeIDs, []string{f.actor.MemberID()}) || f.snapshot(t, protected) != before {
		t.Fatalf("unexpected changes or rejections: %+v, %+v, %v", done, rejected, item.AssigneeIDs)
	}
}

func TestMemberHandoverAuthorityAndCancellationOnPostgres(t *testing.T) {
	ctx := t.Context()
	f := newBatchUpdateFixture(t)
	tenant := f.actor.TenantID()
	_, err := f.Definition.SetProjectMember(ctx, configmodel.Actor{Subject: f.actor.Subject}, f.project, "chen", "editor")
	mustWI(t, err)
	execWI(t, f.DB(), `INSERT INTO tenant_members (tenant_id,id,kind,name) VALUES ($1,'robot','agent','助手')`, tenant)
	execWI(t, f.DB(), `INSERT INTO project_members (tenant_id,project_id,member_id,role) VALUES ($1,$2,'robot','admin')`, tenant, f.project)
	item, err := f.WorkItems.CreateWorkItem(ctx, f.actor, f.project, workitemmodel.CreateWorkItemInput{
		TypeID: "story", Title: "待交接", AssigneeIDs: []string{"zhou"},
	}, "")
	mustWI(t, err)
	input := workitembiz.MemberHandoverInput{MemberID: "zhou", SuccessorID: "chen"}
	preview, err := f.WorkItemProjects.PreviewMemberHandover(ctx, f.actor, f.project, input)
	mustWI(t, err)
	installation, err := authz.NewInstallationSubject(tenant, "app", "installation")
	mustWI(t, err)
	delegated, err := authz.NewDelegatedSubject(installation, f.actor.Subject)
	mustWI(t, err)
	for name, subject := range map[string]authz.Subject{
		"editor": personalSub(t, tenant, "zhou"), "foreign": personalSub(t, "other", f.actor.MemberID()),
		"agent": personalSub(t, tenant, "robot"), "installation": installation, "delegated": delegated,
	} {
		t.Run(name, func(t *testing.T) {
			actor := workitemmodel.Actor{Subject: subject}
			if _, err := f.WorkItemProjects.PreviewMemberHandover(ctx, actor, f.project, input); err == nil {
				t.Fatal("unauthorized handover preview")
			}
			apply := input
			apply.PreviewHash = preview.PreviewHash
			if _, err := f.WorkItems.CreateMemberHandover(ctx, actor, f.project, apply); err == nil {
				t.Fatal("unauthorized handover queued")
			}
		})
	}
	for _, invalid := range []workitembiz.MemberHandoverInput{
		{MemberID: "robot", SuccessorID: "chen"},
		{MemberID: "zhou", SuccessorID: "robot"},
		{MemberID: "zhou", SuccessorID: "lin"},
	} {
		if _, err := f.WorkItemProjects.PreviewMemberHandover(ctx, f.actor, f.project, invalid); err == nil {
			t.Fatalf("invalid member accepted: %+v", invalid)
		}
	}
	input.PreviewHash = preview.PreviewHash
	batch, err := f.WorkItems.CreateMemberHandover(ctx, f.actor, f.project, input)
	mustWI(t, err)
	canceled, err := f.WorkItems.CancelRecordBatch(ctx, f.actor, f.project, batch.ID)
	mustWI(t, err)
	if worked, err := f.WorkItems.RunNextRecordBatch(ctx); err != nil || worked || canceled.Status != workitemmodel.RecordBatchCanceled {
		t.Fatalf("canceled handover ran: %+v, %v", canceled, err)
	}

	// A successor can lose access while the job waits.
	input.Kinds, input.PreviewHash = []string{"assignee"}, ""
	preview, err = f.WorkItemProjects.PreviewMemberHandover(ctx, f.actor, f.project, input)
	mustWI(t, err)
	input.PreviewHash = preview.PreviewHash
	batch, err = f.WorkItems.CreateMemberHandover(ctx, f.actor, f.project, input)
	mustWI(t, err)
	_, err = f.Identity.SetTenantMemberActive(ctx, f.actor.Subject, "handover", "chen", false)
	mustWI(t, err)
	if worked, err := f.WorkItems.RunNextRecordBatch(ctx); err != nil || !worked {
		t.Fatalf("worker did not settle revoked handover: %v", err)
	}
	done, err := f.WorkItems.RecordBatch(ctx, f.actor, f.project, batch.ID)
	mustWI(t, err)
	current, err := f.WorkItems.Record(ctx, f.actor, f.project, item.ID)
	mustWI(t, err)
	if done.ChangedItems != 0 || done.FinishedAt == nil || done.ErrorCode == "" && done.RejectedItems != 1 ||
		!slices.Equal(current.AssigneeIDs, []string{"zhou"}) || current.Revision != item.Revision {
		t.Fatalf("revoked handover changed assignments: %+v, %+v", done, current)
	}
}

func TestMemberHandoverViewerSuccessorAndDemotionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := workitemmodel.Actor{Subject: personalSub(t, schema.DemoTenantID, schema.DemoMemberID)}
	chen := workitemmodel.Actor{Subject: personalSub(t, admin.TenantID(), "chen")}
	manager := configmodel.Actor{Subject: admin.Subject}
	space, err := world.Definition.CreateSpace(ctx, manager, "交接权限空间")
	mustWI(t, err)
	def := projectfixture.BatchWorkflowMigrationDefinition()
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, manager,
		configmodel.CreateProjectInput{Name: "交接权限项目", SpaceID: space.ID}, def)
	mustWI(t, err)
	_, err = world.Definition.SetProjectMember(ctx, manager, project.ID, "zhou", "editor")
	mustWI(t, err)
	_, err = world.Definition.SetProjectMember(ctx, manager, project.ID, "lin", "viewer")
	mustWI(t, err)
	_, err = world.Definition.SetProjectMember(ctx, manager, project.ID, "chen", "admin")
	mustWI(t, err)
	item, err := world.WorkItems.CreateWorkItem(ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "角色联动交接", AssigneeIDs: []string{"zhou"},
		RoleAssignments: map[string][]string{"lead": {"zhou"}, "qa": {"zhou"}},
	}, "")
	mustWI(t, err)

	// A viewer cannot take a role linked to an unfinished node, so submitting is rejected as empty.
	roleInput := workitembiz.MemberHandoverInput{MemberID: "zhou", SuccessorID: "lin", Kinds: []string{"roles"}}
	rolePreview, err := world.WorkItemProjects.PreviewMemberHandover(ctx, admin, project.ID, roleInput)
	mustWI(t, err)
	if rolePreview.RoleItems != 1 || rolePreview.SoleActiveNodeItems != 1 || rolePreview.BlockedItems != 1 ||
		rolePreview.EligibleItems != 0 || len(rolePreview.Rejections) != 1 || rolePreview.Rejections[0].Code != "handover_role_forbidden" {
		t.Fatalf("viewer role-linked preview: %+v", rolePreview)
	}
	roleInput.PreviewHash = rolePreview.PreviewHash
	_, err = world.WorkItems.CreateMemberHandover(ctx, admin, project.ID, roleInput)
	requireWIErr(t, err, http.StatusConflict, "handover_empty")

	// Plain assignees may still be handed over to an active viewer.
	assigneeInput := workitembiz.MemberHandoverInput{MemberID: "zhou", SuccessorID: "lin", Kinds: []string{"assignee"}}
	assigneePreview, err := world.WorkItemProjects.PreviewMemberHandover(ctx, admin, project.ID, assigneeInput)
	mustWI(t, err)
	if assigneePreview.AssigneeItems != 1 || assigneePreview.EligibleItems != 1 || assigneePreview.BlockedItems != 0 {
		t.Fatalf("viewer assignee preview: %+v", assigneePreview)
	}

	// Demoting the submitting administrator stops execution and hides rejections.
	chenInput := workitembiz.MemberHandoverInput{MemberID: "zhou", SuccessorID: admin.MemberID(), Kinds: []string{"assignee"}}
	chenPreview, err := world.WorkItemProjects.PreviewMemberHandover(ctx, chen, project.ID, chenInput)
	mustWI(t, err)
	chenInput.PreviewHash = chenPreview.PreviewHash
	batch, err := world.WorkItems.CreateMemberHandover(ctx, chen, project.ID, chenInput)
	mustWI(t, err)
	_, err = world.Definition.SetProjectMember(ctx, manager, project.ID, "chen", "editor")
	mustWI(t, err)
	if worked, err := world.WorkItems.RunNextRecordBatch(ctx); err != nil || !worked {
		t.Fatalf("worker did not settle demoted handover: %v", err)
	}
	done, err := world.WorkItems.RecordBatch(ctx, chen, project.ID, batch.ID)
	mustWI(t, err)
	if done.Status != workitemmodel.RecordBatchFailed || done.ErrorCode != "project_admin_required" || done.ChangedItems != 0 {
		t.Fatalf("demoted handover batch = %+v", done)
	}
	_, err = world.WorkItems.RecordBatchRejections(ctx, chen, project.ID, batch.ID)
	requireWIErr(t, err, http.StatusForbidden, "project_admin_required")
	after, err := world.WorkItems.Record(ctx, admin, project.ID, item.ID)
	mustWI(t, err)
	if !slices.Equal(after.AssigneeIDs, []string{"zhou"}) {
		t.Fatalf("demoted handover mutated item: %+v", after.AssigneeIDs)
	}
}
