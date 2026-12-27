package planning_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanVisibilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "计划查询空间")
	must(t, err)
	configuration := projectfixture.NodeFlowDefinition()
	configuration.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}
	configuration.Types = append(configuration.Types,
		configmodel.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "协作任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, configuration)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "计划查询项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	create := func(typeID, ownerID, title string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: typeID, OwnerID: ownerID, Title: title}
		if typeID == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {admin.MemberID}}
		}
		if title == "可见子任务" {
			input.Schedule = &workitemmodel.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-04"}
			input.AssigneeIDs = []string{viewer.MemberID}
		}
		result, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, input, "")
		must(t, err)
		return result
	}
	root := create("delivery", "", "计划根事项")
	visible := create("public-task", root.ID, "可见子任务")
	visibleNested := create("public-task", visible.ID, "可见后代")
	hidden := create("private-task", root.ID, "受限子任务")
	hiddenNested := create("public-task", hidden.ID, "受限路径后代")
	outside := create("public-task", "", "范围外任务")
	for _, predecessor := range []string{visible.ID, hidden.ID, outside.ID} {
		_, err = db.ExecContext(ctx, `INSERT INTO task_dependencies (tenant_id, project_id, task_id, predecessor_id)
			VALUES ($1,$2,$3,$4)`, admin.TenantID, project.ID, visibleNested.ID, predecessor)
		must(t, err)
	}
	// Adopt a newer node title; historical work items retain their pinned flow
	// and its actual attempts.
	draft := readProjectDefinition(t, repo, admin, project.ID)
	draft.Workflows[0].NodeFlow.Nodes[0].Name = "新版受理"
	newRelease := publishPlanTemplate(t, repo, admin, space.ID, draft)
	_, err = adoptPlanDefinition(ctx, repo, admin, project.ID, 1, *newRelease.Definition)
	must(t, err)
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(viewer), project.ID, root.ID)
	must(t, err)
	if plan.RecordID != root.ID || plan.RecordRevision != root.Revision || plan.CanEdit || plan.Truncated ||
		plan.Settings.Revision != 0 || len(plan.Rows) != 8 || plan.Rows[0].ID != "record:"+root.ID {
		t.Fatalf("incorrect plan summary: %+v", plan)
	}
	rows := make(map[string]planningbiz.RecordPlanRow)
	for _, row := range plan.Rows {
		rows[row.ID] = row
	}
	intake := rows["node:"+root.ID+":intake"]
	build := rows["node:"+root.ID+":build"]
	child := rows["record:"+visible.ID]
	grandchild := rows["record:"+visibleNested.ID]
	linked := true
	if intake.Title != "受理" || intake.Status != "active" || intake.ActualStartAt == nil || intake.ActualEndAt != nil ||
		!slices.Equal(intake.AssigneeIDs, []string{admin.MemberID}) || !slices.Equal(build.PredecessorIDs, []string{intake.ID}) {
		t.Fatalf("pinned node, state, owner, or dependency missing: %+v %+v", intake, build)
	}
	if child.ParentID != plan.Rows[0].ID || child.Kind != "task" || child.Schedule == nil || child.Schedule.DueDate != "2026-12-04" ||
		!slices.Equal(child.AssigneeIDs, []string{viewer.MemberID}) || grandchild.ParentID != child.ID ||
		child.RecordRevision != visible.Revision || grandchild.RecordRevision != visibleNested.Revision ||
		child.CanEditTaskDependencies || grandchild.CanEditTaskDependencies ||
		!slices.Equal(grandchild.PredecessorIDs, []string{child.ID}) ||
		!reflect.DeepEqual(grandchild.TaskDependencies, []planningbiz.TaskDependency{{PredecessorID: visible.ID, Kind: "finish_to_start", ScheduleLinked: &linked}}) ||
		intake.RecordRevision != root.Revision || len(build.TaskDependencies) != 0 || intake.CanEditActivityDependencies {
		t.Fatalf("task schedules or scoped references missing: %+v %+v", child, grandchild)
	}
	for _, omitted := range []workitemmodel.Record{hidden, hiddenNested, outside} {
		if _, visible := rows["record:"+omitted.ID]; visible {
			t.Fatalf("plan exposed out-of-scope row %q", omitted.Title)
		}
	}
	_, err = repo.Planning.RecordPlan(ctx, planningActor(viewer), project.ID, hidden.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	editorPlan, err := repo.Planning.RecordPlan(ctx, planningActor(editor), project.ID, root.ID)
	must(t, err)
	if editorPlan.CanEdit {
		t.Fatal("a project editor without the update action was offered plan editing")
	}
	for _, row := range editorPlan.Rows {
		if row.CanEditTaskDependencies || row.CanEditActivityDependencies {
			t.Fatalf("a task inside a plan with a read-only root was offered dependency editing: %+v", row)
		}
	}
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(editor), project.ID, root.ID, visibleNested.ID,
		planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: planActivityRevisionFixture(t, repo, editor, project.ID, root.ID, "record:"+visibleNested.ID), Remove: []string{visible.ID}})
	requireDomainError(t, err, http.StatusForbidden, "record_action_forbidden")
	adminPlan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, root.ID)
	must(t, err)
	if !adminPlan.CanEdit || len(adminPlan.Rows) != 10 {
		t.Fatalf("admin did not see both task subtrees: %+v", adminPlan)
	}
	for _, row := range adminPlan.Rows {
		if row.CanEditTaskDependencies != (row.Kind == "task") {
			t.Fatalf("admin was not offered dependency editing precisely on task rows: %+v", row)
		}
		if row.CanEditActivityDependencies != (row.Kind == "task" || row.Kind == "node") {
			t.Fatalf("admin had inconsistent activity dependency editing: %+v", row)
		}
	}

	_, err = db.ExecContext(ctx, `WITH bulk AS (
		INSERT INTO records (tenant_id, project_id, id, type_id, title, status, config_revision, flow_key, created_by_member_id)
		SELECT source.tenant_id, source.project_id, ('019232bc-0080-7000-8002-' || lpad(to_hex(n), 12, '0'))::uuid,
			source.type_id, '计划任务 ' || n, source.status,
			source.config_revision, source.flow_key, source.created_by_member_id
		FROM records source CROSS JOIN generate_series(1, 501) n
		WHERE (source.tenant_id,source.project_id,source.id)=($1,$2,$3) RETURNING tenant_id, project_id, id
	) INSERT INTO tasks (tenant_id, project_id, id, owner_id) SELECT tenant_id, project_id, id, $4 FROM bulk`,
		admin.TenantID, project.ID, visible.ID, root.ID)
	must(t, err)
	capped, err := repo.Planning.RecordPlan(ctx, planningActor(viewer), project.ID, root.ID)
	must(t, err)
	if !capped.Truncated || len(capped.Rows) != 506 {
		t.Fatalf("expected the bounded plan to report 500 descendants and six root/activity rows, got %d, truncated=%t",
			len(capped.Rows), capped.Truncated)
	}
	seen := make(map[string]bool)
	for _, row := range capped.Rows {
		if row.ParentID != "" && !seen[row.ParentID] {
			t.Fatalf("plan row has a missing or later parent after truncation: %+v", row)
		}
		seen[row.ID] = true
	}
	for _, row := range capped.Rows {
		for _, predecessor := range row.PredecessorIDs {
			if !seen[predecessor] {
				t.Fatalf("plan row exposed an omitted predecessor after truncation: %+v", row)
			}
		}
		for _, predecessor := range row.TaskDependencies {
			if !seen["record:"+predecessor.PredecessorID] {
				t.Fatalf("plan exposed a typed edge to an omitted predecessor: %+v", row)
			}
		}
	}
	for i := 1; i <= 501; i++ {
		id := fmt.Sprintf("019232bc-0080-7000-8002-%012x", i)
		if !seen["record:"+id] {
			changed, err := repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, id,
				planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+id), Set: []planningbiz.TaskDependency{{PredecessorID: visible.ID, Kind: "finish_to_finish"}}})
			must(t, err)
			if changed.TaskID != id || changed.Revision != 2 {
				t.Fatalf("command did not edit an unrendered descendant: %+v", changed)
			}
			break
		}
	}
}
