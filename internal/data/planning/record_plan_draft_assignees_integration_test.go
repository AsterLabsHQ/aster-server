package planning_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanDraftAssigneePublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	publisher := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "草稿负责人")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	flow := config.Workflows[0].NodeFlow
	flow.Nodes[0].AssigneeMode, flow.Nodes[0].RoleIDs = workitemmodel.NodeAssigneeModeDirect, nil
	flow.Nodes[1].AssigneeMode = workitemmodel.NodeAssigneeModeRoleScope
	flow.Nodes[4].AssigneeMode, flow.Nodes[4].RoleIDs, flow.Nodes[4].Restricted = workitemmodel.NodeAssigneeModeDirect, nil, true
	flow.PlanDraftPermissions = &configmodel.ProjectPlanDraftPermissions{EditRoleIDs: []string{"developer"}, PublishRoleIDs: []string{"lead"}}
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "plan-task", Key: "plan_task", Name: "计划任务", IsTask: true})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "草稿负责人", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, actor := range []testworld.Actor{editor, publisher} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "交付计划",
		RoleAssignments: map[string][]string{"lead": {publisher.MemberID}, "developer": {editor.MemberID}}}, "")
	must(t, err)
	child, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "plan-task", OwnerID: root.ID, Title: "交付任务"}, "")
	must(t, err)
	intake, build, ship := "node:"+root.ID+":intake", "node:"+root.ID+":build", "node:"+root.ID+":ship"
	childRow := "record:" + child.ID
	row := func(id string) planningbiz.RecordPlanRow {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(editor), project.ID, root.ID)
		must(t, err)
		for _, activity := range plan.Rows {
			if activity.ID == id {
				return activity
			}
		}
		t.Fatalf("missing activity %s", id)
		return planningbiz.RecordPlanRow{}
	}
	if !row(intake).CanEditDraftAssignees || !row(build).CanEditDraftAssignees || !row(childRow).CanEditDraftAssignees ||
		row(ship).CanEditDraftAssignees || row("node:"+root.ID+":quick").CanEditDraftAssignees {
		t.Fatal("draft assignee editing capability ignored an activity's workflow mode or permissions")
	}
	getDraft := func(actor testworld.Actor) planningbiz.RecordPlanDraft {
		t.Helper()
		draft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return draft
	}
	save := func(actor testworld.Actor, revision planningbiz.RecordPlanDraftRevision, changes ...planningbiz.RecordPlanDraftEdit) (planningbiz.RecordPlanDraft, error) {
		t.Helper()
		return repo.Planning.SaveRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{Revision: revision, Changes: changes})
	}
	empty := getDraft(editor)
	_, err = save(editor, empty.Revision, planningbiz.RecordPlanDraftEdit{RowID: build, Assignees: &[]string{publisher.MemberID}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_node_assignee")
	_, err = save(editor, empty.Revision, planningbiz.RecordPlanDraftEdit{RowID: ship, Assignees: &[]string{editor.MemberID}})
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	_, err = save(editor, empty.Revision, planningbiz.RecordPlanDraftEdit{RowID: "node:" + root.ID + ":quick", Assignees: &[]string{editor.MemberID}})
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.WorkItems.SetRecordNodeAssignees(ctx, workItemActor(editor), project.ID, root.ID, "intake", workitemmodel.SetRecordNodeAssigneesInput{
		Revision: unrelatedNodeFixtureRevision, MemberIDs: []string{editor.MemberID},
	})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, child.ID, workitemtx.UpdateRecordTxInput{
		Revision: child.Revision, AssigneeIDs: []string{editor.MemberID},
	})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	staged, err := save(editor, empty.Revision,
		planningbiz.RecordPlanDraftEdit{RowID: intake, Assignees: &[]string{publisher.MemberID, editor.MemberID}},
		planningbiz.RecordPlanDraftEdit{RowID: childRow, Assignees: &[]string{editor.MemberID}})
	must(t, err)
	if staged.Revision == empty.Revision || len(staged.Changes) != 2 || len(row(intake).AssigneeIDs) != 0 || len(row(childRow).AssigneeIDs) != 0 {
		t.Fatalf("staging owner assignments changed live rows: %+v", staged)
	}
	publish := func() {
		t.Helper()
		request := planningbiz.PreviewRecordPlanDraftInput{Revision: getDraft(admin).Revision}
		preview, err := repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, request)
		must(t, err)
		_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, planningbiz.PublishRecordPlanDraftInput{
			PreviewRecordPlanDraftInput: request, PreviewHash: preview.PreviewHash,
		})
		must(t, err)
	}
	_, err = repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(publisher), project.ID, root.ID, planningbiz.PreviewRecordPlanDraftInput{Revision: getDraft(publisher).Revision})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	publish()
	if !slices.Equal(row(intake).AssigneeIDs, []string{editor.MemberID, publisher.MemberID}) ||
		!slices.Equal(row(childRow).AssigneeIDs, []string{editor.MemberID}) {
		t.Fatal("publication did not write node and task owner assignments")
	}
	var nodeEvents, taskEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type = 'work_item.node_assignees_changed'),
		count(*) FILTER (WHERE event_type = 'work_item.assignees_changed') FROM audit_events WHERE (tenant_id, project_id) = ($1,$2)`,
		admin.TenantID, project.ID).Scan(&nodeEvents, &taskEvents))
	if nodeEvents != 1 || taskEvents != 1 {
		t.Fatalf("draft assignee publication bypassed the domain events: node=%d task=%d", nodeEvents, taskEvents)
	}
	head := getDraft(editor)
	_, err = save(editor, head.Revision,
		planningbiz.RecordPlanDraftEdit{RowID: intake, Assignees: &[]string{}},
		planningbiz.RecordPlanDraftEdit{RowID: childRow, Assignees: &[]string{}})
	must(t, err)
	publish()
	if len(row(intake).AssigneeIDs) != 0 || len(row(childRow).AssigneeIDs) != 0 {
		t.Fatal("explicit empty lists must clear both assignment kinds")
	}

	head = getDraft(editor)
	_, err = save(editor, head.Revision, planningbiz.RecordPlanDraftEdit{RowID: build, Assignees: &[]string{editor.MemberID}})
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, root.ID, workitemtx.UpdateRecordTxInput{
		Revision: row(build).RecordRevision,
		RoleAssignments: map[string][]string{
			"lead": {publisher.MemberID}, "developer": {publisher.MemberID},
		},
	})
	must(t, err)
	_, err = repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, planningbiz.PreviewRecordPlanDraftInput{Revision: getDraft(admin).Revision})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_node_assignee")
	hidden := getDraft(editor)
	if hidden.CanEdit || hidden.CanPublish || hidden.CanReset || hidden.Revision == head.Revision ||
		len(hidden.Changes) != 0 || len(row(build).AssigneeIDs) != 0 {
		t.Fatal("draft review must use current role scope and hide staged assignees after authorization changes")
	}
	_, err = repo.Planning.ResetRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, planningbiz.ResetRecordPlanDraftInput{Revision: getDraft(admin).Revision})
	must(t, err)
	cleared := getDraft(editor)
	if cleared.Revision != hidden.Revision || len(cleared.Changes) != 0 || cleared.CanEdit || cleared.CanPublish || cleared.CanReset {
		t.Fatal("discarding a draft hidden from the actor changed the revoked actor's projection")
	}
}
