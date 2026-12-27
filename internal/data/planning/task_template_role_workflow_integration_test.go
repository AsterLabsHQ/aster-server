package planning_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseTaskTemplateRoleWorkflows(t *testing.T, repo *projectfixture.World, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "角色指派与子任务流程")
	must(t, err)
	firstRelease := publishPlanTemplate(t, repo, admin, space.ID, projectfixture.TaskTemplateRoleWorkflowDefinition())
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "交付任务角色映射", SpaceID: space.ID, TemplateID: firstRelease.ID, TemplateRevision: firstRelease.Revision})
	must(t, err)
	for _, id := range []string{"lin", "zhou", "chen"} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, id, "editor")
		must(t, err)
	}
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{
		{ID: "inherited", Name: "从父项继承执行人", ParentTypeID: "deliverable", DefaultOnCreate: true, Items: []configmodel.TaskTemplateItem{
			{ID: "build", TypeID: "task", Title: "实施", AssigneeRoleID: "builders"},
			{ID: "check", TypeID: "task", Title: "审验", AssigneeRoleID: "reviewer", WorkflowID: "verification", DependsOn: []string{"build"}},
			{ID: "clear", TypeID: "task", Title: "暂不指派", AssigneeRoleID: "builders"},
			{ID: "fallback", TypeID: "task", Title: "协调", AssigneeRoleID: "coordinator"},
		}},
		{ID: "public", Name: "开放流程任务", ParentTypeID: "deliverable", Items: []configmodel.TaskTemplateItem{
			{ID: "review", TypeID: "task", Title: "无人员绑定的审验", WorkflowID: "verification"},
		}},
	}
	item := &config.TaskTemplates[0].Items[1]
	item.AssigneeRoleID = "other-role"
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_assignee_role")
	item.AssigneeRoleID, item.WorkflowID = "reviewer", "foreign-workflow"
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_workflow")
	item.WorkflowID = "already-started"
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_dependency")
	item.WorkflowID = "verification"
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)

	initialRoles := map[string][]string{"builders": {"zhou", "lin"}, "reviewer": {"chen"}}
	reassignedRoles := map[string][]string{"builders": {"chen"}, "reviewer": {"lin"}, "coordinator": {"zhou"}}
	noAssignees := []string{}
	itemAssignments := map[string]workitemmodel.TaskTemplateItemAssignments{"clear": {AssigneeIDs: &noAssignees}}
	sharedAssignees := []string{admin.MemberID}
	create := workitemmodel.CreateWorkItemInput{TypeID: "deliverable", Title: "自动指派的交付项", RoleAssignments: initialRoles,
		TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{AssigneeIDs: sharedAssignees, ItemAssignments: itemAssignments},
	}
	parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "inherit-with-parent")
	must(t, err)
	childIDs := requireCreatedTaskPack(t, parent, "inherited", 4)
	readChildren := func(projectID string, ids []string) []workitemmodel.Record {
		t.Helper()
		children := make([]workitemmodel.Record, 0, len(ids))
		for _, id := range ids {
			record, err := repo.WorkItems.Record(ctx, workItemActor(admin), projectID, id)
			must(t, err)
			children = append(children, record)
		}
		return children
	}
	children := readChildren(project.ID, childIDs)
	assertRoleWorkflowChildren(t, children, parent.ID, "review-ready", [][]string{{"lin", "zhou"}, {"chen"}, {}, sharedAssignees})
	progress := "verified"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, children[1].ID, workitemtx.UpdateRecordTxInput{Revision: children[1].Revision, Status: &progress})
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, parent.ID, workitemtx.UpdateRecordTxInput{Revision: parent.Revision, RoleAssignments: reassignedRoles})
	must(t, err)
	replayedParent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "inherit-with-parent")
	must(t, err)
	if replayedParent.ID != parent.ID || !slices.Equal(requireCreatedTaskPack(t, replayedParent, "inherited", 4), childIDs) {
		t.Fatalf("parent role reassignment changed replayed creation receipt: %+v", replayedParent)
	}
	assertRoleWorkflowChildren(t, readChildren(project.ID, childIDs), parent.ID, "review-ready", [][]string{{"lin", "zhou"}, {"chen"}, {}, sharedAssignees})

	manualParent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "deliverable", Title: "稍后套用模板", RoleAssignments: initialRoles,
		TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true},
	}, "")
	must(t, err)
	manualInput := planningbiz.ApplyTaskTemplateInput{AssigneeIDs: sharedAssignees,
		ItemAssignments: map[string]planning.TaskTemplateItemAssignments{"clear": {AssigneeIDs: &noAssignees}},
	}
	manual, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, manualParent.ID, "inherited", manualInput)
	must(t, err)
	assertRoleWorkflowChildren(t, manual.Items, manualParent.ID, "review-ready", [][]string{{"lin", "zhou"}, {"chen"}, {}, sharedAssignees})
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, manualParent.ID, workitemtx.UpdateRecordTxInput{Revision: manualParent.Revision, RoleAssignments: reassignedRoles})
	must(t, err)
	manualReplay, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, manualParent.ID, "inherited", manualInput)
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

func assertRoleWorkflowChildren(t *testing.T, children []workitemmodel.Record, parentID string, reviewStatus string, expectedAssignees [][]string) {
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

func exerciseInheritedTaskTemplateCopy(t *testing.T, repo *projectfixture.World, admin testworld.Actor, project definitionmodel.Project, sourceConfig configmodel.ProjectConfig) {
	t.Helper()
	ctx := t.Context()
	projectTemplate, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(admin), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "角色化交付模板"})
	must(t, err)
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "角色化交付副本", SpaceID: project.SpaceID,
		TemplateID: projectTemplate.ID, TemplateRevision: projectTemplate.Revision,
	})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), clone.ID)
	must(t, err)
	if len(config.TaskTemplates) != 2 || !config.TaskTemplates[0].DefaultOnCreate ||
		config.TaskTemplates[0].Items[1].AssigneeRoleID != "reviewer" || config.TaskTemplates[0].Items[1].WorkflowID != "verification" {
		t.Fatalf("cloning lost portable role or workflow configuration: %+v", config.TaskTemplates)
	}
	projectRecords, err := repo.ProjectRecords(ctx, workItemActor(admin), clone.ID)
	must(t, err)
	projectMembers, err := repo.Definition.ProjectMembers(ctx, definitionActorForTest(admin), clone.ID)
	must(t, err)
	if len(projectRecords) != 0 || len(projectMembers) != 1 || projectMembers[0].ID != admin.MemberID {
		t.Fatalf("copied template carried source business records or people: records=%+v members=%+v", projectRecords, projectMembers)
	}
	// A role binding in the template is resolved against new local instances only.
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), clone.ID, "fang", "editor")
	must(t, err)
	parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), clone.ID, workitemmodel.CreateWorkItemInput{TypeID: "deliverable", Title: "克隆项目的交付项",
		RoleAssignments: map[string][]string{"reviewer": {"fang"}},
	}, "")
	must(t, err)
	ids := requireCreatedTaskPack(t, parent, "inherited", 4)
	children := make([]workitemmodel.Record, 0, len(ids))
	for _, id := range ids {
		child, err := repo.WorkItems.Record(ctx, workItemActor(admin), clone.ID, id)
		must(t, err)
		children = append(children, child)
	}
	assertRoleWorkflowChildren(t, children, parent.ID, "review-ready", [][]string{{}, {"fang"}, {}, {}})
}

func exerciseInheritedTaskTemplateApplicationACL(t *testing.T, repo *projectfixture.World, admin testworld.Actor, project definitionmodel.Project) {
	t.Helper()
	ctx := t.Context()
	scopes := []string{"work_items:read", "work_items:write"}
	credential := installLinkTestApplication(t, repo, admin, project, "无人员指派应用", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	catalog, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(app), project.ID)
	must(t, err)
	if len(catalog.Items) != 1 || catalog.Items[0].ID != "public" || catalog.Items[0].Items[0].WorkflowID != "verification" {
		t.Fatalf("application catalog should offer only the template without inherited assignees: %+v", catalog)
	}
	create := workitemmodel.CreateWorkItemInput{TypeID: "deliverable", Title: "应用创建无人员绑定的交付项"}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "app-safe-alternate")
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	create.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{ID: "inherited"}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "app-safe-alternate")
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	create.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{ID: "public"}
	public, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "app-safe-alternate")
	must(t, err)
	childIDs := requireCreatedTaskPack(t, public, "public", 1)
	child, err := repo.WorkItems.Record(ctx, workItemActor(app), project.ID, childIDs[0])
	must(t, err)
	if child.WorkflowID != "verification" || child.Status != "review-ready" || len(child.AssigneeIDs) != 0 {
		t.Fatalf("safe application override failed to use the selected flow without assigning people: %+v", child)
	}
	create.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{Skip: true}
	skipped, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(app), project.ID, create, "app-skip-inherited")
	must(t, err)
	if skipped.TaskTemplateApplication != nil {
		t.Fatalf("application skip instantiated an inherited template: %+v", skipped)
	}
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(app), project.ID, skipped.ID, "inherited", planningbiz.ApplyTaskTemplateInput{})
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	batch, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(app), project.ID, skipped.ID, "public", planningbiz.ApplyTaskTemplateInput{})
	must(t, err)
	if len(batch.Items) != 1 || batch.Items[0].WorkflowID != "verification" || len(batch.Items[0].AssigneeIDs) != 0 {
		t.Fatalf("application was unable to apply the safe pack: %+v", batch)
	}
}

func exerciseInheritedTaskTemplateInactiveMembers(t *testing.T, repo *projectfixture.World, admin testworld.Actor, project definitionmodel.Project, roles map[string][]string) {
	t.Helper()
	ctx := t.Context()
	parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "deliverable", Title: "角色成员停用后的指派",
		RoleAssignments: roles, TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true},
	}, "")
	must(t, err)
	for _, id := range []string{"zhou", "chen"} {
		_, err := repo.Identity.SetTenantMemberActive(ctx, testSubject(admin), admin.RequestID, id, false)
		must(t, err)
		defer func() {
			_, err := repo.Identity.SetTenantMemberActive(ctx, testSubject(admin), admin.RequestID, id, true)
			must(t, err)
		}()
	}
	shared := []string{admin.MemberID}
	disabled := []string{"chen"}
	application := planningbiz.ApplyTaskTemplateInput{AssigneeIDs: shared,
		ItemAssignments: map[string]planning.TaskTemplateItemAssignments{"check": {AssigneeIDs: &disabled}},
	}
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, parent.ID, "inherited", application)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_assignee")
	application.ItemAssignments = nil
	result, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, parent.ID, "inherited", application)
	must(t, err)
	assertRoleWorkflowChildren(t, result.Items, parent.ID, "review-ready", [][]string{{"lin"}, shared, {"lin"}, shared})
}

func exerciseInheritedTaskTemplateAdoption(t *testing.T, repo *projectfixture.World, admin testworld.Actor, space definitionmodel.Space, project definitionmodel.Project,
	config configmodel.ProjectConfig, pinnedChild workitemmodel.Record, currentRoles map[string][]string) {
	t.Helper()
	ctx := t.Context()
	publish := func(edit func(*configmodel.ProjectDefinition)) configmodel.ProjectTemplateRelease {
		t.Helper()
		draft := projectfixture.TaskTemplateRoleWorkflowDefinition()
		edit(&draft)
		return publishPlanTemplate(t, repo, admin, space.ID, draft)
	}
	for _, test := range []struct {
		code string
		edit func(*configmodel.ProjectDefinition)
	}{
		{"invalid_task_template_assignee_role", func(draft *configmodel.ProjectDefinition) {
			draft.Types[0].RoleIDs = []string{"builders", "coordinator"}
		}},
		{"invalid_task_template_workflow", func(draft *configmodel.ProjectDefinition) {
			draft.Types[1].WorkflowIDs = []string{"standard", "already-started"}
		}},
		{"invalid_task_template_dependency", func(draft *configmodel.ProjectDefinition) {
			draft.Workflows[1].Statuses[0].Category = "in_progress"
		}},
	} {
		release := publish(test.edit)
		preview, err := previewPlannedDefinition(ctx, repo, admin, project.ID, *release.Definition)
		must(t, err)
		if !slices.ContainsFunc(preview.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool { return issue.Code == test.code }) {
			t.Fatalf("adoption preview did not report %s: %+v", test.code, preview.Issues)
		}
		_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), project.ID, configmodel.PublishProjectDefinitionDraftInput{
			Revision: preview.DraftRevision, BaseProjectRevision: preview.BaseProjectRevision,
		})
		requireDomainError(t, err, http.StatusConflict, test.code)
	}
	newRelease := publish(func(draft *configmodel.ProjectDefinition) {
		draft.Types[1].DefaultWorkflowID = "already-started"
		workflow := &draft.Workflows[1]
		workflow.InitialStatusID = "review-ready-v2"
		workflow.Statuses[0].ID = workflow.InitialStatusID
		workflow.Transitions[0].From = workflow.InitialStatusID
	})
	_, err := adoptPlanDefinition(ctx, repo, admin, project.ID, config.Revision, *newRelease.Definition)
	must(t, err)
	oldChild, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, pinnedChild.ID)
	must(t, err)
	if oldChild.WorkflowID != "verification" || oldChild.Status != "review-ready" ||
		oldChild.Workflow.InitialStatusID != "review-ready" {
		t.Fatalf("existing generated task switched to the newly adopted flow: %+v", oldChild)
	}
	parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "deliverable", Title: "采用新版流程的交付项", RoleAssignments: currentRoles}, "")
	must(t, err)
	ids := requireCreatedTaskPack(t, parent, "inherited", 4)
	defaultChild, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, ids[0])
	must(t, err)
	newChild, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, ids[1])
	must(t, err)
	if defaultChild.WorkflowID != "already-started" || defaultChild.Status != "started" || newChild.WorkflowID != "verification" ||
		newChild.Status != "review-ready-v2" ||
		!slices.Equal(newChild.AssigneeIDs, []string{"lin"}) {
		t.Fatalf("new tasks did not distinguish the current default from the selected flow and reviewer: default=%+v selected=%+v", defaultChild, newChild)
	}
}
