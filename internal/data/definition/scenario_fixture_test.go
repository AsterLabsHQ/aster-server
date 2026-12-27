package definition_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireDomainError(t *testing.T, err error, status int, code string) {
	t.Helper()
	problem, ok := errs.As(err)
	if !ok || problem.Status != status || problem.Code != code {
		t.Fatalf("wanted %s (%d), got %v", code, status, err)
	}
}

func requireStatus(t *testing.T, err error, status int) {
	t.Helper()
	problem, ok := errs.As(err)
	if !ok || problem.Status != status {
		t.Fatalf("expected status %d, got %v", status, err)
	}
}

func testSubject(actor testworld.Actor) authz.Subject {
	subject, _ := actor.AuthorizationSubject()
	return subject
}

func testBearer(actor testworld.Actor) authz.InstallationBearer {
	bearer, _ := actor.InstallationBearer()
	return bearer
}

func definitionActorForTest(actor testworld.Actor) configmodel.Actor {
	return configmodel.Actor{Subject: testSubject(actor), Bearer: testBearer(actor), RequestID: actor.RequestID}
}

func workItemActor(actor testworld.Actor) workitemmodel.Actor {
	return workitemmodel.Actor{Subject: testSubject(actor), Bearer: testBearer(actor), RequestID: actor.RequestID}
}

func viewActor(actor testworld.Actor) viewsmodel.Actor {
	return viewsmodel.Actor{Subject: testSubject(actor), Bearer: testBearer(actor), RequestID: actor.RequestID}
}

func crossSpaceActor(actor testworld.Actor) crossspacemodel.Actor {
	return crossspacemodel.Actor{TenantID: actor.TenantID, MemberID: actor.MemberID, AppID: actor.AppID,
		InstallationID: actor.InstallationID, RequestID: actor.RequestID, TokenDigest: testBearer(actor).TokenDigest()}
}

func workItemQueryCaller(actor testworld.Actor) workitemqueryfixture.Caller {
	if actor.IsApplication() {
		bearer := testBearer(actor)
		return workitemqueryfixture.InstallationCaller(bearer.Subject(), bearer.TokenDigest())
	}
	return workitemqueryfixture.MemberCaller(testSubject(actor))
}

func inProjectSpace(ctx context.Context, world *projectfixture.World, owner testworld.Actor, input configmodel.CreateProjectInput) (configmodel.CreateProjectInput, error) {
	if input.SpaceID != "" {
		return input, nil
	}
	actor := definitionActorForTest(owner)
	spaces, err := world.Definition.Spaces(ctx, actor)
	if err != nil {
		return input, err
	}
	name := strings.TrimSpace(input.Name)
	for _, space := range spaces {
		if space.Name == name && space.Role == "admin" {
			input.SpaceID = space.ID
			return input, nil
		}
	}
	space, err := world.Definition.CreateSpace(ctx, actor, name)
	input.SpaceID = space.ID
	return input, err
}

func createDefinitionProject(ctx context.Context, world *projectfixture.World, owner testworld.Actor, input configmodel.CreateProjectInput) (definitionmodel.Project, error) {
	input, err := inProjectSpace(ctx, world, owner, input)
	if err != nil {
		return definitionmodel.Project{}, err
	}
	return world.Definition.CreateProject(ctx, definitionActorForTest(owner), input)
}

func previewProjectInOwnSpace(world *projectfixture.World, ctx context.Context, owner testworld.Actor, input configmodel.CreateProjectInput) (definitionbiz.ProjectCreationPreview, error) {
	input, err := inProjectSpace(ctx, world, owner, input)
	if err != nil {
		return definitionbiz.ProjectCreationPreview{}, err
	}
	return world.Definition.PreviewProjectCreation(ctx, definitionActorForTest(owner), input)
}

func projectContent(config configmodel.ProjectConfig) configmodel.ProjectContentInput {
	return configmodel.ProjectContentInput{Revision: config.Revision, Modules: config.Modules, TaskTemplates: config.TaskTemplates,
		AutomationTemplates: config.AutomationTemplates, RecordNumberSeries: config.RecordNumberSeries}
}

func publishDefinitionTemplate(t *testing.T, world *projectfixture.World, owner testworld.Actor, spaceID string, config configmodel.ProjectDefinition) configmodel.ProjectTemplateRelease {
	t.Helper()
	ctx := t.Context()
	actor := definitionActorForTest(owner)
	tpl, err := projectfixture.PublishTemplate(ctx, world.Definition, actor, spaceID, config)
	must(t, err)
	release, err := world.Definition.TemplateRelease(ctx, actor, tpl.ID, tpl.Revision)
	must(t, err)
	return release
}

func saveNamedTemplateFixture(ctx context.Context, world *projectfixture.World, owner testworld.Actor, input configmodel.CreateTemplateInput, config configmodel.ProjectDefinition) (configmodel.ProjectTemplateDraft, error) {
	actor := definitionActorForTest(owner)
	input.DraftOnly = true
	template, err := world.Definition.CreateTemplate(ctx, actor, input)
	if err != nil {
		return configmodel.ProjectTemplateDraft{}, err
	}
	return saveTemplateFixture(ctx, world, actor, template.ID, config)
}

func saveTemplateFixture(ctx context.Context, world *projectfixture.World, owner configmodel.Actor, templateID string, config configmodel.ProjectDefinition) (configmodel.ProjectTemplateDraft, error) {
	draft, err := world.Definition.TemplateDraft(ctx, owner, templateID)
	if err != nil {
		return configmodel.ProjectTemplateDraft{}, err
	}
	return world.Definition.SaveTemplateDraft(ctx, owner, templateID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, Description: draft.Description, Definition: &config,
	})
}

func foreignDefinitionAdmin(t *testing.T, world *projectfixture.World) testworld.Actor {
	t.Helper()
	id := uuid.NewString()
	tenant, err := world.Identity.CreateTenant(t.Context(), identityfixture.CreateTenantInput{
		Slug: "studio-" + id, Name: "另一家工作室",
		OwnerEmail: "admin-" + id + "@studio.example", OwnerName: "另一位管理员",
	})
	must(t, err)
	return testworld.Actor{TenantID: tenant.TenantID, MemberID: tenant.MemberID}
}

func convertViewSettings(settings projectfixture.ReadViewSettings) (viewsmodel.SavedView, error) {
	encoded, err := json.Marshal(settings.SavedView)
	if err != nil {
		return viewsmodel.SavedView{}, err
	}
	var view viewsmodel.SavedView
	if err := json.Unmarshal(encoded, &view); err != nil {
		return viewsmodel.SavedView{}, err
	}
	view.SettingsRevision = viewsmodel.ProjectViewSettingsRevision(settings.Revision)
	view.MembershipRevision = viewsmodel.ProjectViewMembershipRevision(settings.MembershipRevision)
	view.LifecycleRevision = viewsmodel.ProjectViewLifecycleRevision(settings.LifecycleRevision)
	view.CanAddFixedMembers = settings.CanAddFixedMembers
	return view, nil
}

func readTemplateViews(ctx context.Context, world *projectfixture.World, subject authz.Subject, projectID string) ([]viewsmodel.SavedView, error) {
	settings, err := world.ViewsRead.Views(ctx, subject, projectID)
	if err != nil {
		return nil, err
	}
	result := make([]viewsmodel.SavedView, 0, len(settings))
	for _, item := range settings {
		view, err := convertViewSettings(item)
		if err != nil {
			return nil, err
		}
		result = append(result, view)
	}
	return result, nil
}

func readTemplateView(ctx context.Context, world *projectfixture.World, subject authz.Subject, projectID, viewID string) (viewsmodel.SavedView, error) {
	settings, err := world.ViewsRead.View(ctx, subject, projectID, viewID)
	if err != nil {
		return viewsmodel.SavedView{}, err
	}
	return convertViewSettings(settings)
}

func lifecycleFixtureRevision(t *testing.T, world *projectfixture.World, owner testworld.Actor, projectID, recordID string) workitemmodel.WorkItemRevision {
	t.Helper()
	actor := workItemActor(owner)
	record, err := world.WorkItems.Record(t.Context(), actor, projectID, recordID)
	if err == nil && record.WorkItemRevision.Valid() {
		return record.WorkItemRevision
	}
	for cursor := ""; ; {
		page, err := world.WorkItems.ArchivedRecords(t.Context(), actor, projectID, workitemmodel.RecordPageQuery{Cursor: cursor})
		must(t, err)
		for _, item := range page.Items {
			if item.ID == recordID && item.WorkItemRevision.Valid() {
				return item.WorkItemRevision
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			t.Fatalf("no scoped revision for work item %s", recordID)
		}
	}
}

func requireNodeState(t *testing.T, flow configmodel.RecordNodeFlow, nodeID, expected string) configmodel.RecordNode {
	t.Helper()
	index := slices.IndexFunc(flow.Nodes, func(item configmodel.RecordNode) bool { return item.NodeID == nodeID })
	if index < 0 || flow.Nodes[index].State != expected {
		t.Fatalf("expected node %s to be %s, got %+v", nodeID, expected, flow.Nodes)
	}
	return flow.Nodes[index]
}

func requireNodeAttempt(t *testing.T, flow configmodel.RecordNodeFlow, nodeID string, attempt int) configmodel.RecordNodeAttempt {
	t.Helper()
	index := slices.IndexFunc(flow.Attempts, func(item configmodel.RecordNodeAttempt) bool { return item.NodeID == nodeID && item.Attempt == attempt })
	if index < 0 {
		t.Fatalf("expected attempt %d of node %s, got %+v", attempt, nodeID, flow.Attempts)
	}
	return flow.Attempts[index]
}

func rollupFixture() configmodel.ProjectDefinition {
	viaGate := []configmodel.ProjectRollupHop{{RelationID: "portfolio-gates", Direction: "forward"}, {RelationID: "work-gates", Direction: "reverse"}}
	direct := []configmodel.ProjectRollupHop{{RelationID: "portfolio-work", Direction: "forward"}}
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "portfolio", Key: "portfolio", Name: "组合"},
			{ID: "gate", Key: "gate", Name: "审批入口", Visibility: "participants"},
			{ID: "work", Key: "work", Name: "工作项", RoleIDs: []string{"finance"}, WorkflowIDs: []string{"delivery"}, DefaultWorkflowID: "delivery",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "amount", ReadRoleIDs: []string{"finance"}}}},
			{ID: "task", Key: "task", Name: "子任务", IsTask: true},
			{ID: "other-task", Key: "other-task", Name: "其他子任务", IsTask: true},
		},
		Fields: []configmodel.ProjectField{{ID: "amount", Key: "amount", Name: "金额", Kind: "number"}},
		Roles:  []configmodel.ProjectRoleDefinition{{ID: "finance", Key: "finance", Name: "财务"}},
		Workflows: []configmodel.ProjectWorkflow{{ID: "delivery", Key: "delivery", Name: "交付", InitialStatusID: "waiting",
			Statuses: []configmodel.WorkflowStatus{{ID: "waiting", Name: "未开始", Category: "todo"}, {ID: "doing", Name: "进行中", Category: "in_progress"},
				{ID: "finished", Name: "已完成", Category: "done"}},
			Transitions: []configmodel.ProjectWorkflowTransition{{From: "waiting", To: "doing"}, {From: "waiting", To: "finished"}},
		}},
		Relations: []configmodel.Relation{
			{ID: "portfolio-gates", Name: "组合的入口", ReverseName: "入口的组合", SourceTypeID: "portfolio", TargetTypeID: "gate"},
			{ID: "work-gates", Name: "工作的入口", ReverseName: "入口的工作", SourceTypeID: "work", TargetTypeID: "gate"},
			{ID: "portfolio-work", Name: "组合的工作", ReverseName: "工作的组合", SourceTypeID: "portfolio", TargetTypeID: "work"},
		},
		Rollups: []configmodel.ProjectRollup{
			{ID: "visible-count", Name: "关联工作数", SourceTypeID: "portfolio", Path: viaGate, Operation: "count"},
			{ID: "visible-amount", Name: "关联金额", SourceTypeID: "portfolio", Path: viaGate, Operation: "sum", FieldID: "amount"},
			{ID: "visible-status", Name: "关联状态分类", SourceTypeID: "portfolio", Path: viaGate, Operation: "status_counts"},
			{ID: "direct-count", Name: "直接工作数", SourceTypeID: "portfolio", Path: direct, Operation: "count"},
			{ID: "direct-amount", Name: "直接金额", SourceTypeID: "portfolio", Path: direct, Operation: "sum", FieldID: "amount"},
			{ID: "children-count", Name: "子任务数量", SourceTypeID: "portfolio", Path: []configmodel.ProjectRollupHop{{Kind: "children", TypeID: "task"}}, Operation: "count"},
		},
	}
}

func assertCatalogSearchTitle(t *testing.T, db *sql.DB, tenantID, projectID, kind, objectID, expected string) {
	t.Helper()
	var indexed string
	must(t, db.QueryRowContext(t.Context(), `SELECT COALESCE((SELECT content FROM search_documents
		WHERE (tenant_id,object_kind,object_id,fragment_kind,fragment_id)=($1,$2,$3,'title','')
		AND project_id IS NOT DISTINCT FROM NULLIF($4,'')), '')`, tenantID, kind, objectID, projectID).Scan(&indexed))
	if indexed != expected {
		t.Fatalf("indexed %s title for %s = %q, want %q", kind, objectID, indexed, expected)
	}
}

func createLinkTestProject(t *testing.T, repo *projectfixture.World, owner testworld.Actor, name string) definitionmodel.Project {
	t.Helper()
	ctx := t.Context()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), name)
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{ID: "private-case", Key: "private-case", Name: "仅参与者案件",
		Visibility: "participants", RoleIDs: []string{"qa"}})
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: "aa_private", Name: "受限案件", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "private-case"},
		configmodel.Relation{ID: "ab_archive", Name: "历史需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement"},
		configmodel.Relation{ID: "yy_related", Name: "类似缺陷", ReverseName: "被关联缺陷", SourceTypeID: "bug", TargetTypeID: "bug"},
		configmodel.Relation{ID: "zz_secondary", Name: "次要缺陷", ReverseName: "次要关联", SourceTypeID: "bug", TargetTypeID: "bug"},
	)
	release := publishDefinitionTemplate(t, repo, owner, space.ID, draft)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{
		Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	return project
}

func stageDefinitionFixture(ctx context.Context, world *projectfixture.World, owner testworld.Actor, projectID string, revision int64, configuration configmodel.ProjectDefinition) (configmodel.ProjectDefinitionDraft, error) {
	actor := definitionActorForTest(owner)
	current, err := world.Definition.ProjectDefinitionDraft(ctx, actor, projectID)
	if err != nil {
		return configmodel.ProjectDefinitionDraft{}, err
	}
	return world.Definition.SaveProjectDefinitionDraft(ctx, actor, projectID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: revision, Configuration: configuration,
	})
}

func adoptDefinitionFixture(ctx context.Context, world *projectfixture.World, owner testworld.Actor, projectID string, revision int64, configuration configmodel.ProjectDefinition) (configmodel.ProjectConfig, error) {
	draft, err := stageDefinitionFixture(ctx, world, owner, projectID, revision, configuration)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	return world.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), projectID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
}

func installConfigurationTestApp(t *testing.T, world *projectfixture.World, admin testworld.Actor, name string) testworld.Actor {
	t.Helper()
	ctx := t.Context()
	scopes := []string{"projects:read"}
	app, err := world.OpenPlatform.CreateApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{
		Name: name, Visibility: "private", Scopes: scopes,
	})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{
		ApplicationID: app.ID, Scopes: scopes,
	})
	must(t, err)
	token, err := world.OpenPlatform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, nil)
	must(t, err)
	bearer, err := world.OpenPlatform.ResolveApplicationToken(ctx, token.AccessToken)
	must(t, err)
	return testworld.ObserveActor(bearer.Subject(), bearer, "event-subscription-integration")
}

func planningActor(actor testworld.Actor) planningmodel.Actor {
	return planningmodel.Actor{Subject: testSubject(actor), Bearer: testBearer(actor), RequestID: actor.RequestID}
}

func planRootRevisionFixture(t *testing.T, world *projectfixture.World, owner testworld.Actor, projectID, recordID string) planningmodel.WorkItemRevision {
	t.Helper()
	return planningmodel.WorkItemRevision(lifecycleFixtureRevision(t, world, owner, projectID, recordID))
}

func planSettingsRevisionFixture(t *testing.T, world *projectfixture.World, owner testworld.Actor, projectID, recordID string) planningmodel.PlanSettingsRevision {
	t.Helper()
	plan, err := world.Planning.RecordPlan(t.Context(), planningActor(owner), projectID, recordID)
	must(t, err)
	if plan.Settings.FullRevision == nil {
		t.Fatalf("no editable plan settings revision for work item %s", recordID)
	}
	return *plan.Settings.FullRevision
}

func nodeActionFixtureRevision(t *testing.T, nodes workitemfixture.NativeNodeFixture, owner testworld.Actor, projectID, recordID, nodeID string) workitemmodel.RecordNodeRevision {
	t.Helper()
	flow, err := nodes.RecordNodeFlow(t.Context(), workItemActor(owner), projectID, recordID)
	must(t, err)
	revision := requireNodeState(t, flow, nodeID, "active").ActionRevision
	if !revision.Valid() {
		t.Fatalf("no action revision for node %s in work item %s", nodeID, recordID)
	}
	return revision
}

func batchWorkflowMigrationConfiguration() configmodel.ProjectDefinition {
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "delivery", Key: "delivery", Name: "交付事项", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "evidence"}},
				RoleIDs: []string{"lead", "qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"},
			{ID: "issue", Key: "issue", Name: "缺陷", WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow"},
		},
		Fields: []configmodel.ProjectField{{ID: "evidence", Key: "evidence", Name: "验证记录", Kind: "text"}},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "负责人"},
			{ID: "qa", Key: "qa", Name: "验证人", Multiple: true},
		},
		Workflows: []configmodel.ProjectWorkflow{
			{ID: "delivery-flow", Key: "delivery-flow", Name: "交付流程", InitialStatusID: "draft", Statuses: []configmodel.WorkflowStatus{
				{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "building", Name: "处理中", Category: "in_progress"},
				{ID: "released", Name: "已交付", Category: "done"},
			}, NodeFlow: &configmodel.ProjectNodeFlow{
				StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
				Nodes: []configmodel.ProjectWorkflowNode{
					{ID: "intake", Name: "受理", Completion: "any", RoleIDs: []string{"lead"}},
					{ID: "review", Name: "会签", Completion: "all", RoleIDs: []string{"qa"}},
				},
				Edges: []configmodel.ProjectNodeEdge{{From: "intake", To: "review"}},
			}},
			{ID: "issue-flow", Key: "issue-flow", Name: "缺陷流程", InitialStatusID: "open", Statuses: []configmodel.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "reviewing", Name: "验证中", Category: "in_progress"},
				{ID: "closed", Name: "已关闭", Category: "done"},
			}, Transitions: []configmodel.ProjectWorkflowTransition{{From: "open", To: "reviewing"}, {From: "reviewing", To: "closed"}}},
		},
		Forms: []configmodel.ProjectForm{{ID: "evidence-form", Key: "evidence-form", Name: "验证记录表单", TypeID: "delivery",
			Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "evidence", Required: true}}}},
	}
}

func publishProjectDefinition(ctx context.Context, world *projectfixture.World, owner testworld.Actor, projectID string, configuration configmodel.ProjectDefinition) (configmodel.ProjectConfig, error) {
	current, err := world.Definition.Config(ctx, definitionActorForTest(owner), projectID)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	return adoptDefinitionFixture(ctx, world, owner, projectID, current.Revision, configuration)
}

func editProjectDefinition(ctx context.Context, world *projectfixture.World, owner testworld.Actor, projectID string, edit func(*configmodel.ProjectDefinition)) (configmodel.ProjectConfig, error) {
	actor := definitionActorForTest(owner)
	draft, err := world.Definition.ProjectDefinitionDraft(ctx, actor, projectID)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	edit(&draft.Configuration)
	return adoptDefinitionFixture(ctx, world, owner, projectID, draft.BaseProjectRevision, draft.Configuration)
}

func reviseWorkflow(workflow *configmodel.ProjectWorkflow) {
	workflow.Statuses = slices.Clone(workflow.Statuses)
	workflow.Statuses[0].Name += "（新版）"
}

func currentWorkItemRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) workitemmodel.WorkItemRevision {
	t.Helper()
	record, err := world.WorkItems.Record(t.Context(), workItemActor(actor), projectID, recordID)
	must(t, err)
	if !record.WorkItemRevision.Valid() {
		t.Fatalf("no valid work item revision for %s", recordID)
	}
	return record.WorkItemRevision
}

func permissionGroupFixture(t *testing.T, world *projectfixture.World, admin testworld.Actor) testworld.Actor {
	t.Helper()
	must(t, world.BootstrapTenantAdmin(t.Context(), admin.TenantID, admin.MemberID))
	return foreignDefinitionAdmin(t, world)
}

func automationActor(actor testworld.Actor) automationmodel.Actor {
	return automationmodel.Actor{TenantID: actor.TenantID, MemberID: actor.MemberID, AppID: actor.AppID,
		InstallationID: actor.InstallationID, RequestID: actor.RequestID, TokenDigest: testBearer(actor).TokenDigest()}
}

func openPlatformEventActor(actor testworld.Actor) openplatformfixture.EventActor {
	return openplatformfixture.EventActor{Subject: testSubject(actor), Bearer: testBearer(actor)}
}

const unrelatedNodeFixtureRevision workitemmodel.RecordNodeRevision = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

func installLinkTestApplication(t *testing.T, world *projectfixture.World, owner testworld.Actor, project definitionmodel.Project,
	name, role string, scopes []string,
) openplatformfixture.ApplicationInstallationCredential {
	t.Helper()
	ctx := t.Context()
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	app, err := world.OpenPlatform.CreateApplication(ctx, testSubject(owner), owner.RequestID,
		openplatformfixture.CreateApplicationInput{Name: name, Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, testSubject(owner), owner.RequestID,
		openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(owner), owner.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: role, AutomationAssign: false})
	must(t, err)
	return credential
}

func issueEventTestPrincipal(t *testing.T, world *projectfixture.World, credential openplatformfixture.ApplicationInstallationCredential, scopes []string) testworld.Actor {
	t.Helper()
	ctx := t.Context()
	token, err := world.OpenPlatform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, scopes)
	must(t, err)
	bearer, err := world.OpenPlatform.ResolveApplicationToken(ctx, token.AccessToken)
	must(t, err)
	return testworld.ObserveActor(bearer.Subject(), bearer, "event-subscription-integration")
}

func hierarchyTreeDefinition() configmodel.ProjectDefinition {
	return configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "issue", Key: "issue", Name: "工作项"},
			{ID: "task", Key: "task", Name: "任务", IsTask: true},
		},
		Relations: []configmodel.Relation{{ID: "sub-issue", Name: "子项", ReverseName: "父项",
			SourceTypeID: "issue", TargetTypeID: "issue", Hierarchy: true}},
		HierarchyTrees: []configmodel.ProjectHierarchyTree{
			{ID: "delivery", Name: "交付层级", RootTypeID: "issue", Levels: []configmodel.ProjectHierarchyTreeLevel{
				{Kind: "hierarchy", TypeID: "issue", RelationID: "sub-issue"},
				{Kind: "hierarchy", TypeID: "issue", RelationID: "sub-issue"},
				{Kind: "task", TypeID: "task"},
			}},
			{ID: "single", Name: "根层工作项", RootTypeID: "issue", Levels: []configmodel.ProjectHierarchyTreeLevel{}},
		},
	}
}

func projectViewTombstoneRevisionFixture(t *testing.T, repo *projectfixture.World, actor testworld.Actor, projectID, viewID string) viewsmodel.ProjectViewLifecycleRevision {
	t.Helper()
	page, err := repo.Views.ViewRecycleBin(t.Context(), viewActor(actor), projectID, workitemmodel.RecordPageQuery{Limit: 100})
	must(t, err)
	for _, entry := range page.Items {
		if entry.ID == viewID && viewsmodel.ValidProjectViewLifecycleRevision(entry.Revision) {
			return entry.Revision
		}
	}
	t.Fatalf("deleted view %s did not have a lifecycle proof", viewID)
	return ""
}
