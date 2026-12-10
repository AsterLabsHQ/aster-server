package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanDraftAssigneePublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	publisher := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "草稿负责人")
	must(t, err)
	config := nodeFlowConfiguration()
	flow := config.Workflows[0].NodeFlow
	flow.Nodes[0].AssigneeMode, flow.Nodes[0].RoleIDs = store.NodeAssigneeModeDirect, nil
	flow.Nodes[1].AssigneeMode = store.NodeAssigneeModeRoleScope
	flow.Nodes[4].AssigneeMode, flow.Nodes[4].RoleIDs, flow.Nodes[4].Restricted = store.NodeAssigneeModeDirect, nil, true
	flow.PlanDraftPermissions = &store.ProjectPlanDraftPermissions{EditRoleIDs: []string{"developer"}, PublishRoleIDs: []string{"lead"}}
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "plan-task", Key: "plan_task", Name: "计划任务", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "草稿负责人", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{editor, publisher} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "交付计划",
		RoleAssignments: map[string][]string{"lead": {publisher.MemberID}, "developer": {editor.MemberID}}}, "")
	must(t, err)
	child, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "plan-task", OwnerID: root.ID, Title: "交付任务"}, "")
	must(t, err)
	intake, build, ship := "node:"+root.ID+":intake", "node:"+root.ID+":build", "node:"+root.ID+":ship"
	childRow := "record:" + child.ID
	row := func(id string) store.RecordPlanRow {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, editor, project.ID, root.ID)
		must(t, err)
		for _, activity := range plan.Rows {
			if activity.ID == id {
				return activity
			}
		}
		t.Fatalf("missing activity %s", id)
		return store.RecordPlanRow{}
	}
	if !row(intake).CanEditDraftAssignees || !row(build).CanEditDraftAssignees || !row(childRow).CanEditDraftAssignees ||
		row(ship).CanEditDraftAssignees || row("node:"+root.ID+":quick").CanEditDraftAssignees {
		t.Fatal("draft assignee editing capability ignored an activity's workflow mode or permissions")
	}
	getDraft := func(actor store.Principal) store.RecordPlanDraft {
		t.Helper()
		draft, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, actor, project.ID, root.ID)
		must(t, err)
		return draft
	}
	save := func(actor store.Principal, revision store.RecordPlanDraftRevision, changes ...store.RecordPlanDraftEdit) (store.RecordPlanDraft, error) {
		t.Helper()
		return store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, actor, project.ID, root.ID, store.SaveRecordPlanDraftInput{Revision: revision, Changes: changes})
	}
	empty := getDraft(editor)
	_, err = save(editor, empty.Revision, store.RecordPlanDraftEdit{RowID: build, Assignees: &[]string{publisher.MemberID}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_node_assignee")
	_, err = save(editor, empty.Revision, store.RecordPlanDraftEdit{RowID: ship, Assignees: &[]string{editor.MemberID}})
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	_, err = save(editor, empty.Revision, store.RecordPlanDraftEdit{RowID: "node:" + root.ID + ":quick", Assignees: &[]string{editor.MemberID}})
	requireStatus(t, err, http.StatusForbidden)
	_, err = setWorkItemNodeAssignees(repo, ctx, editor, project.ID, root.ID, "intake", store.SetRecordNodeAssigneesInput{
		Revision: unrelatedNodeFixtureRevision, MemberIDs: []string{editor.MemberID},
	})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	_, err = updateRecordForTest(repo, ctx, editor, project.ID, child.ID, store.UpdateRecordInput{
		Revision: child.Revision, AssigneeIDs: []string{editor.MemberID},
	})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	staged, err := save(editor, empty.Revision,
		store.RecordPlanDraftEdit{RowID: intake, Assignees: &[]string{publisher.MemberID, editor.MemberID}},
		store.RecordPlanDraftEdit{RowID: childRow, Assignees: &[]string{editor.MemberID}})
	must(t, err)
	if staged.Revision == empty.Revision || len(staged.Changes) != 2 || len(row(intake).AssigneeIDs) != 0 || len(row(childRow).AssigneeIDs) != 0 {
		t.Fatalf("staging owner assignments changed live rows: %+v", staged)
	}
	publish := func() {
		t.Helper()
		request := store.PreviewRecordPlanDraftInput{Revision: getDraft(admin).Revision}
		preview, err := store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, admin, project.ID, root.ID, request)
		must(t, err)
		_, err = store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, admin, project.ID, root.ID, store.PublishRecordPlanDraftInput{
			PreviewRecordPlanDraftInput: request, PreviewHash: preview.PreviewHash,
		})
		must(t, err)
	}
	_, err = store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, publisher, project.ID, root.ID, store.PreviewRecordPlanDraftInput{Revision: getDraft(publisher).Revision})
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
		store.RecordPlanDraftEdit{RowID: intake, Assignees: &[]string{}},
		store.RecordPlanDraftEdit{RowID: childRow, Assignees: &[]string{}})
	must(t, err)
	publish()
	if len(row(intake).AssigneeIDs) != 0 || len(row(childRow).AssigneeIDs) != 0 {
		t.Fatal("explicit empty lists must clear both assignment kinds")
	}

	head = getDraft(editor)
	_, err = save(editor, head.Revision, store.RecordPlanDraftEdit{RowID: build, Assignees: &[]string{editor.MemberID}})
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, root.ID, store.UpdateRecordInput{
		Revision: row(build).RecordRevision,
		RoleAssignments: map[string][]string{
			"lead": {publisher.MemberID}, "developer": {publisher.MemberID},
		},
	})
	must(t, err)
	_, err = store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, admin, project.ID, root.ID, store.PreviewRecordPlanDraftInput{Revision: getDraft(admin).Revision})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_node_assignee")
	hidden := getDraft(editor)
	if hidden.CanEdit || hidden.CanPublish || hidden.CanReset || hidden.Revision == head.Revision ||
		len(hidden.Changes) != 0 || len(row(build).AssigneeIDs) != 0 {
		t.Fatal("draft review must use current role scope and hide staged assignees after authorization changes")
	}
	_, err = store.PlanningForTest(repo).ResetRecordPlanDraft(ctx, admin, project.ID, root.ID, store.ResetRecordPlanDraftInput{Revision: getDraft(admin).Revision})
	must(t, err)
	cleared := getDraft(editor)
	if cleared.Revision != hidden.Revision || len(cleared.Changes) != 0 || cleared.CanEdit || cleared.CanPublish || cleared.CanReset {
		t.Fatal("discarding a draft hidden from the actor changed the revoked actor's projection")
	}
}
