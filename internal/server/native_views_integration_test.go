package server_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPrivateAndSharedSavedViewsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "已存视图验证", TemplateID: "software"})
	must(t, err)
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "views-viewer"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	columns := []string{"__status", "requirement_priority", "__assignees"}
	input := viewsmodel.ViewInput{
		Name: "评审看板", Visibility: "shared", Mode: "board", TypeID: "requirement",
		Search: "交付", StatusID: "review", Descending: true, Columns: &columns, GroupFieldID: "requirement_priority",
	}
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, viewer), project.ID, input)
	requireViewStatus(t, err, http.StatusForbidden)
	shared, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, input)
	must(t, err)
	if shared.Revision != 1 || !shared.CanEdit || shared.Stale || shared.Columns == nil || !slices.Equal(*shared.Columns, columns) {
		t.Fatalf("unexpected newly created view: %+v", shared)
	}
	titleOnly := []string{}
	personal, err := repo.Views.CreateView(ctx, viewFixtureActor(t, viewer), project.ID, viewsmodel.ViewInput{
		Name: "只看我自己", Visibility: "private", Mode: "list", Columns: &titleOnly, AssigneeID: viewer.MemberID,
	})
	must(t, err)
	viewsReader := newTestViewsReader(t, db, repo)
	viewerViews, err := viewsReader.Views(ctx, viewer, project.ID)
	must(t, err)
	if len(viewerViews) != 2 || viewerViews[0].ID != personal.ID || !viewerViews[0].CanEdit ||
		viewerViews[0].Columns == nil || len(*viewerViews[0].Columns) != 0 ||
		viewerViews[1].ID != shared.ID || viewerViews[1].CanEdit {
		t.Fatalf("unexpected viewer projection: %+v", viewerViews)
	}
	adminViews, err := viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if len(adminViews) != 1 || adminViews[0].ID != shared.ID {
		t.Fatalf("private view leaked to project admin: %+v", adminViews)
	}
	foreign, err := repo.Identity.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "saved-views-foreign", Name: "Foreign organization", OwnerLogin: "foreign-owner", OwnerName: "Foreign owner",
	})
	must(t, err)
	_, err = viewsReader.Views(ctx, testworld.Actor{TenantID: foreign.TenantID, MemberID: foreign.MemberID}, project.ID)
	requireViewStatus(t, err, http.StatusNotFound)
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, personal.ID, viewsmodel.ProjectViewEditInput{ViewInput: personal.ViewInput, Revision: personal.SettingsRevision})
	requireViewStatus(t, err, http.StatusNotFound)
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, personal.ID, personal.LifecycleRevision))
	edited := shared.ViewInput
	edited.Board = &viewsmodel.ProjectBoardViewSettings{}
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, viewer), project.ID, shared.ID, viewsmodel.ProjectViewEditInput{ViewInput: edited, Revision: shared.SettingsRevision})
	requireViewStatus(t, err, http.StatusForbidden)
	requireViewStatus(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, viewer), project.ID, shared.ID, shared.LifecycleRevision), http.StatusForbidden)

	invalid := input
	invalid.GroupFieldID = "requirement_acceptance"
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, invalid)
	requireViewStatus(t, err, http.StatusBadRequest)
	invalid = input
	invalid.TypeID, invalid.GroupFieldID, invalid.Columns = "", "", nil
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, invalid)
	requireViewStatus(t, err, http.StatusBadRequest)
	invalid = input
	invalid.AssigneeID = "chen"
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, invalid)
	requireViewStatus(t, err, http.StatusBadRequest)

	// A work item retains every status in the workflow it was created with.
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "旧版待规划需求"}, "")
	must(t, err)
	limits := []viewsmodel.BoardColumnLimit{{StatusID: "review", Limit: 2}}
	board, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "个人评审看板", Visibility: "private", Mode: "board", TypeID: "requirement",
		Board: &viewsmodel.ProjectBoardViewSettings{SwimlaneBy: &viewsmodel.BoardSwimlaneBy{FieldID: "requirement_priority"}, ColumnLimits: limits},
	})
	must(t, err)
	requirementType := func(definition *configmodel.ProjectDefinition) *configmodel.ProjectWorkItemType {
		return &definition.Types[slices.IndexFunc(definition.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == "requirement" })]
	}
	_, err = editViewFixtureDefinition(t, ctx, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		workflowID := requirementType(definition).DefaultWorkflowID
		for i := range definition.Workflows {
			if workflow := &definition.Workflows[i]; workflow.ID == workflowID {
				// Bridge around the removed status so every remaining status stays reachable.
				var into, out []string
				for _, edge := range workflow.Transitions {
					if edge.To == "review" {
						into = append(into, edge.From)
					}
					if edge.From == "review" {
						out = append(out, edge.To)
					}
				}
				workflow.Statuses = slices.DeleteFunc(workflow.Statuses, func(status configmodel.WorkflowStatus) bool { return status.ID == "review" })
				workflow.Transitions = slices.DeleteFunc(workflow.Transitions, func(edge configmodel.ProjectWorkflowTransition) bool {
					return edge.From == "review" || edge.To == "review"
				})
				for _, from := range into {
					for _, to := range out {
						if from != to && !slices.ContainsFunc(workflow.Transitions, func(edge configmodel.ProjectWorkflowTransition) bool {
							return edge.From == from && edge.To == to
						}) {
							workflow.Transitions = append(workflow.Transitions, configmodel.ProjectWorkflowTransition{From: from, To: to})
						}
					}
				}
			}
		}
	})
	must(t, err)
	// Renaming the board with its full settings retains the historical column.
	current, err := viewsReader.View(ctx, admin, project.ID, board.ID)
	must(t, err)
	if current.Stale || current.Board == nil || current.Board.SwimlaneBy == nil ||
		current.Board.SwimlaneBy.FieldID != "requirement_priority" || !slices.Equal(current.Board.ColumnLimits, limits) {
		t.Fatalf("historical board settings changed: %+v", current)
	}
	edit := viewsmodel.ProjectViewEditInput{ViewInput: current.ViewInput, Revision: current.SettingsRevision, ReplaceCriteria: true}
	edit.Name = "新版评审看板"
	path := "/open/v1/projects/" + project.ID + "/views/" + board.ID
	_, err = viewsReader.do(ctx, admin, http.MethodPut, path, edit)
	must(t, err)
	edit.Board = &viewsmodel.ProjectBoardViewSettings{}
	_, err = viewsReader.do(ctx, admin, http.MethodPut, path, edit)
	requireDomainError(t, err, http.StatusConflict, "stale_view_revision")
	renamed, err := viewsReader.View(ctx, admin, project.ID, board.ID)
	must(t, err)
	if renamed.Name != edit.Name || renamed.Board == nil || renamed.Board.SwimlaneBy == nil ||
		*renamed.Board.SwimlaneBy != *current.Board.SwimlaneBy || !slices.Equal(renamed.Board.ColumnLimits, limits) {
		t.Fatalf("a rename or a stale edit changed the board: %+v", renamed)
	}
	group := workitemquery.RecordGroupInput{Query: &workitemquery.RecordQueryInput{ViewID: board.ID}, GroupBy: workitemquery.RecordGroupBy{Property: "status"}}
	_, err = repo.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, viewer), project.ID, group)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	counts, err := repo.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, admin), project.ID, group)
	must(t, err)
	if len(counts.Swimlanes) != 0 || len(counts.Cells) != 0 ||
		!slices.Equal(counts.ColumnLimits, []workitemquery.RecordColumnLimit{{StatusID: "review", Limit: 2}}) {
		t.Fatalf("unexpected one-dimensional board: %+v", counts)
	}
	edit.Revision, edit.Board = renamed.SettingsRevision, nil
	_, err = viewsReader.do(ctx, admin, http.MethodPut, path, edit)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_json")
	edit.Board = &viewsmodel.ProjectBoardViewSettings{}
	_, err = viewsReader.do(ctx, admin, http.MethodPut, path, edit)
	must(t, err)
	cleared, err := viewsReader.View(ctx, admin, project.ID, board.ID)
	must(t, err)
	if cleared.Board != nil || cleared.SettingsRevision == renamed.SettingsRevision {
		t.Fatalf("empty settings did not clear the board: %+v", cleared)
	}
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, board.ID, cleared.LifecycleRevision))
	adminViews, err = viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if adminViews[0].Stale {
		t.Fatal("the historical workflow status stopped resolving")
	}
	edited.Name = "团队评审看板"
	updated, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, viewsmodel.ProjectViewEditInput{ViewInput: edited, Revision: shared.SettingsRevision})
	must(t, err)
	if updated.Revision != 2 || updated.Name != edited.Name {
		t.Fatalf("expected saved update: %+v", updated)
	}
	noOp, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, viewsmodel.ProjectViewEditInput{ViewInput: edited, Revision: updated.SettingsRevision})
	must(t, err)
	if noOp.Revision != updated.Revision {
		t.Fatal("no-op update changed the revision")
	}
	requireViewStatus(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, unmatchedProjectViewLifecycleRevision), http.StatusConflict)

	_, err = editViewFixtureDefinition(t, ctx, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		kind := requirementType(definition)
		kind.FieldBindings = slices.DeleteFunc(kind.FieldBindings, func(binding configmodel.ProjectFieldBinding) bool {
			return binding.FieldID == "requirement_priority"
		})
	})
	// A definition change may not break a shared view that the current definition supports.
	requireDomainError(t, err, http.StatusConflict, "project_view_incompatible_with_definition")
	adminViews, err = viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if adminViews[0].Stale {
		t.Fatal("a rejected definition change marked the view stale")
	}
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, updated.LifecycleRevision))
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, updated.LifecycleRevision))
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, viewer), project.ID, personal.ID, personal.LifecycleRevision))
	viewerViews, err = viewsReader.Views(ctx, viewer, project.ID)
	must(t, err)
	if len(viewerViews) != 0 {
		t.Fatalf("deleted views still appear: %+v", viewerViews)
	}

	var count, linkedEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE payload->'data'->>'viewId' = $3)
		FROM event_outbox WHERE tenant_id = $1 AND project_id = $2
		AND event_type IN ('project.view_created', 'project.view_updated', 'project.view_deleted')`,
		admin.TenantID, project.ID, shared.ID).Scan(&count, &linkedEvents))
	if count != 3 || linkedEvents != 3 {
		t.Fatalf("expected three shared view events and zero private events, got %d total / %d shared", count, linkedEvents)
	}
}

func TestSavedViewTypeRemovalPreservesAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	viewsReader := newTestViewsReader(t, db, repo)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	outside := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	formerAssignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	members := []testworld.Actor{reader, outside, formerAssignee}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "视图历史类型范围")
	must(t, err)
	for _, actor := range members {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "历史类型读取组", MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	const removedTypeID = "sensitive"
	definitions := viewFixtureRollupDefinition()
	definitions.Types = append(definitions.Types, configmodel.ProjectWorkItemType{
		ID: removedTypeID, Key: removedTypeID, Name: "历史机密类型", Disabled: true, ReadGroupIDs: []string{group.ID},
	})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, definitions)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "回收类型前后的视图权限", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range members {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "历史排查", TypeID: removedTypeID, Visibility: "shared", Mode: "list", Search: "财务复盘",
		AssigneeID: formerAssignee.MemberID,
		Access: &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{
			{MemberID: reader.MemberID, Role: "viewer"}, {MemberID: outside.MemberID, Role: "viewer"},
		}},
	})
	must(t, err)
	untyped, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{Name: "全部工作项", Visibility: "shared", Mode: "list"})
	must(t, err)
	assertVisibility := func(actor testworld.Actor, expected bool) {
		t.Helper()
		views, err := viewsReader.Views(ctx, actor, project.ID)
		must(t, err)
		if slices.ContainsFunc(views, func(item viewsmodel.SavedView) bool { return item.ID == view.ID }) != expected ||
			!slices.ContainsFunc(views, func(item viewsmodel.SavedView) bool { return item.ID == untyped.ID }) {
			t.Fatalf("unexpected views for %s: %+v", actor.MemberID, views)
		}
		detail, err := viewsReader.View(ctx, actor, project.ID, view.ID)
		if expected {
			must(t, err)
			if actor == admin && (!detail.Stale || !detail.CanEdit) {
				t.Fatalf("administrator lost stale repair access: %+v", detail)
			}
			return
		}
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	}
	assertVisibility(reader, true)
	assertVisibility(outside, false)
	// Adoption permits already-stale views to remain so unrelated changes can
	// proceed. Removing an assignee is a normal way for a view to become stale.
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, formerAssignee.MemberID))
	stale, err := viewsReader.View(ctx, reader, project.ID, view.ID)
	must(t, err)
	if !stale.Stale {
		t.Fatalf("removed assignee did not make the view stale: %+v", stale)
	}

	draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft.Types = slices.DeleteFunc(draft.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == removedTypeID })
	next := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, next)
	must(t, err)
	assertVisibility(reader, false)
	assertVisibility(outside, false)
	assertVisibility(admin, true)
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, workitemquery.RecordQueryInput{ViewID: view.ID})
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, workitemquery.RecordExportInput{Query: &workitemquery.RecordQueryInput{ViewID: view.ID}})
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
}

func TestViewQuickFiltersOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "qf-admin"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "qf-viewer"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "快捷筛选验证空间")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, viewer.MemberID, "member")
	must(t, err)

	secretGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "快捷筛选撤销组", MemberIDs: []string{admin.MemberID, viewer.MemberID},
	})
	must(t, err)

	def := configmodel.ProjectDefinition{
		Fields: []configmodel.ProjectField{
			{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []configmodel.Option{{ID: "high", Label: "高"}, {ID: "low", Label: "低"}}},
			{ID: "area", Key: "area", Name: "模块", Kind: "select", Options: []configmodel.Option{
				{ID: "api", Label: "接口"},
				{ID: "api_v1", Label: "接口V1", ParentID: "api"},
				{ID: "api_v2", Label: "接口V2", ParentID: "api"},
				{ID: "ui", Label: "界面"},
			}},
			{ID: "secret_note", Key: "secret_note", Name: "内部备注", Kind: "text"},
			{ID: "group_note", Key: "group_note", Name: "分组备注", Kind: "text"},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
		Workflows: []configmodel.ProjectWorkflow{{
			ID: "flow", Key: "flow", Name: "默认流程", InitialStatusID: "open",
			Statuses: []configmodel.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"},
				{ID: "done", Name: "已完成", Category: "done"},
			},
			Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "done"}},
		}},
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "story", Key: "story", Name: "需求", RoleIDs: []string{"lead"},
				WorkflowIDs: []string{"flow"}, DefaultWorkflowID: "flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "priority"},
					{FieldID: "area"},
					{FieldID: "secret_note", ReadRoleIDs: []string{"lead"}},
					{FieldID: "group_note", ReadGroupIDs: []string{secretGroup.ID}},
				},
			},
			{ID: "subtask", Key: "subtask", Name: "子任务", IsTask: true, WorkflowIDs: []string{"flow"}, DefaultWorkflowID: "flow"},
		},
		HierarchyTrees: []configmodel.ProjectHierarchyTree{{
			ID: "story-tree", Name: "需求树", RootTypeID: "story",
			Levels: []configmodel.ProjectHierarchyTreeLevel{{Kind: "task", TypeID: "subtask"}},
		}},
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, def)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "快捷筛选运行项目", SpaceID: space.ID,
	}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	createStory := func(title, priority, area, secret string) workitemmodel.Record {
		t.Helper()
		values := map[string]json.RawMessage{
			"priority": json.RawMessage(`"` + priority + `"`),
			"area":     json.RawMessage(`"` + area + `"`),
		}
		if secret != "" {
			values["secret_note"] = json.RawMessage(`"` + secret + `"`)
		}
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: title, Values: values,
		}, "")
		must(t, err)
		return item
	}
	// s2 and s1 use child options under parent "api" so quick filter "area=api" verifies option expansion.
	s1 := createStory("高优接口一", "high", "api_v1", "vip")
	s2 := createStory("高优接口二", "high", "api_v2", "")
	s3 := createStory("高优界面", "high", "ui", "")
	_ = createStory("低优接口", "low", "api_v1", "")

	// Plain view without quick filters keeps exact JSON without quickFilters key.
	plainView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "无快捷筛选", Visibility: "shared", Mode: "list", TypeID: "story",
	})
	must(t, err)
	plainRaw, err := json.Marshal(plainView.Settings())
	must(t, err)
	if bytes.Contains(plainRaw, []byte(`"quickFilters"`)) {
		t.Fatalf("view without quick filters emitted quickFilters: %s", plainRaw)
	}

	// Shared view with base filter (priority=high) and two quick filters (area=api, title contains "一").
	viewWithQF, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "高优需求", Visibility: "shared", Mode: "list", TypeID: "story",
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"high"`)},
		QuickFilters: []viewsmodel.ViewQuickFilter{
			{ID: "qf-api", Name: "接口类", Filter: &viewsmodel.RecordQueryFilter{FieldID: "area", Operator: "eq", Value: json.RawMessage(`"api"`)}},
			{ID: "qf-one", Name: "含一", Filter: &viewsmodel.RecordQueryFilter{Property: "title", Operator: "contains", Value: json.RawMessage(`"一"`)}},
		},
	})
	must(t, err)
	viewsReader := newTestViewsReader(t, db, repo)
	loadedView, err := viewsReader.View(ctx, viewer, project.ID, viewWithQF.ID)
	must(t, err)
	if len(loadedView.QuickFilters) != 2 || loadedView.QuickFilters[0].ID != "qf-api" || loadedView.QuickFilters[1].ID != "qf-one" {
		t.Fatalf("stored quick filters not returned cleanly: %+v", loadedView.QuickFilters)
	}

	// Rows + counts, groups, selections, and exports with quickFilterIds.
	viewerCaller := viewFixtureWorkItemCaller(t, viewer)
	page1, err := repo.WorkItemQuery.QueryRecords(ctx, viewerCaller, project.ID, workitemquery.RecordQueryInput{
		ViewID: viewWithQF.ID, QuickFilterIDs: []string{"qf-api"}, IncludeTotal: true, Limit: 1,
	})
	must(t, err)
	if page1.Total == nil || *page1.Total != 2 || len(page1.Items) != 1 || page1.NextCursor == "" {
		t.Fatalf("unexpected quick-filtered first page: total=%v items=%d cursor=%q", page1.Total, len(page1.Items), page1.NextCursor)
	}
	// Cursor belongs to chosen quick filters: changing quickFilterIds fails with invalid_cursor.
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewerCaller, project.ID, workitemquery.RecordQueryInput{
		ViewID: viewWithQF.ID, QuickFilterIDs: []string{"qf-api", "qf-one"}, Limit: 1, Cursor: page1.NextCursor,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewerCaller, project.ID, workitemquery.RecordQueryInput{
		ViewID: viewWithQF.ID, Limit: 1, Cursor: page1.NextCursor,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	page2, err := repo.WorkItemQuery.QueryRecords(ctx, viewerCaller, project.ID, workitemquery.RecordQueryInput{
		ViewID: viewWithQF.ID, QuickFilterIDs: []string{"qf-api"}, Limit: 1, Cursor: page1.NextCursor,
	})
	must(t, err)
	gotIDs := slices.Sorted(slices.Values([]string{page1.Items[0].ID, page2.Items[0].ID}))
	wantIDs := slices.Sorted(slices.Values([]string{s1.ID, s2.ID}))
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("quick-filtered paginated rows %v != want %v", gotIDs, wantIDs)
	}

	// Combining multiple quick filters narrows to s1 only.
	narrowed, err := repo.WorkItemQuery.QueryRecords(ctx, viewerCaller, project.ID, workitemquery.RecordQueryInput{
		ViewID: viewWithQF.ID, QuickFilterIDs: []string{"qf-api", "qf-one"}, IncludeTotal: true,
	})
	must(t, err)
	if len(narrowed.Items) != 1 || narrowed.Items[0].ID != s1.ID || narrowed.Total == nil || *narrowed.Total != 1 {
		t.Fatalf("combined quick filters got %+v", narrowed)
	}
	// Unknown quick filter ID -> 400 view_quick_filter_not_found.
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewerCaller, project.ID, workitemquery.RecordQueryInput{
		ViewID: viewWithQF.ID, QuickFilterIDs: []string{"does-not-exist"},
	})
	requireDomainError(t, err, http.StatusBadRequest, "view_quick_filter_not_found")

	// Groups, selections, and CSV export apply quickFilterIds.
	grouped, err := repo.WorkItemQuery.GroupRecords(ctx, viewerCaller, project.ID, workitemquery.RecordGroupInput{
		Query:   &workitemquery.RecordQueryInput{ViewID: viewWithQF.ID, QuickFilterIDs: []string{"qf-api"}},
		GroupBy: workitemquery.RecordGroupBy{FieldID: "area"},
	})
	must(t, err)
	if grouped.Total != 2 {
		t.Fatalf("quick-filtered group total = %d, want 2", grouped.Total)
	}
	selected, err := repo.WorkItemQuery.SelectRecords(ctx, viewerCaller, project.ID, workitemquery.RecordSelectionInput{
		Query: &workitemquery.RecordQueryInput{ViewID: viewWithQF.ID, QuickFilterIDs: []string{"qf-api", "qf-one"}},
	})
	must(t, err)
	if selected.Total != 1 || len(selected.Items) != 1 || selected.Items[0].ID != s1.ID {
		t.Fatalf("quick-filtered selection got %+v", selected)
	}
	exported, err := repo.WorkItemQuery.ExportRecords(ctx, viewerCaller, project.ID, workitemquery.RecordExportInput{
		Columns: []string{"__title"},
		Format:  workitemquery.FormatCSV,
		Query:   &workitemquery.RecordQueryInput{ViewID: viewWithQF.ID, QuickFilterIDs: []string{"qf-api", "qf-one"}},
	})
	must(t, err)
	csvRows, err := csv.NewReader(bytes.NewReader(exported.CSV)).ReadAll()
	must(t, err)
	if len(csvRows) != 2 || csvRows[1][0] != s1.Title {
		t.Fatalf("quick-filtered CSV export got %v, want header + %s", csvRows, s1.Title)
	}

	// Tree view with quick filters.
	treeView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "需求树视图", Visibility: "shared", Mode: "tree", TypeID: "story",
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"high"`)},
		QuickFilters: []viewsmodel.ViewQuickFilter{
			{ID: "qf-ui", Name: "界面类", Filter: &viewsmodel.RecordQueryFilter{FieldID: "area", Operator: "eq", Value: json.RawMessage(`"ui"`)}},
		},
		Tree: &viewsmodel.ProjectTreeViewSettings{TreeID: "story-tree", Depth: 2},
	})
	must(t, err)
	treePage, err := viewsReader.QueryProjectViewTree(ctx, viewer, project.ID, treeView.ID, viewsquery.TreeQuery{
		QuickFilterIDs: []string{"qf-ui"},
	})
	must(t, err)
	if len(treePage.Rows) != 1 || treePage.Rows[0].Record.ID != s3.ID {
		t.Fatalf("tree quick filter got %+v, want only %s", treePage.Rows, s3.ID)
	}
	_, err = viewsReader.QueryProjectViewTree(ctx, viewer, project.ID, treeView.ID, viewsquery.TreeQuery{
		QuickFilterIDs: []string{"unknown-qf"},
	})
	requireDomainError(t, err, http.StatusBadRequest, "view_quick_filter_not_found")

	// Unreadable field rules: view_readers rejects restricted field; project_administrators hides it from non-admin.
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "禁止读者看秘密", Visibility: "shared", CriteriaAudience: "view_readers", Mode: "list", TypeID: "story",
		QuickFilters: []viewsmodel.ViewQuickFilter{
			{ID: "qf-sec", Name: "秘密", Filter: &viewsmodel.RecordQueryFilter{FieldID: "secret_note", Operator: "is_set"}},
		},
	})
	requireDomainError(t, err, http.StatusBadRequest, "project_view_criteria_audience_conflict")
	adminOnlyView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "管理员秘密快捷筛选", Visibility: "shared", CriteriaAudience: "project_administrators", Mode: "list", TypeID: "story",
		QuickFilters: []viewsmodel.ViewQuickFilter{
			{ID: "qf-sec", Name: "秘密", Filter: &viewsmodel.RecordQueryFilter{FieldID: "secret_note", Operator: "is_set"}},
			{ID: "qf-pub", Name: "公开", Filter: &viewsmodel.RecordQueryFilter{FieldID: "area", Operator: "eq", Value: json.RawMessage(`"api"`)}},
		},
	})
	must(t, err)
	projectedAdminView, err := viewsReader.View(ctx, viewer, project.ID, adminOnlyView.ID)
	must(t, err)
	if len(projectedAdminView.QuickFilters) != 1 || projectedAdminView.QuickFilters[0].ID != "qf-pub" {
		t.Fatalf("unreadable quick filter was not stripped for non-admin: %+v", projectedAdminView.QuickFilters)
	}
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewerCaller, project.ID, workitemquery.RecordQueryInput{
		ViewID: adminOnlyView.ID, QuickFilterIDs: []string{"qf-pub"},
	})
	requireDomainError(t, err, http.StatusForbidden, "project_view_query_forbidden")
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, viewer), project.ID, viewsmodel.ViewInput{
		Name: "个人越权快捷筛选", Visibility: "private", Mode: "list", TypeID: "story",
		QuickFilters: []viewsmodel.ViewQuickFilter{
			{ID: "qf-sec", Name: "秘密", Filter: &viewsmodel.RecordQueryFilter{FieldID: "secret_note", Operator: "is_set"}},
		},
	})
	requireDomainError(t, err, http.StatusForbidden, "project_view_criteria_forbidden")

	// Depth-4 Any view filter combined with depth-4 Any quick filter (depth 5 in SQL rollup)
	// plus built-in state property quick filter.
	deepViewFilter := &viewsmodel.RecordQueryFilter{Any: []viewsmodel.RecordQueryFilter{{All: []viewsmodel.RecordQueryFilter{{Any: []viewsmodel.RecordQueryFilter{
		{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"high"`)},
	}}}}}}
	deepQF := &viewsmodel.RecordQueryFilter{Any: []viewsmodel.RecordQueryFilter{{All: []viewsmodel.RecordQueryFilter{{Any: []viewsmodel.RecordQueryFilter{
		{FieldID: "area", Operator: "eq", Value: json.RawMessage(`"api"`)},
	}}}}}}
	deepView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "深层快捷筛选", Visibility: "shared", Mode: "list", TypeID: "story",
		Filter: deepViewFilter,
		QuickFilters: []viewsmodel.ViewQuickFilter{
			{ID: "qf-deep", Name: "深层接口", Filter: deepQF},
			{ID: "qf-open", Name: "正常态", Filter: &viewsmodel.RecordQueryFilter{Property: "state", Operator: "any_of", Value: json.RawMessage(`["open"]`)}},
		},
	})
	must(t, err)
	deepPage, err := repo.WorkItemQuery.QueryRecords(ctx, viewerCaller, project.ID, workitemquery.RecordQueryInput{
		ViewID: deepView.ID, QuickFilterIDs: []string{"qf-deep", "qf-open"}, IncludeTotal: true,
	})
	must(t, err)
	if deepPage.Total == nil || *deepPage.Total != 2 || len(deepPage.Items) != 2 {
		t.Fatalf("depth-5 combined quick filter got total=%v items=%d, want 2", deepPage.Total, len(deepPage.Items))
	}

	// Personal view whose quick filter field later becomes unreadable: stripped on read and matches 0 rows on query.
	personalQFView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, viewer), project.ID, viewsmodel.ViewInput{
		Name: "个人分组快捷筛选", Visibility: "private", Mode: "list", TypeID: "story",
		QuickFilters: []viewsmodel.ViewQuickFilter{
			{ID: "qf-grp", Name: "分组备注有值", Filter: &viewsmodel.RecordQueryFilter{FieldID: "group_note", Operator: "is_empty"}},
			{ID: "qf-ui", Name: "界面", Filter: &viewsmodel.RecordQueryFilter{FieldID: "area", Operator: "eq", Value: json.RawMessage(`"ui"`)}},
		},
	})
	must(t, err)
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, secretGroup.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: secretGroup.Name, Revision: secretGroup.Revision, Active: true, MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	revokedView, err := viewsReader.View(ctx, viewer, project.ID, personalQFView.ID)
	must(t, err)
	if len(revokedView.QuickFilters) != 1 || revokedView.QuickFilters[0].ID != "qf-ui" {
		t.Fatalf("revoked personal quick filter was not stripped on read: %+v", revokedView.QuickFilters)
	}
	revokedPage, err := repo.WorkItemQuery.QueryRecords(ctx, viewerCaller, project.ID, workitemquery.RecordQueryInput{
		ViewID: personalQFView.ID, QuickFilterIDs: []string{"qf-grp"},
	})
	must(t, err)
	if len(revokedPage.Items) != 0 {
		t.Fatalf("revoked is_empty quick filter leaked rows: %+v", revokedPage.Items)
	}

	// Copy of view (via template capture -> new project) preserves quickFilters cleanly.
	captured, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{
		ProjectID: project.ID, Name: "快捷筛选模板回环",
	})
	must(t, err)
	copiedProject, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "模板复制项目", SpaceID: space.ID,
	}, captured)
	must(t, err)
	copiedViews, err := viewsReader.Views(ctx, admin, copiedProject.ID)
	must(t, err)
	idx := slices.IndexFunc(copiedViews, func(item viewsmodel.SavedView) bool { return item.Name == viewWithQF.Name })
	if idx < 0 || len(copiedViews[idx].QuickFilters) != 2 || copiedViews[idx].QuickFilters[0].ID != "qf-api" {
		t.Fatalf("copied project view lost quick filters: %+v", copiedViews)
	}
	plainIdx := slices.IndexFunc(copiedViews, func(item viewsmodel.SavedView) bool { return item.Name == plainView.Name })
	if plainIdx < 0 || len(copiedViews[plainIdx].QuickFilters) != 0 {
		t.Fatalf("copied plain view gained unexpected quick filters: %+v", copiedViews)
	}
}
