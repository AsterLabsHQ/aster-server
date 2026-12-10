package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossProjectPlanDependencyProjectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "跨项目计划受限分支", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨项目计划读取")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true},
		store.ProjectWorkItemType{ID: "protected-task", Key: "protected-task", Name: "受限任务", IsTask: true, ReadGroupIDs: []string{group.ID}},
	)
	draft, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, config)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project := func(name string) store.Project {
		t.Helper()
		row, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), row.ID, reader.MemberID, "viewer")
		must(t, err)
		return row
	}
	target, predecessor := project("依赖目标"), project("前置项目")
	record := func(projectID, typeID, ownerID, title string) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: typeID, OwnerID: ownerID, Title: title}
		if typeID == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {admin.MemberID}}
		}
		row, err := createRecordForTest(repo, ctx, admin, projectID, input, "")
		must(t, err)
		return row
	}
	targetRoot := record(target.ID, "delivery", "", "目标计划")
	dependent := record(target.ID, "public-task", targetRoot.ID, "后续任务")
	predecessorRoot := record(predecessor.ID, "delivery", "", "前置计划")
	visible := record(predecessor.ID, "public-task", predecessorRoot.ID, "可见前置任务")
	protected := record(predecessor.ID, "protected-task", predecessorRoot.ID, "受限分支")
	hidden := record(predecessor.ID, "public-task", protected.ID, "受限分支下的普通前置任务")
	const visibleEdge, hiddenEdge, nodeEdge = "00000000-0000-4000-8000-000000000001",
		"00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"
	_, err = db.ExecContext(ctx, `INSERT INTO cross_project_plan_dependencies(
		tenant_id,id,target_project_id,target_root_record_id,target_record_id,
		predecessor_project_id,predecessor_root_record_id,predecessor_record_id,predecessor_node_id,kind)
		VALUES ($1,$8,$2,$3,$4,$5,$6,$7,'','finish_to_start'),
			($1,$10,$2,$3,$4,$5,$6,$9,'','finish_to_finish'),
			($1,$11,$2,$3,$4,$5,$6,$6,'intake','finish_to_start')`,
		admin.TenantID, target.ID, targetRoot.ID, dependent.ID, predecessor.ID, predecessorRoot.ID, visible.ID,
		visibleEdge, hidden.ID, hiddenEdge, nodeEdge)
	must(t, err)

	list := func(actor store.Principal, limit int, cursor string) store.CrossProjectPlanDependencyPage {
		t.Helper()
		page, err := store.PlanningForTest(repo).ListCrossProjectPlanDependencies(ctx, actor, target.ID, targetRoot.ID,
			store.CrossProjectPlanDependencyQuery{Limit: limit, Cursor: cursor})
		must(t, err)
		return page
	}
	first := list(reader, 1, "")
	if len(first.Items) != 1 || first.Items[0].ID != visibleEdge || first.NextCursor == "" {
		t.Fatalf("first visible item and lookahead missing: %+v", first)
	}
	page := list(reader, 1, first.NextCursor)
	if len(page.Items) != 1 || page.Items[0].ID != nodeEdge ||
		page.Items[0].Predecessor.ActivityID != "node:"+predecessorRoot.ID+":intake" || page.NextCursor != "" {
		t.Fatalf("hidden ancestor escaped pagination or pinned node was lost: %+v", page)
	}
	for _, edge := range []struct{ id, predecessorRecordID string }{
		{visibleEdge, visible.ID}, {hiddenEdge, hidden.ID}, {nodeEdge, predecessorRoot.ID},
	} {
		var native [4]string
		must(t, db.QueryRowContext(ctx, `SELECT target_root_record_id::text,target_record_id::text,
			predecessor_root_record_id::text,predecessor_record_id::text
			FROM cross_project_plan_dependencies WHERE tenant_id=$1 AND id=$2`, admin.TenantID, edge.id).
			Scan(&native[0], &native[1], &native[2], &native[3]))
		want := [4]string{targetRoot.ID, dependent.ID, predecessorRoot.ID, edge.predecessorRecordID}
		if native != want {
			t.Fatalf("dependency root and activity UUIDs for %s: got %v, want %v", edge.id, native, want)
		}
	}
	reverse, err := store.PlanningForTest(repo).ListCrossProjectPlanDependencies(ctx, reader, predecessor.ID, predecessorRoot.ID, store.CrossProjectPlanDependencyQuery{})
	must(t, err)
	if len(reverse.Items) != 2 || reverse.Items[0] != first.Items[0] || reverse.Items[1] != page.Items[0] {
		t.Fatalf("unexpected independent projection from the predecessor plan: %+v", reverse)
	}
	query := store.CrossProjectPlanDependencyQuery{Cursor: first.NextCursor}
	_, err = store.PlanningForTest(repo).ListCrossProjectPlanDependencies(ctx, reader, predecessor.ID, predecessorRoot.ID, query)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = store.PlanningForTest(repo).ListCrossProjectPlanDependencies(ctx, admin, target.ID, targetRoot.ID, query)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), predecessor.ID, reader.MemberID))
	if after := list(reader, 1, first.NextCursor); len(after.Items) != 0 || after.NextCursor != "" {
		t.Fatalf("project membership revocation exposed an edge or page hint: %+v", after)
	}
	if ownerPage := list(admin, 0, ""); len(ownerPage.Items) != 3 || ownerPage.Items[1].ID != hiddenEdge {
		t.Fatalf("administrator lost an authorized edge: %+v", ownerPage)
	}

	credential := installLinkTestApplication(t, repo, admin, target, "跨项目计划读取应用", "viewer",
		[]string{store.ApplicationScopeWorkItemsRead})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	if appPage := list(app, 1, ""); len(appPage.Items) != 0 || appPage.NextCursor != "" {
		t.Fatalf("unilateral installation received cross-project data: %+v", appPage)
	}
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, predecessor.ID, "viewer")
	must(t, err)
	appPage := list(app, 0, "")
	if len(appPage.Items) != 2 || appPage.Items[0].ID != visibleEdge || appPage.Items[1].ID != nodeEdge {
		t.Fatalf("application bilateral projection escaped a visibility scope: %+v", appPage)
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, predecessor.ID))
	if appPage = list(app, 1, ""); len(appPage.Items) != 0 || appPage.NextCursor != "" {
		t.Fatalf("revoked application grant exposed an edge or page hint: %+v", appPage)
	}
}
