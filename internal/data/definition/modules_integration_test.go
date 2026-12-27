package definition_test

import (
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseModuleVisibilityGroups(t *testing.T, db *sql.DB, repo *projectfixture.World, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	otherTenant := permissionGroupFixture(t, repo, admin)
	grouped := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	ungrouped := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "模块入口权限", MemberIDs: []string{grouped.MemberID},
	})
	must(t, err)
	foreignGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(otherTenant), otherTenant.RequestID, identityfixture.CreateTenantPermissionGroupInput{Name: "异租户模块入口权限"})
	must(t, err)
	project, err := createDefinitionProject(ctx, repo, admin, configmodel.CreateProjectInput{Name: "模块权限", TemplateID: "software"})
	must(t, err)
	_, err = repo.WorkItems.Workspace(ctx, workItemActor(grouped), project.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	for _, actor := range []testworld.Actor{grouped, ungrouped} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	kind := config.Types[0].ID
	config.Modules = []configmodel.Module{
		{ID: "public-entry", Name: "公开入口", TypeID: kind},
		{ID: "restricted-entry", Name: "按组可见入口", TypeID: kind, Hidden: true, VisibleGroupIDs: []string{foreignGroup.ID}},
	}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_module_visibility")
	config.Modules[1].VisibleGroupIDs = []string{group.ID}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: "数据权限独立"}, "")
	must(t, err)
	checkWorkspace := func(actor testworld.Actor, want int) {
		t.Helper()
		workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(actor), project.ID)
		must(t, err)
		if len(workspace.Modules) != want || workspace.Modules[0].ID != "public-entry" {
			t.Fatalf("unexpected module projection for %s: %+v", actor.MemberID, workspace.Modules)
		}
		if want == 2 && !reflect.DeepEqual(workspace.Modules[1], config.Modules[1]) {
			t.Fatalf("group-visible module did not retain its navigation settings: %+v", workspace.Modules)
		}
		_, err = repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, item.ID)
		must(t, err)
	}
	checkWorkspace(admin, 2)
	checkWorkspace(grouped, 2)
	checkWorkspace(ungrouped, 1)
	template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(admin), configmodel.CreateTemplateInput{Name: "模块权限模板", ProjectID: project.ID})
	must(t, err)
	// Templates belong to the space, so its members can read them.
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(admin), project.SpaceID, ungrouped.MemberID, "member")
	must(t, err)
	preview, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(ungrouped), template.ID, template.Revision)
	must(t, err)
	if len(preview.Configuration.Modules) != 1 || preview.Configuration.Modules[0].ID != "public-entry" {
		t.Fatalf("tenant template preview exposed a restricted module: %+v", preview.Configuration.Modules)
	}
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "模块权限模板实例", SpaceID: project.SpaceID, TemplateID: template.ID})
	must(t, err)
	cloned, err := repo.Definition.Config(ctx, definitionActorForTest(admin), clone.ID)
	must(t, err)
	if !reflect.DeepEqual(cloned.Modules, config.Modules) {
		t.Fatalf("template instantiation did not retain group visibility: %+v", cloned.Modules)
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: group.MemberIDs,
	})
	must(t, err)
	checkWorkspace(grouped, 1)
	checkWorkspace(admin, 2)
	current, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	if current.Revision != config.Revision {
		t.Fatalf("group deactivation created a project configuration revision: %+v", current)
	}
}

func exerciseModuleTemplateCompatibility(t *testing.T, repo *projectfixture.World, actor testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	demo, err := repo.WorkItems.Workspace(ctx, workItemActor(actor), schema.DemoProjectID)
	must(t, err)
	if len(demo.Modules) != 3 || demo.Modules[0].ID != "shots" || demo.Modules[1].ID != "assets" || demo.Modules[2].ID != "tasks" {
		t.Fatalf("existing module identities or order changed: %+v", demo.Modules)
	}
	blank, err := createDefinitionProject(ctx, repo, actor, configmodel.CreateProjectInput{Name: "空白模块项目"})
	must(t, err)
	blankConfig, err := repo.Definition.Config(ctx, definitionActorForTest(actor), blank.ID)
	must(t, err)
	blankWorkspace, err := repo.WorkItems.Workspace(ctx, workItemActor(actor), blank.ID)
	must(t, err)
	if blankConfig.Modules == nil || len(blankConfig.Modules) != 0 || blankWorkspace.Modules == nil || len(blankWorkspace.Modules) != 0 {
		t.Fatalf("blank project should expose empty module arrays: %+v / %+v", blankConfig.Modules, blankWorkspace.Modules)
	}

	builtIn, err := createDefinitionProject(ctx, repo, actor, configmodel.CreateProjectInput{Name: "研发模块项目", TemplateID: "software"})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(actor), builtIn.ID)
	must(t, err)
	if len(config.Modules) == 0 || len(config.Modules) != len(config.Types) {
		t.Fatalf("built-in preset should provide one module per type: %+v", config.Modules)
	}
	config.Modules = []configmodel.Module{}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), builtIn.ID, projectContent(config))
	must(t, err)
	if config.Modules == nil || len(config.Modules) != 0 {
		t.Fatalf("explicit empty module array did not clear existing modules: %+v", config.Modules)
	}
	template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(actor), configmodel.CreateTemplateInput{Name: "有类型无模块", ProjectID: builtIn.ID})
	must(t, err)
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "无模块副本", SpaceID: builtIn.SpaceID, TemplateID: template.ID})
	must(t, err)
	cloneConfig, err := repo.Definition.Config(ctx, definitionActorForTest(actor), clone.ID)
	must(t, err)
	if len(cloneConfig.Types) != len(config.Types) || cloneConfig.Modules == nil || len(cloneConfig.Modules) != 0 {
		t.Fatalf("explicit empty template modules were replaced with defaults: %+v", cloneConfig)
	}
}

func exerciseModuleDefaultViews(t *testing.T, db *sql.DB, repo *projectfixture.World, actor testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	project, err := createDefinitionProject(ctx, repo, actor, configmodel.CreateProjectInput{Name: "自定义导航项目"})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	config.Modules = nil
	blueprint := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "ticket", Key: "ticket", Name: "请求", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "priority"}}},
			{ID: "bug", Key: "bug", Name: "缺陷"},
		},
		Fields: []configmodel.ProjectField{{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []configmodel.Option{{ID: "high", Label: "高"}}}},
	}
	config, err = adoptDefinitionFixture(ctx, repo, actor, project.ID, config.Revision, blueprint)
	must(t, err)
	if len(config.Modules) != 0 {
		t.Fatalf("creating types implicitly created navigation: %+v", config.Modules)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(actor), project.ID, "zhou", "editor")
	must(t, err)
	board, err := repo.Views.CreateView(ctx, viewActor(actor), project.ID, configmodel.ViewInput{
		Name: "优先级看板", TypeID: "ticket", Mode: "board", GroupFieldID: "priority", Visibility: "shared",
	})
	must(t, err)
	assigned, err := repo.Views.CreateView(ctx, viewActor(actor), project.ID, configmodel.ViewInput{
		Name: "当前人员分工", TypeID: "ticket", Mode: "list", AssigneeID: "zhou", Visibility: "shared",
	})
	must(t, err)
	personal, err := repo.Views.CreateView(ctx, viewActor(actor), project.ID, configmodel.ViewInput{
		Name: "个人清单", TypeID: "ticket", Mode: "list", Visibility: "private",
	})
	must(t, err)
	wrongType, err := repo.Views.CreateView(ctx, viewActor(actor), project.ID, configmodel.ViewInput{
		Name: "缺陷清单", TypeID: "bug", Mode: "list", Visibility: "shared",
	})
	must(t, err)
	foreignProject, err := createDefinitionProject(ctx, repo, actor, configmodel.CreateProjectInput{Name: "另一项目"})
	must(t, err)
	foreignConfig, err := repo.Definition.Config(ctx, definitionActorForTest(actor), foreignProject.ID)
	must(t, err)
	_, err = adoptDefinitionFixture(ctx, repo, actor, foreignProject.ID, foreignConfig.Revision, blueprint)
	must(t, err)
	foreignView, err := repo.Views.CreateView(ctx, viewActor(actor), foreignProject.ID, configmodel.ViewInput{
		Name: "其他项目共享请求", TypeID: "ticket", Mode: "list", Visibility: "shared",
	})
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO tenants (id, name, slug) VALUES ('modules-other', '模块隔离测试', 'modules-other')`)
	must(t, err)
	_, err = db.ExecContext(ctx, `WITH account AS (
			INSERT INTO users (id,name) VALUES ('019c0000-0000-7000-8000-000000000103','Outside creator') RETURNING id
		)
		INSERT INTO tenant_members (tenant_id,id,user_id) SELECT 'modules-other', $1, id FROM account`, actor.MemberID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO spaces (tenant_id,id,name) VALUES ('modules-other', $1, '隔离测试空间')`, project.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ('modules-other', $1, '同 ID 项目', $1)`, project.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO project_views (tenant_id,project_id,id,created_by_member_id,visibility,revision,settings)
		VALUES ('modules-other',$1,'other-tenant-view',$2,'shared',1,'{"scope":"condition","name":"跨租户视图","visibility":"shared","criteriaAudience":"view_readers","typeId":"ticket","mode":"list"}')`,
		project.ID, actor.MemberID)
	must(t, err)
	for _, id := range []string{personal.ID, wrongType.ID, foreignView.ID, "other-tenant-view"} {
		invalid := config
		invalid.Modules = []configmodel.Module{{ID: "invalid", Name: "无效", TypeID: "ticket", DefaultViewID: id}}
		_, err := repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, projectContent(invalid))
		requireDomainError(t, err, http.StatusBadRequest, "invalid_module_default_view")
	}
	config.Modules = []configmodel.Module{
		{ID: "team-queue", TypeID: "ticket", Name: "  团队分工  ", Icon: "clipboard", Hidden: true, DefaultViewID: assigned.ID},
		{ID: "priority-board", TypeID: "ticket", Name: "优先级看板", Icon: "board", DefaultViewID: board.ID},
		{ID: "defects", TypeID: "bug", Name: "缺陷区", Icon: "box"},
	}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(testworld.Actor{TenantID: actor.TenantID, MemberID: "zhou"}), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, projectContent(config))
	must(t, err)
	workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(testworld.Actor{TenantID: actor.TenantID, MemberID: "zhou"}), project.ID)
	must(t, err)
	if !reflect.DeepEqual(workspace.Modules, config.Modules) || len(workspace.Modules) != 3 ||
		workspace.Modules[0].Name != "团队分工" || !workspace.Modules[0].Hidden || workspace.Modules[1].ID != "priority-board" {
		t.Fatalf("published module details did not round trip: %+v", workspace.Modules)
	}
	var publishedCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2 AND event_type='project.config_published'`,
		actor.TenantID, project.ID).Scan(&publishedCount))
	if publishedCount != 2 {
		t.Fatalf("failed module changes emitted events or accepted changes did not: %d", publishedCount)
	}

	requireDomainError(t, repo.Views.DeleteView(ctx, viewActor(actor), project.ID, board.ID, board.LifecycleRevision), http.StatusConflict, "view_bound_to_module")
	move := board.ViewInput
	move.Board = &viewsmodel.ProjectBoardViewSettings{}
	move.TypeID, move.GroupFieldID = "bug", ""
	_, err = repo.Views.UpdateView(ctx, viewActor(actor), project.ID, board.ID, viewsmodel.ProjectViewEditInput{ViewInput: move, Revision: board.SettingsRevision})
	requireDomainError(t, err, http.StatusConflict, "view_bound_to_module")
	_, err = db.ExecContext(ctx, `DELETE FROM project_views WHERE tenant_id = $1 AND project_id = $2 AND id = $3`, actor.TenantID, project.ID, board.ID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("database did not prevent deleting a referenced view: %v", err)
	}

	template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(actor), configmodel.CreateTemplateInput{Name: "克隆模块视图", ProjectID: project.ID})
	must(t, err)
	renamed := board.ViewInput
	renamed.Board = &viewsmodel.ProjectBoardViewSettings{}
	renamed.Name = "已经改名的源视图"
	board, err = repo.Views.UpdateView(ctx, viewActor(actor), project.ID, board.ID, viewsmodel.ProjectViewEditInput{ViewInput: renamed, Revision: board.SettingsRevision})
	must(t, err)
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "导航副本", SpaceID: project.SpaceID, TemplateID: template.ID})
	must(t, err)
	cloned, err := repo.WorkItems.Workspace(ctx, workItemActor(actor), clone.ID)
	must(t, err)
	views, err := readTemplateViews(ctx, repo, testSubject(actor), clone.ID)
	must(t, err)
	if len(cloned.Modules) != 3 || len(views) != 2 {
		t.Fatalf("wrong clone modules or views: %+v / %+v", cloned.Modules, views)
	}
	var clonedBoard viewsmodel.SavedView
	for _, view := range views {
		if view.Name == "优先级看板" {
			clonedBoard = view
		}
	}
	wantCloned := slices.Clone(config.Modules)
	wantCloned[0].DefaultViewID, wantCloned[1].DefaultViewID = "", clonedBoard.ID
	if clonedBoard.ID == "" || clonedBoard.ID == board.ID || clonedBoard.Stale || !reflect.DeepEqual(cloned.Modules, wantCloned) {
		t.Fatalf("clone did not preserve modules and remap only portable default views: %+v / %+v", cloned.Modules, views)
	}

	// A definition change that breaks current project content is a conflict with that content.
	withoutFields := blueprint
	withoutFields.Types = slices.Clone(blueprint.Types)
	withoutFields.Types[0].FieldBindings = nil
	_, err = adoptDefinitionFixture(ctx, repo, actor, project.ID, config.Revision, withoutFields)
	requireDomainError(t, err, http.StatusConflict, "invalid_module_default_view")
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(actor), project.ID, "zhou"))
	invalid := config
	invalid.Modules = append(slices.Clone(config.Modules), configmodel.Module{ID: "stale", TypeID: "ticket", Name: "无效的新绑定", DefaultViewID: assigned.ID})
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, projectContent(invalid))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_module_default_view")

	reordered := slices.Clone(config.Modules)
	reordered[0], reordered[1] = reordered[1], reordered[0]
	config.Modules = reordered
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, projectContent(config))
	must(t, err)
	withoutTaskType := blueprint
	withoutTaskType.Types = blueprint.Types[:1]
	_, err = adoptDefinitionFixture(ctx, repo, actor, project.ID, config.Revision, withoutTaskType)
	requireDomainError(t, err, http.StatusConflict, "invalid_module")
	// Remove the type's navigation entry before removing the type from the definition.
	withoutDefects, err := repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, configmodel.ProjectContentInput{Revision: config.Revision, Modules: reordered[:2]})
	must(t, err)
	must(t, repo.Views.DeleteView(ctx, viewActor(actor), project.ID, wrongType.ID, wrongType.LifecycleRevision))
	blueprint.Types = blueprint.Types[:1]
	blueprint.Types[0].Name = "更新后的请求类型"
	config, err = adoptDefinitionFixture(ctx, repo, actor, project.ID, withoutDefects.Revision, blueprint)
	must(t, err)
	if !reflect.DeepEqual(config.Modules, reordered[:2]) {
		t.Fatalf("removing the type changed the remaining ordered bindings: %+v", config.Modules)
	}
	config.Modules[0].DefaultViewID = ""
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, projectContent(config))
	must(t, err)
	move = board.ViewInput
	move.Board = &viewsmodel.ProjectBoardViewSettings{}
	move.TypeID, move.GroupFieldID = "", ""
	board, err = repo.Views.UpdateView(ctx, viewActor(actor), project.ID, board.ID, viewsmodel.ProjectViewEditInput{ViewInput: move, Revision: board.SettingsRevision})
	must(t, err)
	must(t, repo.Views.DeleteView(ctx, viewActor(actor), project.ID, board.ID, board.LifecycleRevision))

	raceView, err := repo.Views.CreateView(ctx, viewActor(actor), project.ID, configmodel.ViewInput{
		Name: "并发绑定视图", TypeID: "ticket", Mode: "list", Visibility: "shared",
	})
	must(t, err)
	config.Modules[0].DefaultViewID = raceView.ID
	published, deleted := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := repo.Definition.PublishConfig(ctx, definitionActorForTest(actor), project.ID, projectContent(config))
		published <- err
	}()
	go func() {
		deleted <- repo.Views.DeleteView(ctx, viewActor(actor), project.ID, raceView.ID, raceView.LifecycleRevision)
	}()
	publishErr, deleteErr := <-published, <-deleted
	if publishErr == nil {
		requireDomainError(t, deleteErr, http.StatusConflict, "view_bound_to_module")
	} else {
		must(t, deleteErr)
		requireDomainError(t, publishErr, http.StatusBadRequest, "invalid_module_default_view")
	}
}

func TestDefinitionModuleScenariosOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}

	t.Run("configurable modules and template compatibility", func(t *testing.T) {
		exerciseModuleTemplateCompatibility(t, world, actor)
	})
	t.Run("module default view lifecycle", func(t *testing.T) {
		exerciseModuleDefaultViews(t, db, world, actor)
	})
	t.Run("module group visibility is separate from record access", func(t *testing.T) {
		exerciseModuleVisibilityGroups(t, db, world, actor)
	})
}
