package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseTaskTemplateRoleWorkflows(t *testing.T, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "角色指派与子任务流程")
	must(t, err)
	initialDraft, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, taskTemplateRoleWorkflowConfiguration())
	must(t, err)
	firstRelease, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, initialDraft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "交付任务角色映射", SpaceID: space.ID}, firstRelease.Revision)
	must(t, err)
	for _, id := range []string{"lin", "zhou", "chen"} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, id, "editor")
		must(t, err)
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{
		{ID: "inherited", Name: "从父项继承执行人", ParentTypeID: "deliverable", DefaultOnCreate: true, Items: []store.TaskTemplateItem{
			{ID: "build", TypeID: "task", Title: "实施", AssigneeRoleID: "builders"},
			{ID: "check", TypeID: "task", Title: "审验", AssigneeRoleID: "reviewer", WorkflowID: "verification", DependsOn: []string{"build"}},
			{ID: "clear", TypeID: "task", Title: "暂不指派", AssigneeRoleID: "builders"},
			{ID: "fallback", TypeID: "task", Title: "协调", AssigneeRoleID: "coordinator"},
		}},
		{ID: "public", Name: "开放流程任务", ParentTypeID: "deliverable", Items: []store.TaskTemplateItem{
			{ID: "review", TypeID: "task", Title: "无人员绑定的审验", WorkflowID: "verification"},
		}},
	}
	item := &config.TaskTemplates[0].Items[1]
	item.AssigneeRoleID = "other-role"
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_assignee_role")
	item.AssigneeRoleID, item.WorkflowID = "reviewer", "foreign-workflow"
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_workflow")
	item.WorkflowID = "already-started"
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_dependency")
	item.WorkflowID = "verification"
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)

	initialRoles := map[string][]string{"builders": {"zhou", "lin"}, "reviewer": {"chen"}}
	reassignedRoles := map[string][]string{"builders": {"chen"}, "reviewer": {"lin"}, "coordinator": {"zhou"}}
	noAssignees := []string{}
	itemAssignments := map[string]store.TaskTemplateItemAssignments{"clear": {AssigneeIDs: &noAssignees}}
	sharedAssignees := []string{admin.MemberID}
	create := store.CreateRecordInput{TypeID: "deliverable", Title: "自动指派的交付项", RoleAssignments: initialRoles,
		TaskTemplate: &store.CreateRecordTaskTemplateInput{AssigneeIDs: sharedAssignees, ItemAssignments: itemAssignments},
	}
	parent, err := createRecordForTest(repo, ctx, admin, project.ID, create, "inherit-with-parent")
	must(t, err)
	childIDs := requireCreatedTaskPack(t, parent, "inherited", 4)
	readChildren := func(projectID string, ids []string) []store.Record {
		t.Helper()
		children := make([]store.Record, 0, len(ids))
		for _, id := range ids {
			record, err := readWorkItemRecord(repo, ctx, admin, projectID, id)
			must(t, err)
			children = append(children, record)
		}
		return children
	}
	children := readChildren(project.ID, childIDs)
	assertRoleWorkflowChildren(t, children, parent.ID, "review-ready", [][]string{{"lin", "zhou"}, {"chen"}, {}, sharedAssignees})
	progress := "verified"
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, children[1].ID, store.UpdateRecordInput{Revision: children[1].Revision, Status: &progress})
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, parent.ID, store.UpdateRecordInput{Revision: parent.Revision, RoleAssignments: reassignedRoles})
	must(t, err)
	replayedParent, err := createRecordForTest(repo, ctx, admin, project.ID, create, "inherit-with-parent")
	must(t, err)
	if replayedParent.ID != parent.ID || !slices.Equal(requireCreatedTaskPack(t, replayedParent, "inherited", 4), childIDs) {
		t.Fatalf("parent role reassignment changed replayed creation receipt: %+v", replayedParent)
	}
	assertRoleWorkflowChildren(t, readChildren(project.ID, childIDs), parent.ID, "review-ready", [][]string{{"lin", "zhou"}, {"chen"}, {}, sharedAssignees})

	manualParent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "deliverable", Title: "稍后套用模板", RoleAssignments: initialRoles,
		TaskTemplate: &store.CreateRecordTaskTemplateInput{Skip: true},
	}, "")
	must(t, err)
	manualInput := store.ApplyTaskTemplateInput{AssigneeIDs: sharedAssignees, ItemAssignments: itemAssignments}
	manual, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, manualParent.ID, "inherited", manualInput)
	must(t, err)
	assertRoleWorkflowChildren(t, manual.Items, manualParent.ID, "review-ready", [][]string{{"lin", "zhou"}, {"chen"}, {}, sharedAssignees})
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, manualParent.ID, store.UpdateRecordInput{Revision: manualParent.Revision, RoleAssignments: reassignedRoles})
	must(t, err)
	manualReplay, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, manualParent.ID, "inherited", manualInput)
	must(t, err)
	assertRoleWorkflowChildren(t, manualReplay.Items, manualParent.ID, "review-ready", [][]string{{"lin", "zhou"}, {"chen"}, {}, sharedAssignees})
	for i, task := range manual.Items {
		if manualReplay.Items[i].ID != task.ID {
			t.Fatalf("manual retry recreated %s after role assignment changed", task.ID)
		}
	}

	t.Run("template copies configuration without copying people", func(t *testing.T) {
		exerciseInheritedTaskTemplateCopy(t, repo, admin, project, config)
	})
	t.Run("application cannot select a task template that inherits people", func(t *testing.T) {
		exerciseInheritedTaskTemplateApplicationACL(t, repo, admin, project)
	})
	t.Run("deactivated role holders are not inherited", func(t *testing.T) {
		exerciseInheritedTaskTemplateInactiveMembers(t, repo, admin, project, initialRoles)
	})
	t.Run("release adoption validates role and workflow dependencies and pins existing tasks", func(t *testing.T) {
		exerciseInheritedTaskTemplateAdoption(t, repo, admin, space, project, config, children[1], reassignedRoles)
	})
}

func taskTemplateRoleWorkflowConfiguration() store.ProjectDefinition {
	workflow := func(id, name, initial, category, final string) store.ProjectWorkflow {
		return store.ProjectWorkflow{ID: id, Key: id, Name: name, InitialStatusID: initial,
			Statuses:    []store.WorkflowStatus{{ID: initial, Name: "初始", Category: category}, {ID: final, Name: "完成", Category: "done"}},
			Transitions: []store.ProjectWorkflowTransition{{From: initial, To: final}},
		}
	}
	return store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "deliverable", Key: "deliverable", Name: "交付项", RoleIDs: []string{"builders", "reviewer", "coordinator"}},
			{ID: "task", Key: "task", Name: "通用交付任务", IsTask: true, WorkflowIDs: []string{"standard", "verification", "already-started"}, DefaultWorkflowID: "standard"},
			{ID: "unrelated", Key: "unrelated", Name: "不适用角色及流程的工作项", RoleIDs: []string{"other-role"}, WorkflowIDs: []string{"foreign-workflow"}, DefaultWorkflowID: "foreign-workflow"},
		},
		Roles: []store.ProjectRoleDefinition{
			{ID: "builders", Key: "builders", Name: "多人实施", Multiple: true},
			{ID: "reviewer", Key: "reviewer", Name: "验收"},
			{ID: "coordinator", Key: "coordinator", Name: "协调"},
			{ID: "other-role", Key: "other-role", Name: "其他类型才配置的角色"},
		},
		Workflows: []store.ProjectWorkflow{
			workflow("standard", "常规流程", "ready", "todo", "completed"),
			workflow("verification", "验收流程", "review-ready", "todo", "verified"),
			workflow("already-started", "已开始流程", "started", "in_progress", "resolved"),
			workflow("foreign-workflow", "其他类型的流程", "other-ready", "todo", "other-done"),
		},
	}
}

func assertRoleWorkflowChildren(t *testing.T, children []store.Record, parentID string, reviewStatus string, expectedAssignees [][]string) {
	t.Helper()
	if len(children) != len(expectedAssignees) {
		t.Fatalf("task template generated %d children, want %d", len(children), len(expectedAssignees))
	}
	for i, child := range children {
		workflowID, status := "standard", "ready"
		if i == 1 {
			workflowID, status = "verification", reviewStatus
			if !slices.Equal(child.PredecessorIDs, []string{children[0].ID}) {
				t.Fatalf("selected child workflow lost predecessor: %+v", child)
			}
		}
		if child.OwnerID != parentID || child.WorkflowID != workflowID || child.Status != status ||
			!slices.Equal(child.AssigneeIDs, expectedAssignees[i]) {
			t.Fatalf("wrong generated task %d, expected flow=%q status=%q assignees=%v, got %+v", i, workflowID, status, expectedAssignees[i], child)
		}
	}
}

func exerciseInheritedTaskTemplateCopy(t *testing.T, repo *store.Store, admin store.Principal, project store.Project, sourceConfig store.ProjectConfig) {
	t.Helper()
	ctx := t.Context()
	projectTemplate, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{ProjectID: project.ID, Name: "角色化交付模板"})
	must(t, err)
	clone, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "角色化交付副本", SpaceID: project.SpaceID,
		TemplateID: projectTemplate.ID, TemplateRevision: projectTemplate.Revision,
	})
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), clone.ID)
	must(t, err)
	if len(config.TaskTemplates) != 2 || !config.TaskTemplates[0].DefaultOnCreate ||
		config.TaskTemplates[0].Items[1].AssigneeRoleID != "reviewer" || config.TaskTemplates[0].Items[1].WorkflowID != "verification" {
		t.Fatalf("cloning lost portable role or workflow configuration: %+v", config.TaskTemplates)
	}
	workspace, err := readWorkItemWorkspace(repo, ctx, admin, clone.ID)
	must(t, err)
	if len(workspace.Records) != 0 || len(workspace.Members) != 1 || workspace.Members[0].ID != admin.MemberID {
		t.Fatalf("copied template carried source business records or people: %+v", workspace)
	}
	// A role binding in the template is resolved against new local instances only.
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), clone.ID, "fang", "editor")
	must(t, err)
	parent, err := createRecordForTest(repo, ctx, admin, clone.ID, store.CreateRecordInput{TypeID: "deliverable", Title: "克隆项目的交付项",
		RoleAssignments: map[string][]string{"reviewer": {"fang"}},
	}, "")
	must(t, err)
	ids := requireCreatedTaskPack(t, parent, "inherited", 4)
	children := make([]store.Record, 0, len(ids))
	for _, id := range ids {
		child, err := readWorkItemRecord(repo, ctx, admin, clone.ID, id)
		must(t, err)
		children = append(children, child)
	}
	assertRoleWorkflowChildren(t, children, parent.ID, "review-ready", [][]string{{}, {"fang"}, {}, {}})
}

func exerciseInheritedTaskTemplateApplicationACL(t *testing.T, repo *store.Store, admin store.Principal, project store.Project) {
	t.Helper()
	ctx := t.Context()
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, repo, admin, project, "无人员指派应用", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	catalog, err := store.PlanningForTest(repo).TaskTemplateCatalog(ctx, app, project.ID)
	must(t, err)
	if len(catalog.Items) != 1 || catalog.Items[0].ID != "public" || catalog.Items[0].Items[0].WorkflowID != "verification" {
		t.Fatalf("application catalog should offer only the template without inherited assignees: %+v", catalog)
	}
	create := store.CreateRecordInput{TypeID: "deliverable", Title: "应用创建无人员绑定的交付项"}
	_, err = createRecordForTest(repo, ctx, app, project.ID, create, "app-safe-alternate")
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	create.TaskTemplate = &store.CreateRecordTaskTemplateInput{ID: "inherited"}
	_, err = createRecordForTest(repo, ctx, app, project.ID, create, "app-safe-alternate")
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	create.TaskTemplate = &store.CreateRecordTaskTemplateInput{ID: "public"}
	public, err := createRecordForTest(repo, ctx, app, project.ID, create, "app-safe-alternate")
	must(t, err)
	childIDs := requireCreatedTaskPack(t, public, "public", 1)
	child, err := readWorkItemRecord(repo, ctx, app, project.ID, childIDs[0])
	must(t, err)
	if child.WorkflowID != "verification" || child.Status != "review-ready" || len(child.AssigneeIDs) != 0 {
		t.Fatalf("safe application override failed to use the selected flow without assigning people: %+v", child)
	}
	create.TaskTemplate = &store.CreateRecordTaskTemplateInput{Skip: true}
	skipped, err := createRecordForTest(repo, ctx, app, project.ID, create, "app-skip-inherited")
	must(t, err)
	if skipped.TaskTemplateApplication != nil {
		t.Fatalf("application skip instantiated an inherited template: %+v", skipped)
	}
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, app, project.ID, skipped.ID, "inherited", store.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	batch, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, app, project.ID, skipped.ID, "public", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(batch.Items) != 1 || batch.Items[0].WorkflowID != "verification" || len(batch.Items[0].AssigneeIDs) != 0 {
		t.Fatalf("application was unable to apply the safe pack: %+v", batch)
	}
}

func exerciseInheritedTaskTemplateInactiveMembers(t *testing.T, repo *store.Store, admin store.Principal, project store.Project, roles map[string][]string) {
	t.Helper()
	ctx := t.Context()
	parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "deliverable", Title: "角色成员停用后的指派",
		RoleAssignments: roles, TaskTemplate: &store.CreateRecordTaskTemplateInput{Skip: true},
	}, "")
	must(t, err)
	for _, id := range []string{"zhou", "chen"} {
		_, err := identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, id, false)
		must(t, err)
		defer func() {
			_, err := identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, id, true)
			must(t, err)
		}()
	}
	shared := []string{admin.MemberID}
	disabled := []string{"chen"}
	application := store.ApplyTaskTemplateInput{AssigneeIDs: shared,
		ItemAssignments: map[string]store.TaskTemplateItemAssignments{"check": {AssigneeIDs: &disabled}},
	}
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, "inherited", application)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_assignee")
	application.ItemAssignments = nil
	result, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, "inherited", application)
	must(t, err)
	assertRoleWorkflowChildren(t, result.Items, parent.ID, "review-ready", [][]string{{"lin"}, shared, {"lin"}, shared})
}

func exerciseInheritedTaskTemplateAdoption(t *testing.T, repo *store.Store, admin store.Principal, space store.Space, project store.Project,
	config store.ProjectConfig, pinnedChild store.Record, currentRoles map[string][]string) {
	t.Helper()
	ctx := t.Context()
	publish := func(edit func(*store.ProjectDefinition)) definitionVersion {
		t.Helper()
		current, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
		must(t, err)
		draft := taskTemplateRoleWorkflowConfiguration()
		draft.Revision = current.Revision
		edit(&draft)
		draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
		must(t, err)
		release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
		must(t, err)
		return release
	}
	for _, test := range []struct {
		code string
		edit func(*store.ProjectDefinition)
	}{
		{"invalid_task_template_assignee_role", func(draft *store.ProjectDefinition) {
			draft.Types[0].RoleIDs = []string{"builders", "coordinator"}
		}},
		{"invalid_task_template_workflow", func(draft *store.ProjectDefinition) {
			draft.Types[1].WorkflowIDs = []string{"standard", "already-started"}
		}},
		{"invalid_task_template_dependency", func(draft *store.ProjectDefinition) {
			draft.Workflows[1].Statuses[0].Category = "in_progress"
		}},
	} {
		release := publish(test.edit)
		preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, release.Revision)
		must(t, err)
		if !hasDefinitionPublicationIssue(preview, test.code) {
			t.Fatalf("adoption preview did not report %s: %+v", test.code, preview.Issues)
		}
		_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, release.Revision)
		requireDomainError(t, err, http.StatusConflict, test.code)
	}
	newRelease := publish(func(draft *store.ProjectDefinition) {
		draft.Types[1].DefaultWorkflowID = "already-started"
		workflow := &draft.Workflows[1]
		workflow.InitialStatusID = "review-ready-v2"
		workflow.Statuses[0].ID = workflow.InitialStatusID
		workflow.Transitions[0].From = workflow.InitialStatusID
	})
	_, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, newRelease.Revision)
	must(t, err)
	oldChild, err := readWorkItemRecord(repo, ctx, admin, project.ID, pinnedChild.ID)
	must(t, err)
	if oldChild.WorkflowID != "verification" || oldChild.Status != "review-ready" ||
		oldChild.Workflow.InitialStatusID != "review-ready" {
		t.Fatalf("existing generated task switched to the newly adopted flow: %+v", oldChild)
	}
	parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "deliverable", Title: "采用新版流程的交付项", RoleAssignments: currentRoles}, "")
	must(t, err)
	ids := requireCreatedTaskPack(t, parent, "inherited", 4)
	defaultChild, err := readWorkItemRecord(repo, ctx, admin, project.ID, ids[0])
	must(t, err)
	newChild, err := readWorkItemRecord(repo, ctx, admin, project.ID, ids[1])
	must(t, err)
	if defaultChild.WorkflowID != "already-started" || defaultChild.Status != "started" || newChild.WorkflowID != "verification" ||
		newChild.Status != "review-ready-v2" ||
		!slices.Equal(newChild.AssigneeIDs, []string{"lin"}) {
		t.Fatalf("new tasks did not distinguish the current default from the selected flow and reviewer: default=%+v selected=%+v", defaultChild, newChild)
	}
}
