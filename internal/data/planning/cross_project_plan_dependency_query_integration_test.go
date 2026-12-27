package planning_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossProjectPlanDependencyProjectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "跨项目计划受限分支", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "跨项目计划读取")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "protected-task", Key: "protected-task", Name: "受限任务", IsTask: true, ReadGroupIDs: []string{group.ID}},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project := func(name string) definitionmodel.Project {
		t.Helper()
		row, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), row.ID, reader.MemberID, "viewer")
		must(t, err)
		return row
	}
	target, predecessor := project("依赖目标"), project("前置项目")
	record := func(projectID, typeID, ownerID, title string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: typeID, OwnerID: ownerID, Title: title}
		if typeID == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {admin.MemberID}}
		}
		row, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectID, input, "")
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

	list := func(actor testworld.Actor, limit int, cursor string) planningbiz.CrossProjectPlanDependencyPage {
		t.Helper()
		page, err := repo.Planning.ListCrossProjectPlanDependencies(ctx, planningActor(actor), target.ID, targetRoot.ID,
			planningbiz.CrossProjectPlanDependencyQuery{Limit: limit, Cursor: cursor})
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
	reverse, err := repo.Planning.ListCrossProjectPlanDependencies(ctx, planningActor(reader), predecessor.ID, predecessorRoot.ID, planningbiz.CrossProjectPlanDependencyQuery{})
	must(t, err)
	if len(reverse.Items) != 2 || reverse.Items[0] != first.Items[0] || reverse.Items[1] != page.Items[0] {
		t.Fatalf("unexpected independent projection from the predecessor plan: %+v", reverse)
	}
	query := planningbiz.CrossProjectPlanDependencyQuery{Cursor: first.NextCursor}
	_, err = repo.Planning.ListCrossProjectPlanDependencies(ctx, planningActor(reader), predecessor.ID, predecessorRoot.ID, query)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = repo.Planning.ListCrossProjectPlanDependencies(ctx, planningActor(admin), target.ID, targetRoot.ID, query)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(admin), predecessor.ID, reader.MemberID))
	if after := list(reader, 1, first.NextCursor); len(after.Items) != 0 || after.NextCursor != "" {
		t.Fatalf("project membership revocation exposed an edge or page hint: %+v", after)
	}
	if ownerPage := list(admin, 0, ""); len(ownerPage.Items) != 3 || ownerPage.Items[1].ID != hiddenEdge {
		t.Fatalf("administrator lost an authorized edge: %+v", ownerPage)
	}

	credential := installLinkTestApplication(t, repo, admin, target, "跨项目计划读取应用", "viewer",
		[]string{"work_items:read"})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	if appPage := list(app, 1, ""); len(appPage.Items) != 0 || appPage.NextCursor != "" {
		t.Fatalf("unilateral installation received cross-project data: %+v", appPage)
	}
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, credential.Installation.ID, predecessor.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	appPage := list(app, 0, "")
	if len(appPage.Items) != 2 || appPage.Items[0].ID != visibleEdge || appPage.Items[1].ID != nodeEdge {
		t.Fatalf("application bilateral projection escaped a visibility scope: %+v", appPage)
	}
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, credential.Installation.ID, predecessor.ID))
	if appPage = list(app, 1, ""); len(appPage.Items) != 0 || appPage.NextCursor != "" {
		t.Fatalf("revoked application grant exposed an edge or page hint: %+v", appPage)
	}
}
