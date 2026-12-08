package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
)

const actionPolicyDenied = "record_action_forbidden"

func actionPolicyConfiguration() store.ProjectDefinition {
	draft := nodeFlowConfiguration()
	draft.Types = append(draft.Types,
		store.ProjectWorkItemType{ID: "issue", Key: "issue", Name: "状态审核项", RoleIDs: []string{"lead", "developer", "qa"},
			WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow", FieldBindings: []store.ProjectFieldBinding{
				{FieldID: "extended"}, {FieldID: "evidence", ReadRoleIDs: []string{"qa"}, WriteRoleIDs: []string{"qa"}},
			}},
		store.ProjectWorkItemType{ID: "open-entry", Key: "open-entry", Name: "沿用默认动作权限"},
		store.ProjectWorkItemType{ID: "guarded-task", Key: "guarded-task", Name: "限制创建的子任务", IsTask: true},
		store.ProjectWorkItemType{ID: "private-entry", Key: "private-entry", Name: "仅对参与人员可见", Visibility: "participants"},
		store.ProjectWorkItemType{ID: "ordinary-task", Key: "ordinary-task", Name: "普通子任务", IsTask: true},
	)
	draft.Workflows = append(draft.Workflows, store.ProjectWorkflow{ID: "issue-flow", Key: "issue-flow", Name: "状态审核流", InitialStatusID: "opened",
		Statuses:    []store.WorkflowStatus{{ID: "opened", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已关闭", Category: "done"}},
		Transitions: []store.ProjectWorkflowTransition{{From: "opened", To: "closed", RoleIDs: []string{"qa"}, FormID: "issue-close"}},
	})
	draft.Forms = append(draft.Forms, store.ProjectForm{ID: "issue-close", Key: "issue-close", Name: "提交审核证据", Context: "transition", TypeID: "issue",
		Fields: []store.ProjectFormField{{FieldID: "evidence", Required: true}},
	})
	return draft
}

func exerciseActionPolicyValidation(t *testing.T, repo *store.Store, admin store.Principal) {
	t.Helper()
	for _, check := range []struct {
		name   string
		policy store.WorkItemActionPolicy
	}{
		{"create cannot reference existing creator", store.WorkItemActionPolicy{Create: &store.WorkItemActionRule{Creator: true}}},
		{"create cannot reference existing assignees", store.WorkItemActionPolicy{Create: &store.WorkItemActionRule{Assignees: true}}},
		{"create cannot reference an instance role", store.WorkItemActionPolicy{Create: &store.WorkItemActionRule{RoleIDs: []string{"qa"}}}},
		{"workflow cannot authorize an application", store.WorkItemActionPolicy{Transition: &store.WorkItemActionRule{Applications: true}}},
		{"archive cannot authorize an application", store.WorkItemActionPolicy{Archive: &store.WorkItemActionRule{Applications: true}}},
		{"restore cannot authorize an application", store.WorkItemActionPolicy{Restore: &store.WorkItemActionRule{Applications: true}}},
		{"delete cannot authorize an application", store.WorkItemActionPolicy{Delete: &store.WorkItemActionRule{Applications: true}}},
		{"recover cannot authorize an application", store.WorkItemActionPolicy{Recover: &store.WorkItemActionRule{Applications: true}}},
		{"delete role must belong to the type", store.WorkItemActionPolicy{Delete: &store.WorkItemActionRule{RoleIDs: []string{"unbound-role"}}}},
		{"recover group selectors are unique", store.WorkItemActionPolicy{Recover: &store.WorkItemActionRule{GroupIDs: []string{"recovery", "recovery"}}}},
		{"action role belongs to type", store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{RoleIDs: []string{"unbound-role"}}}},
		{"action role selectors are unique", store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{RoleIDs: []string{"qa", "qa"}}}},
	} {
		t.Run(check.name, func(t *testing.T) {
			ctx := t.Context()
			space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), check.name)
			must(t, err)
			draft := actionPolicyConfiguration()
			draft.Types[1].ActionPolicy = &check.policy
			draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
			if err == nil {
				_, err = publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
			}
			requireDomainError(t, err, http.StatusBadRequest, "invalid_work_item_action_policy")
		})
	}
}

func actionPolicyCounts(t *testing.T, db *sql.DB, tenantID, projectID string) [4]int {
	t.Helper()
	var result [4]int
	must(t, db.QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM task_template_applications WHERE (tenant_id,project_id)=($1,$2))`, tenantID, projectID).
		Scan(&result[0], &result[1], &result[2], &result[3]))
	return result
}

func exerciseWorkItemActionPolicy(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	creator := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	reviewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	roleEditor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	assignee := store.Principal{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "类型动作权限")
	must(t, err)
	initial := publishDefinitionFixture(t, repo, admin, space.ID, actionPolicyConfiguration())
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "类型动作约束", SpaceID: space.ID}, initial.Revision)
	must(t, err)
	for _, actor := range []store.Principal{creator, reviewer, roleEditor, assignee} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	makeRecord := func(actor store.Principal, typeID, title string, assignees ...string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: typeID, Title: title, AssigneeIDs: assignees}, "")
		must(t, err)
		return item
	}
	issue := makeRecord(creator, "issue", "保留旧版的状态流程", assignee.MemberID)
	node := makeRecord(admin, "delivery", "保留旧版的节点流程")
	private := makeRecord(admin, "private-entry", "保留原行权限")
	issue, err = updateRecordForTest(repo, ctx, admin, project.ID, issue.ID, store.UpdateRecordInput{Revision: issue.Revision,
		RoleAssignments: map[string][]string{"developer": {roleEditor.MemberID}, "lead": {roleEditor.MemberID}, "qa": {reviewer.MemberID}},
	})
	must(t, err)
	node, err = updateRecordForTest(repo, ctx, admin, project.ID, node.ID, store.UpdateRecordInput{Revision: node.Revision,
		RoleAssignments: map[string][]string{"lead": {creator.MemberID}, "qa": {reviewer.MemberID}},
	})
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{{ID: "partially-guarded", Name: "包含限权子任务", ParentTypeID: "issue", Items: []store.TaskTemplateItem{
		{ID: "first", TypeID: "ordinary-task", Title: "先创建普通子任务"},
		{ID: "restricted", TypeID: "guarded-task", Title: "然后创建受限子任务", DependsOn: []string{"first"}},
	}}}
	config, err = publishRuntimeTypeFixture(ctx, repo, admin, project.ID, config)
	must(t, err)
	scopes := []string{store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, repo, admin, project, "动作权限应用", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	appReader := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsRead})
	appIssue, err := createRecordForTest(repo, ctx, app, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "旧授权下应用可创建"}, "")
	must(t, err)
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "action-policy-update", store.AutomationRuleInput{
		Name: "通过应用编辑公开字段", InstallationID: credential.Installation.ID,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"},
		Action:  store.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"extended": json.RawMessage(`true`)}},
	})
	must(t, err)
	history, err := readWorkItemRecordHistory(repo, ctx, admin, project.ID, appIssue.ID, store.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].Type != "work_item.created" {
		t.Fatalf("unexpected source record events: %+v", history)
	}
	automationInput := automationkit.AutomationPreviewInput{EventID: history.Items[0].ID}
	preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "action-policy-update", automationInput)
	must(t, err)
	if preview.Status != "would_apply" {
		t.Fatalf("policy-free type did not retain its legacy automation behavior: %+v", preview)
	}

	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Types[0].ActionPolicy = &store.WorkItemActionPolicy{Transition: &store.WorkItemActionRule{RoleIDs: []string{"qa"}}}
	draft.Types[1].ActionPolicy = &store.WorkItemActionPolicy{
		Create:     &store.WorkItemActionRule{ProjectEditors: true},
		Update:     &store.WorkItemActionRule{Creator: true, Assignees: true, RoleIDs: []string{"developer"}},
		Transition: &store.WorkItemActionRule{RoleIDs: []string{"qa", "lead"}},
		Archive:    &store.WorkItemActionRule{Assignees: true}, Restore: &store.WorkItemActionRule{RoleIDs: []string{"lead"}},
	}
	draft.Types[3].ActionPolicy = &store.WorkItemActionPolicy{Create: &store.WorkItemActionRule{}}
	draft.Types[4].ActionPolicy = &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{ProjectEditors: true}}
	restricted := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	beforeAdoption, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	var priorPolicy *store.WorkItemActionPolicy
	for _, kind := range beforeAdoption.Types {
		if kind.ID == "issue" {
			priorPolicy = kind.ActionPolicy
		}
	}
	if priorPolicy != nil {
		t.Fatal("publishing a fixture changed a project's active definition")
	}
	config, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, restricted.Revision)
	must(t, err)
	issueType := slices.IndexFunc(config.Types, func(kind store.Type) bool { return kind.ID == "issue" })
	if issueType < 0 || config.Types[issueType].ActionPolicy == nil || !config.Types[issueType].ActionPolicy.Update.Creator {
		t.Fatalf("adopted project lost the current action policy: %+v", config.Types)
	}
	config.Modules = []store.Module{{ID: "issue-module", TypeID: "issue", Name: "只更新项目导航"}}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	if config.Types[issueType].ActionPolicy == nil || !config.Types[issueType].ActionPolicy.Update.Creator {
		t.Fatalf("publishing project content changed the definition's action policy: %+v", config.Types)
	}
	initialIssue, err := readWorkItemRecord(repo, ctx, admin, project.ID, issue.ID)
	must(t, err)
	if initialIssue.WorkflowID != "issue-flow" {
		t.Fatalf("policy adoption repinned the existing record: %+v", initialIssue)
	}
	assertUnchanged := func(before [4]int) {
		t.Helper()
		if after := actionPolicyCounts(t, db, admin.TenantID, project.ID); after != before {
			t.Fatalf("denied operation changed business/audit/outbox/batch counts: before=%v after=%v", before, after)
		}
	}
	assertForbidden := func(err error) {
		t.Helper()
		requireDomainError(t, err, http.StatusForbidden, actionPolicyDenied)
	}
	before := actionPolicyCounts(t, db, admin.TenantID, project.ID)
	_, err = readWorkItemCreateRecordForm(repo, ctx, creator, project.ID, "guarded-task")
	assertForbidden(err)
	_, err = createRecordForTest(repo, ctx, creator, project.ID, store.CreateRecordInput{TypeID: "guarded-task", Title: "成员无法创建"}, "")
	assertForbidden(err)
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, creator, project.ID, issue.ID, "partially-guarded", store.ApplyTaskTemplateInput{})
	assertForbidden(err)
	_, err = createRecordForTest(repo, ctx, creator, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "父项创建也一起回滚",
		TaskTemplate: &store.CreateRecordTaskTemplateInput{ID: "partially-guarded"}}, "action-policy-pack-rollback")
	assertForbidden(err)
	_, err = readWorkItemCreateRecordForm(repo, ctx, app, project.ID, "issue")
	assertForbidden(err)
	_, err = createRecordForTest(repo, ctx, app, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "应用尚未明确获得类型创建权限"}, "")
	assertForbidden(err)
	preview, err = store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "action-policy-update", automationInput)
	must(t, err)
	if preview.Status != "failed" || preview.ReasonCode != actionPolicyDenied {
		t.Fatalf("automation preview bypassed an adopted action policy: %+v", preview)
	}
	assertUnchanged(before)
	_, err = readWorkItemCreateRecordForm(repo, ctx, creator, project.ID, "issue")
	must(t, err)
	_, err = readWorkItemCreateRecordForm(repo, ctx, admin, project.ID, "guarded-task")
	must(t, err)

	form, err := readWorkItemRecordDetailForm(repo, ctx, reviewer, project.ID, issue.ID)
	must(t, err)
	if len(form.Fields) != 2 || slices.ContainsFunc(form.Fields, func(field store.RecordFormField) bool { return !field.ReadOnly }) {
		t.Fatalf("update-restricted actor did not receive a readable, read-only detail form: %+v", form)
	}
	form, err = readWorkItemRecordDetailForm(repo, ctx, creator, project.ID, issue.ID)
	must(t, err)
	if len(form.Fields) != 1 || form.Fields[0].ReadOnly || form.Fields[0].ID != "extended" {
		t.Fatalf("creator edit permission bypassed field privacy or removed the writable field: %+v", form)
	}
	for _, editor := range []store.Principal{creator, roleEditor, assignee} {
		title := "允许更新的成员 " + editor.MemberID
		updated, err := updateRecordForTest(repo, ctx, editor, project.ID, issue.ID, store.UpdateRecordInput{Revision: issue.Revision, Title: &title})
		must(t, err)
		if updated.Title != title || updated.Revision != issue.Revision+1 {
			t.Fatalf("configured OR action policy did not allow member %s: %+v", editor.MemberID, updated)
		}
		issue = updated
	}
	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	badTitle := "禁止的修改不应写入"
	_, err = updateRecordForTest(repo, ctx, reviewer, project.ID, issue.ID, store.UpdateRecordInput{Revision: issue.Revision, Title: &badTitle})
	assertForbidden(err)
	_, err = updateRecordForTest(repo, ctx, reviewer, project.ID, issue.ID, store.UpdateRecordInput{Revision: issue.Revision, AssigneeIDs: []string{reviewer.MemberID}})
	assertForbidden(err)
	_, err = updateRecordForTest(repo, ctx, creator, project.ID, private.ID, store.UpdateRecordInput{Revision: private.Revision, Title: &badTitle})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = updateRecordForTest(repo, ctx, creator, project.ID, issue.ID, store.UpdateRecordInput{Revision: issue.Revision,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"类型权限不应绕过字段权限"`)}})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	_, err = updateRecordForTest(repo, ctx, roleEditor, project.ID, issue.ID, store.UpdateRecordInput{Revision: issue.Revision,
		RoleAssignments: map[string][]string{"qa": {roleEditor.MemberID}}})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	opened, closed := "opened", "closed"
	_, err = updateRecordForTest(repo, ctx, creator, project.ID, issue.ID, store.UpdateRecordInput{Revision: issue.Revision, Status: &opened})
	assertForbidden(err)
	_, err = updateRecordForTest(repo, ctx, roleEditor, project.ID, issue.ID, store.UpdateRecordInput{Revision: issue.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, issue.ID, store.UpdateRecordInput{Revision: issue.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	transition := store.UpdateRecordInput{Revision: issue.Revision, Status: &closed, TransitionValues: map[string]json.RawMessage{
		"evidence": json.RawMessage(`"合法提交的审核证据"`),
	}}
	transition.Title = &badTitle
	_, err = updateRecordForTest(repo, ctx, reviewer, project.ID, issue.ID, transition)
	assertForbidden(err)
	state, err := readWorkItemRecord(repo, ctx, admin, project.ID, issue.ID)
	must(t, err)
	if state.Revision != issue.Revision || state.Title != issue.Title || state.Status != opened || state.Values["evidence"] != nil {
		t.Fatalf("failed mixed patch partially changed the item: %+v", state)
	}
	assertUnchanged(before)
	transition.Title = nil
	issue, err = updateRecordForTest(repo, ctx, reviewer, project.ID, issue.ID, transition)
	must(t, err)
	if issue.Status != closed || string(issue.Values["evidence"]) != `"合法提交的审核证据"` {
		t.Fatalf("transition-only update did not use its pinned role/form: %+v", issue)
	}

	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	nodeInput := store.RecordNodeActionInput{Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{
		"extended": json.RawMessage(`false`),
	}}
	_, err = repo.ActOnRecordNode(ctx, creator, project.ID, node.ID, "intake", nodeInput)
	assertForbidden(err)
	_, err = repo.ActOnRecordNode(ctx, reviewer, project.ID, node.ID, "intake", nodeInput)
	requireDomainError(t, err, http.StatusForbidden, "node_role_required")
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, node.ID, "intake", nodeInput)
	requireDomainError(t, err, http.StatusForbidden, "node_role_required")
	flow, err := repo.RecordNodeFlow(ctx, admin, project.ID, node.ID)
	must(t, err)
	if flow.Revision != node.Revision || flow.Status != "draft" {
		t.Fatalf("rejected node action affected the pinned flow: %+v", flow)
	}
	assertUnchanged(before)
	node, err = updateRecordForTest(repo, ctx, admin, project.ID, node.ID, store.UpdateRecordInput{Revision: node.Revision,
		RoleAssignments: map[string][]string{"lead": {reviewer.MemberID}, "qa": {reviewer.MemberID}}})
	must(t, err)
	nodeInput.Revision = nodeActionFixtureRevision(t, repo, reviewer, project.ID, node.ID, "intake")
	flow, err = repo.ActOnRecordNode(ctx, reviewer, project.ID, node.ID, "intake", nodeInput)
	must(t, err)
	if flow.Status != "building" || flow.Revision != node.Revision+1 {
		t.Fatalf("actor matching the current action rule and pinned node role could not proceed: %+v", flow)
	}

	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	_, err = setWorkItemArchived(repo, ctx, creator, project.ID, issue.ID, lifecycleFixtureRevision(t, repo, creator, project.ID, issue.ID), true)
	assertForbidden(err)
	assertUnchanged(before)
	_, err = setWorkItemArchived(repo, ctx, assignee, project.ID, issue.ID, lifecycleFixtureRevision(t, repo, assignee, project.ID, issue.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_lifecycle_topology_authority_required")
	assertUnchanged(before)
	issue, err = setWorkItemArchived(repo, ctx, admin, project.ID, issue.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, issue.ID), true)
	must(t, err)
	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	_, err = setWorkItemArchived(repo, ctx, creator, project.ID, issue.ID, lifecycleFixtureRevision(t, repo, creator, project.ID, issue.ID), true)
	assertForbidden(err)
	_, err = setWorkItemArchived(repo, ctx, assignee, project.ID, issue.ID, lifecycleFixtureRevision(t, repo, assignee, project.ID, issue.ID), false)
	assertForbidden(err)
	assertUnchanged(before)
	issue, err = setWorkItemArchived(repo, ctx, roleEditor, project.ID, issue.ID, lifecycleFixtureRevision(t, repo, roleEditor, project.ID, issue.ID), false)
	must(t, err)
	if issue.ArchivedAt != nil {
		t.Fatal("configured restore role did not restore the record")
	}
	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	_, err = setWorkItemArchived(repo, ctx, assignee, project.ID, issue.ID, lifecycleFixtureRevision(t, repo, assignee, project.ID, issue.ID), false)
	assertForbidden(err)
	assertUnchanged(before)
	batch, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, issue.ID, "partially-guarded", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(batch.Items) != 2 || batch.Items[1].OwnerID != issue.ID || !slices.Equal(batch.Items[1].PredecessorIDs, []string{batch.Items[0].ID}) {
		t.Fatalf("admin action bypass did not leave ordinary task constraints active: %+v", batch)
	}
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, issue.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, issue.ID), true)
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")

	appTitle := "应用写入仍需类型授权"
	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	_, err = updateRecordForTest(repo, ctx, app, project.ID, appIssue.ID, store.UpdateRecordInput{Revision: appIssue.Revision, Title: &appTitle})
	assertForbidden(err)
	assertUnchanged(before)
	makeRecord(app, "open-entry", "省略动作规则保留应用旧行为")
	draft, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Types[1].ActionPolicy.Create.Applications = true
	draft.Types[1].ActionPolicy.Update.Applications = true
	appEnabled := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, appEnabled.Revision)
	must(t, err)
	_, err = readWorkItemCreateRecordForm(repo, ctx, app, project.ID, "issue")
	must(t, err)
	createdByApp := makeRecord(app, "issue", "已明确允许的应用创建")
	appIssue, err = updateRecordForTest(repo, ctx, app, project.ID, appIssue.ID, store.UpdateRecordInput{Revision: appIssue.Revision, Title: &appTitle})
	must(t, err)
	if appIssue.Title != appTitle {
		t.Fatalf("app update ignored current policy or altered a pinned revision: old=%+v new=%+v", appIssue, createdByApp)
	}
	_, err = updateRecordForTest(repo, ctx, appReader, project.ID, appIssue.ID, store.UpdateRecordInput{Revision: appIssue.Revision, Title: &appTitle})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = updateRecordForTest(repo, ctx, app, project.ID, appIssue.ID, store.UpdateRecordInput{Revision: appIssue.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, "viewer")
	must(t, err)
	_, err = createRecordForTest(repo, ctx, app, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "项目未授予写权限"}, "")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, assignee.MemberID, "viewer")
	must(t, err)
	_, err = readWorkItemCreateRecordForm(repo, ctx, assignee, project.ID, "issue")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
}
