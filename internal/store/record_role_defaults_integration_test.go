package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestProjectRoleDefaultsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "条件人员空间")
	must(t, err)
	configuration := recordFlowTestConfiguration()
	issue, child := &configuration.Types[0], &configuration.Types[2]
	condition := []store.ProjectFormCondition{{FieldID: "switch", Equals: json.RawMessage(`true`)}}
	issue.CreateFormID = "issue-role-create"
	issue.FieldBindings[3].WriteRoleIDs = []string{"qa"}
	issue.WorkflowSelectionRules = []store.WorkflowSelectionRule{{ID: "urgent", WorkflowID: "hotfix", Conditions: condition}}
	issue.RoleDefaultRules = []store.RoleDefaultRule{
		{ID: "urgent-qa", RoleID: "qa", BindingKey: "urgent-team", WorkflowID: "hotfix", Conditions: condition},
		{ID: "ordinary-qa", RoleID: "qa", BindingKey: "quality-team"},
		{ID: "urgent-developer", RoleID: "developer", BindingKey: "unbound-team", WorkflowID: "hotfix"},
		{ID: "ordinary-developer", RoleID: "developer", BindingKey: "delivery-team"},
	}
	child.CreateFormID = "task-role-create"
	child.RoleDefaultRules = []store.RoleDefaultRule{{ID: "child-qa", RoleID: "qa", BindingKey: "quality-team"}}
	configuration.Forms = append(configuration.Forms,
		store.ProjectForm{ID: issue.CreateFormID, Key: issue.CreateFormID, Name: "缺陷创建", TypeID: issue.ID, Context: "create",
			Fields: []store.ProjectFormField{{FieldID: "severity"}}, RequiredRoleIDs: []string{"qa"}},
		store.ProjectForm{ID: child.CreateFormID, Key: child.CreateFormID, Name: "工序创建", TypeID: child.ID, Context: "create",
			RequiredRoleIDs: []string{"qa"}},
	)
	taskTemplates := []store.TaskTemplate{{ID: "quality-pack", Name: "验证工序", ParentTypeID: issue.ID, Items: []store.TaskTemplateItem{
		{ID: "validation", TypeID: child.ID, Title: "验收", AssigneeRoleID: "qa"},
	}}}
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{Name: "可移植人员模板", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &configuration, TaskTemplates: &taskTemplates,
	})
	must(t, err)
	release, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
		})
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	project := createProject("采用映射的项目")
	other := createProject("同模板的独立项目")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, "zhou", "viewer")
	must(t, err)
	updateBindings := func(revision int64, urgentMember string) int64 {
		t.Helper()
		result, err := workItemServiceForTest(repo).ReplaceProjectRoleDefaultBindings(ctx, workItemActorForTest(owner), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
			ExpectedRevision: revision,
			Bindings: []workitemfixture.ProjectRoleDefaultBinding{
				{Key: "urgent-team", MemberIDs: []string{urgentMember}},
				{Key: "quality-team", MemberIDs: []string{owner.MemberID}},
				{Key: "delivery-team", MemberIDs: []string{editor.MemberID, owner.MemberID}},
			},
		})
		must(t, err)
		return result.Revision
	}
	zero := int64(0)
	initial := updateBindings(zero, editor.MemberID)
	form, err := readWorkItemCreateRecordForm(repo, ctx, editor, project.ID, issue.ID)
	must(t, err)
	if form.CanAssignRoles || form.RoleDefaultsRevision == nil || *form.RoleDefaultsRevision != initial || len(form.RoleDefinitions) != 2 ||
		len(form.RoleDefaultRules) != 4 || len(form.RoleDefaultBindings) != 3 || len(form.Fields) != 1 || string(form.ConditionValues["switch"]) != "true" {
		t.Fatalf("non-admin creation form is missing role-default rules, scoped binding data or hidden layout defaults: %+v", form)
	}
	otherForm, err := readWorkItemCreateRecordForm(repo, ctx, editor, other.ID, issue.ID)
	must(t, err)
	if otherForm.RoleDefaultsRevision == nil || *otherForm.RoleDefaultsRevision != zero || len(otherForm.RoleDefaultBindings) != 0 {
		t.Fatalf("a second project inherited mapped people from the same template: %+v", otherForm)
	}
	_, err = createRecordForTest(repo, ctx, editor, other.ID, store.CreateRecordInput{TypeID: issue.ID, Title: "人员未配置"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "create_form_required_role")

	counts := func() [3]int {
		t.Helper()
		var values [3]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2))`, owner.TenantID, project.ID).
			Scan(&values[0], &values[1], &values[2]))
		return values
	}
	before := counts()
	input := store.CreateRecordInput{TypeID: issue.ID, Title: "按条件分配人员", ExpectedRoleDefaultsRevision: &zero,
		TaskTemplate: &store.CreateRecordTaskTemplateInput{ID: "quality-pack"}}
	_, err = createRecordForTest(repo, ctx, editor, project.ID, input, "role-defaults-create")
	requireDomainError(t, err, http.StatusConflict, "stale_role_defaults_revision")
	input.ExpectedRoleDefaultsRevision = &initial
	input.Values = map[string]json.RawMessage{"memo": json.RawMessage(`"尝试创建时使用自动分配的角色写字段"`)}
	_, err = createRecordForTest(repo, ctx, editor, project.ID, input, "role-defaults-create")
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	input.Values = nil
	input.RoleAssignments = map[string][]string{"qa": {editor.MemberID}}
	_, err = createRecordForTest(repo, ctx, editor, project.ID, input, "role-defaults-create")
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	input.RoleAssignments = map[string][]string{"qa": {}}
	_, err = createRecordForTest(repo, ctx, owner, project.ID, input, "")
	requireDomainError(t, err, http.StatusBadRequest, "create_form_required_role")
	if after := counts(); after != before {
		t.Fatalf("rejected create wrote records, audits or events: %v -> %v", before, after)
	}
	input.RoleAssignments = nil
	first, err := createRecordForTest(repo, ctx, editor, project.ID, input, "role-defaults-create")
	must(t, err)
	if first.WorkflowID != "hotfix" || !slices.Equal(first.RoleAssignments["qa"], []string{editor.MemberID}) ||
		len(first.RoleAssignments["developer"]) != 0 || first.TaskTemplateApplication == nil || len(first.TaskTemplateApplication.TaskIDs) != 1 {
		t.Fatalf("ordered workflow-scoped rules or the inline child task failed: %+v", first)
	}
	createdChild, err := readWorkItemRecord(repo, ctx, owner, project.ID, first.TaskTemplateApplication.TaskIDs[0])
	must(t, err)
	if !slices.Equal(createdChild.AssigneeIDs, []string{editor.MemberID}) || !slices.Equal(createdChild.RoleAssignments["qa"], []string{owner.MemberID}) {
		t.Fatalf("inline child did not inherit parent role personnel and resolve its own role: %+v", createdChild)
	}
	detail, err := readWorkItemRecordDetailForm(repo, ctx, editor, project.ID, first.ID)
	must(t, err)
	if detail.RoleDefaultsRevision != nil || len(detail.RoleDefaultRules)+len(detail.RoleDefaultBindings) != 0 {
		t.Fatalf("detail form received create-only default configuration: %+v", detail)
	}
	changed, err := updateRecordForTest(repo, ctx, editor, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision,
		Values: map[string]json.RawMessage{"switch": json.RawMessage(`false`), "memo": json.RawMessage(`"持有角色后修改"`)},
	})
	must(t, err)
	if !slices.Equal(changed.RoleAssignments["qa"], []string{editor.MemberID}) {
		t.Fatalf("editing the selector recomputed existing role assignments: %+v", changed)
	}

	latest := updateBindings(initial, "zhou")
	input.ExpectedRoleDefaultsRevision = &latest
	replay, err := createRecordForTest(repo, ctx, editor, project.ID, input, "role-defaults-create")
	must(t, err)
	if replay.ID != first.ID || !slices.Equal(replay.RoleAssignments["qa"], []string{editor.MemberID}) {
		t.Fatalf("mapping edit changed a committed idempotent record: %+v", replay)
	}
	ordinary, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: issue.ID, Title: "手动选择常规流程", WorkflowID: "ordinary"}, "")
	must(t, err)
	if !slices.Equal(ordinary.RoleAssignments["qa"], []string{owner.MemberID}) || len(ordinary.RoleAssignments["developer"]) != 2 {
		t.Fatalf("manual workflow did not use the appropriate rule fallback and multiple-person assignment: %+v", ordinary)
	}
	manuallyAssigned, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: issue.ID, Title: "明确覆盖角色默认人员", WorkflowID: "ordinary", RoleAssignments: map[string][]string{"qa": {editor.MemberID}, "developer": {}},
	}, "")
	must(t, err)
	if !slices.Equal(manuallyAssigned.RoleAssignments["qa"], []string{editor.MemberID}) || len(manuallyAssigned.RoleAssignments["developer"]) != 0 {
		t.Fatalf("manual assignment or explicit empty assignment was overwritten: %+v", manuallyAssigned)
	}
	before = counts()
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, ordinary.ID, "quality-pack", store.ApplyTaskTemplateInput{ExpectedRoleDefaultsRevision: &initial})
	requireDomainError(t, err, http.StatusConflict, "stale_role_defaults_revision")
	if after := counts(); after != before {
		t.Fatalf("guarded standalone task template wrote partial state: %v -> %v", before, after)
	}
	applied, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, ordinary.ID, "quality-pack", store.ApplyTaskTemplateInput{ExpectedRoleDefaultsRevision: &latest})
	must(t, err)
	taskReplay, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, editor, project.ID, ordinary.ID, "quality-pack", store.ApplyTaskTemplateInput{ExpectedRoleDefaultsRevision: &initial})
	must(t, err)
	if len(applied.Items) != 1 || len(taskReplay.Items) != 1 || applied.Items[0].ID != taskReplay.Items[0].ID ||
		!slices.Equal(applied.Items[0].RoleAssignments["qa"], []string{owner.MemberID}) {
		t.Fatalf("standalone task role default or its idempotency guard failed: %+v / %+v", applied, taskReplay)
	}

	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	scopes := []string{"work_items:read", "work_items:write"}
	application, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.CreateApplicationInput{Name: "验证角色配置的应用", Scopes: scopes})
	must(t, err)
	credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: application.ID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, credential.Installation.ID, project.ID, "editor")
	must(t, err)
	token, err := openPlatformTestService(repo).IssueApplicationToken(ctx, credential.ClientID, credential.ClientSecret, nil)
	must(t, err)
	app, err := resolveOpenPlatformTestPrincipal(ctx, repo, token.AccessToken)
	must(t, err)
	appForm, err := readWorkItemCreateRecordForm(repo, ctx, app, project.ID, issue.ID)
	must(t, err)
	if appForm.CanAssignRoles || appForm.RoleDefaultsRevision != nil || len(appForm.RoleDefaultBindings)+len(appForm.RoleDefaultRules) != 0 {
		t.Fatalf("application received project roster mapping metadata: %+v", appForm)
	}
	appInput := store.CreateRecordInput{TypeID: issue.ID, Title: "应用创建的缺陷", RoleAssignments: map[string][]string{"qa": {editor.MemberID}}}
	_, err = createRecordForTest(repo, ctx, app, project.ID, appInput, "")
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	appInput.RoleAssignments = nil
	appCreated, err := createRecordForTest(repo, ctx, app, project.ID, appInput, "")
	must(t, err)
	if !slices.Equal(appCreated.RoleAssignments["qa"], []string{"zhou"}) {
		t.Fatalf("the configured role assignment was not applied to the application's record: %+v", appCreated)
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(owner), project.ID, "zhou"))
	_, err = createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: issue.ID, Title: "预览成员已退出", ExpectedRoleDefaultsRevision: &latest}, "")
	requireDomainError(t, err, http.StatusConflict, "stale_role_defaults_revision")
	_, err = createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: issue.ID, Title: "命中已解绑的规则"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "create_form_required_role")
}
