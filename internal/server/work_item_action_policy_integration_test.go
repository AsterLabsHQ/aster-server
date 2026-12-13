package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

const actionPolicyDenied = "record_action_forbidden"

func TestActionPolicyValidationOnPostgres(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	for _, check := range []struct {
		name   string
		policy configmodel.WorkItemActionPolicy
	}{
		{"create cannot reference existing creator", configmodel.WorkItemActionPolicy{Create: &configmodel.WorkItemActionRule{Creator: true}}},
		{"create cannot reference existing assignees", configmodel.WorkItemActionPolicy{Create: &configmodel.WorkItemActionRule{Assignees: true}}},
		{"create cannot reference an instance role", configmodel.WorkItemActionPolicy{Create: &configmodel.WorkItemActionRule{RoleIDs: []string{"qa"}}}},
		{"workflow cannot authorize an application", configmodel.WorkItemActionPolicy{Transition: &configmodel.WorkItemActionRule{Applications: true}}},
		{"archive cannot authorize an application", configmodel.WorkItemActionPolicy{Archive: &configmodel.WorkItemActionRule{Applications: true}}},
		{"restore cannot authorize an application", configmodel.WorkItemActionPolicy{Restore: &configmodel.WorkItemActionRule{Applications: true}}},
		{"delete cannot authorize an application", configmodel.WorkItemActionPolicy{Delete: &configmodel.WorkItemActionRule{Applications: true}}},
		{"recover cannot authorize an application", configmodel.WorkItemActionPolicy{Recover: &configmodel.WorkItemActionRule{Applications: true}}},
		{"delete role must belong to the type", configmodel.WorkItemActionPolicy{Delete: &configmodel.WorkItemActionRule{RoleIDs: []string{"unbound-role"}}}},
		{"recover group selectors are unique", configmodel.WorkItemActionPolicy{Recover: &configmodel.WorkItemActionRule{GroupIDs: []string{"recovery", "recovery"}}}},
		{"action role belongs to type", configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{RoleIDs: []string{"unbound-role"}}}},
		{"action role selectors are unique", configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{RoleIDs: []string{"qa", "qa"}}}},
	} {
		t.Run(check.name, func(t *testing.T) {
			ctx := t.Context()
			space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), check.name)
			must(t, err)
			draft := projectfixture.ActionPolicyDefinition()
			draft.Types[1].ActionPolicy = &check.policy
			_, err = projectfixture.PublishTemplate(ctx, world.Definition, definitionActorForAPITest(t, admin), space.ID, draft)
			requireDomainError(t, err, http.StatusBadRequest, "invalid_work_item_action_policy")
		})
	}
}

func TestWorkItemActionPolicyOnPostgres(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	ctx := t.Context()
	creator := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	reviewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	roleEditor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "类型动作权限")
	must(t, err)
	initial := publishAPITestTemplate(t, world, admin, space.ID, projectfixture.ActionPolicyDefinition())
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "类型动作约束", SpaceID: space.ID}, initial)
	must(t, err)
	for _, actor := range []testworld.Actor{creator, reviewer, roleEditor, assignee} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	makeRecord := func(actor testworld.Actor, typeID, title string, assignees ...string) workitemmodel.Record {
		t.Helper()
		item, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title, AssigneeIDs: assignees}, "")
		must(t, err)
		return item
	}
	issue := makeRecord(creator, "issue", "保留旧版的状态流程", assignee.MemberID)
	node := makeRecord(admin, "delivery", "保留旧版的节点流程")
	private := makeRecord(admin, "private-entry", "保留原行权限")
	issue, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, issue.ID, workitemtx.UpdateRecordTxInput{Revision: issue.Revision,
		RoleAssignments: map[string][]string{"developer": {roleEditor.MemberID}, "lead": {roleEditor.MemberID}, "qa": {reviewer.MemberID}},
	})
	must(t, err)
	node, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, node.ID, workitemtx.UpdateRecordTxInput{Revision: node.Revision,
		RoleAssignments: map[string][]string{"lead": {creator.MemberID}, "qa": {reviewer.MemberID}},
	})
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{{ID: "partially-guarded", Name: "包含限权子任务", ParentTypeID: "issue", Items: []configmodel.TaskTemplateItem{
		{ID: "first", TypeID: "ordinary-task", Title: "先创建普通子任务"},
		{ID: "restricted", TypeID: "guarded-task", Title: "然后创建受限子任务", DependsOn: []string{"first"}},
	}}}
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	scopes := []string{"events:read", "work_items:read", "work_items:write"}
	credential := installAutomationApp(t, world, admin, project, "动作权限应用", "editor", scopes)
	app := issueReviewSubscriber(t, world.OpenPlatform, credential, scopes)
	appReader := issueReviewSubscriber(t, world.OpenPlatform, credential, []string{"work_items:read"})
	appIssue, err := world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, app), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "旧授权下应用可创建"}, "")
	must(t, err)
	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "action-policy-update", automationmodel.AutomationRuleInput{
		Name: "通过应用编辑公开字段", InstallationID: credential.Installation.ID,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"},
		Action:  automationmodel.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"extended": json.RawMessage(`true`)}},
	})
	must(t, err)
	history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, appIssue.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].Type != "work_item.created" {
		t.Fatalf("unexpected source record events: %+v", history)
	}
	automationInput := automationmodel.AutomationPreviewInput{EventID: history.Items[0].ID}
	preview, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "action-policy-update", automationInput)
	must(t, err)
	if preview.Status != "would_apply" {
		t.Fatalf("policy-free type did not retain its legacy automation behavior: %+v", preview)
	}

	draft := projectfixture.ActionPolicyDefinition()
	draft.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{Transition: &configmodel.WorkItemActionRule{RoleIDs: []string{"qa"}}}
	draft.Types[1].ActionPolicy = &configmodel.WorkItemActionPolicy{
		Create:     &configmodel.WorkItemActionRule{ProjectEditors: true},
		Update:     &configmodel.WorkItemActionRule{Creator: true, Assignees: true, RoleIDs: []string{"developer"}},
		Transition: &configmodel.WorkItemActionRule{RoleIDs: []string{"qa", "lead"}},
		Archive:    &configmodel.WorkItemActionRule{Assignees: true}, Restore: &configmodel.WorkItemActionRule{RoleIDs: []string{"lead"}},
	}
	draft.Types[3].ActionPolicy = &configmodel.WorkItemActionPolicy{Create: &configmodel.WorkItemActionRule{}}
	draft.Types[4].ActionPolicy = &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{ProjectEditors: true}}
	restricted := publishAPITestTemplate(t, world, admin, space.ID, draft)
	beforeAdoption, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	var priorPolicy *configmodel.WorkItemActionPolicy
	for _, kind := range beforeAdoption.Types {
		if kind.ID == "issue" {
			priorPolicy = kind.ActionPolicy
		}
	}
	if priorPolicy != nil {
		t.Fatal("publishing a fixture changed a project's active definition")
	}
	restrictedRelease, err := world.Definition.TemplateRelease(ctx, definitionActorForAPITest(t, admin), restricted.ID, restricted.Revision)
	must(t, err)
	if restrictedRelease.Definition == nil || beforeAdoption.Revision != config.Revision {
		t.Fatalf("template publication changed the project revision or lost its definition: project=%d want=%d", beforeAdoption.Revision, config.Revision)
	}
	config, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, *restrictedRelease.Definition)
	must(t, err)
	issueType := slices.IndexFunc(config.Types, func(kind configmodel.Type) bool { return kind.ID == "issue" })
	if issueType < 0 || config.Types[issueType].ActionPolicy == nil || !config.Types[issueType].ActionPolicy.Update.Creator {
		t.Fatalf("adopted project lost the current action policy: %+v", config.Types)
	}
	config.Modules = []configmodel.Module{{ID: "issue-module", TypeID: "issue", Name: "只更新项目导航"}}
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	if config.Types[issueType].ActionPolicy == nil || !config.Types[issueType].ActionPolicy.Update.Creator {
		t.Fatalf("publishing project content changed the definition's action policy: %+v", config.Types)
	}
	initialIssue, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, issue.ID)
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
	_, err = world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, creator), project.ID, "guarded-task")
	assertForbidden(err)
	_, err = world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, creator), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "guarded-task", Title: "成员无法创建"}, "")
	assertForbidden(err)
	_, err = world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, creator), project.ID, issue.ID, "partially-guarded", planningmodel.CreateTaskTemplateApplyInput{})
	assertForbidden(err)
	_, err = world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, creator), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "父项创建也一起回滚",
		TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{ID: "partially-guarded"}}, "action-policy-pack-rollback")
	assertForbidden(err)
	_, err = world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, app), project.ID, "issue")
	assertForbidden(err)
	_, err = world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, app), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "应用尚未明确获得类型创建权限"}, "")
	assertForbidden(err)
	preview, err = world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "action-policy-update", automationInput)
	must(t, err)
	if preview.Status != "failed" || preview.ReasonCode != actionPolicyDenied {
		t.Fatalf("automation preview bypassed an adopted action policy: %+v", preview)
	}
	assertUnchanged(before)
	_, err = world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, creator), project.ID, "issue")
	must(t, err)
	_, err = world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, admin), project.ID, "guarded-task")
	must(t, err)

	form, err := world.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, reviewer), project.ID, issue.ID)
	must(t, err)
	if len(form.Fields) != 2 || slices.ContainsFunc(form.Fields, func(field workitemmodel.RecordFormField) bool { return !field.ReadOnly }) {
		t.Fatalf("update-restricted actor did not receive a readable, read-only detail form: %+v", form)
	}
	form, err = world.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, creator), project.ID, issue.ID)
	must(t, err)
	if len(form.Fields) != 1 || form.Fields[0].ReadOnly || form.Fields[0].ID != "extended" {
		t.Fatalf("creator edit permission bypassed field privacy or removed the writable field: %+v", form)
	}
	for _, editor := range []testworld.Actor{creator, roleEditor, assignee} {
		title := "允许更新的成员 " + editor.MemberID
		updated, err := world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, editor), project.ID, issue.ID, workitemtx.UpdateRecordTxInput{Revision: issue.Revision, Title: &title})
		must(t, err)
		if updated.Title != title || updated.Revision != issue.Revision+1 {
			t.Fatalf("configured OR action policy did not allow member %s: %+v", editor.MemberID, updated)
		}
		issue = updated
	}
	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	badTitle := "禁止的修改不应写入"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, reviewer), project.ID, issue.ID, workitemtx.UpdateRecordTxInput{Revision: issue.Revision, Title: &badTitle})
	assertForbidden(err)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, reviewer), project.ID, issue.ID, workitemtx.UpdateRecordTxInput{Revision: issue.Revision, AssigneeIDs: []string{reviewer.MemberID}})
	assertForbidden(err)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, creator), project.ID, private.ID, workitemtx.UpdateRecordTxInput{Revision: private.Revision, Title: &badTitle})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, creator), project.ID, issue.ID, workitemtx.UpdateRecordTxInput{Revision: issue.Revision,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"类型权限不应绕过字段权限"`)}})
	requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, roleEditor), project.ID, issue.ID, workitemtx.UpdateRecordTxInput{Revision: issue.Revision,
		RoleAssignments: map[string][]string{"qa": {roleEditor.MemberID}}})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	opened, closed := "opened", "closed"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, creator), project.ID, issue.ID, workitemtx.UpdateRecordTxInput{Revision: issue.Revision, Status: &opened})
	assertForbidden(err)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, roleEditor), project.ID, issue.ID, workitemtx.UpdateRecordTxInput{Revision: issue.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, issue.ID, workitemtx.UpdateRecordTxInput{Revision: issue.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	transition := workitemtx.UpdateRecordTxInput{Revision: issue.Revision, Status: &closed, TransitionValues: map[string]json.RawMessage{
		"evidence": json.RawMessage(`"合法提交的审核证据"`),
	}}
	transition.Title = &badTitle
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, reviewer), project.ID, issue.ID, transition)
	assertForbidden(err)
	state, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, issue.ID)
	must(t, err)
	if state.Revision != issue.Revision || state.Title != issue.Title || state.Status != opened || state.Values["evidence"] != nil {
		t.Fatalf("failed mixed patch partially changed the item: %+v", state)
	}
	assertUnchanged(before)
	transition.Title = nil
	issue, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, reviewer), project.ID, issue.ID, transition)
	must(t, err)
	if issue.Status != closed || string(issue.Values["evidence"]) != `"合法提交的审核证据"` {
		t.Fatalf("transition-only update did not use its pinned role/form: %+v", issue)
	}

	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	nodeInput := workitemmodel.RecordNodeActionInput{Revision: unmatchedReviewNodeRevision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{
		"extended": json.RawMessage(`false`),
	}}
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, creator), project.ID, node.ID, "intake", nodeInput)
	assertForbidden(err)
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, reviewer), project.ID, node.ID, "intake", nodeInput)
	requireDomainError(t, err, http.StatusForbidden, "node_role_required")
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, node.ID, "intake", nodeInput)
	requireDomainError(t, err, http.StatusForbidden, "node_role_required")
	flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, node.ID)
	must(t, err)
	if flow.Revision != node.Revision || flow.Status != "draft" {
		t.Fatalf("rejected node action affected the pinned flow: %+v", flow)
	}
	assertUnchanged(before)
	node, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, node.ID, workitemtx.UpdateRecordTxInput{Revision: node.Revision,
		RoleAssignments: map[string][]string{"lead": {reviewer.MemberID}, "qa": {reviewer.MemberID}}})
	must(t, err)
	nodeInput.Revision = automationNodeActionRevision(t, world, reviewer, project.ID, node.ID, "intake")
	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, reviewer), project.ID, node.ID, "intake", nodeInput)
	must(t, err)
	if flow.Status != "building" || flow.Revision != node.Revision+1 {
		t.Fatalf("actor matching the current action rule and pinned node role could not proceed: %+v", flow)
	}

	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, creator), project.ID, issue.ID, lifecycleFixtureRevision(t, world, creator, project.ID, issue.ID), true)
	assertForbidden(err)
	assertUnchanged(before)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, assignee), project.ID, issue.ID, lifecycleFixtureRevision(t, world, assignee, project.ID, issue.ID), true)
	requireDomainError(t, err, http.StatusForbidden, "record_lifecycle_topology_authority_required")
	assertUnchanged(before)
	issue, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, issue.ID, lifecycleFixtureRevision(t, world, admin, project.ID, issue.ID), true)
	must(t, err)
	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, creator), project.ID, issue.ID, lifecycleFixtureRevision(t, world, creator, project.ID, issue.ID), true)
	assertForbidden(err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, assignee), project.ID, issue.ID, lifecycleFixtureRevision(t, world, assignee, project.ID, issue.ID), false)
	assertForbidden(err)
	assertUnchanged(before)
	issue, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, roleEditor), project.ID, issue.ID, lifecycleFixtureRevision(t, world, roleEditor, project.ID, issue.ID), false)
	must(t, err)
	if issue.ArchivedAt != nil {
		t.Fatal("configured restore role did not restore the record")
	}
	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, assignee), project.ID, issue.ID, lifecycleFixtureRevision(t, world, assignee, project.ID, issue.ID), false)
	assertForbidden(err)
	assertUnchanged(before)
	batch, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, admin), project.ID, issue.ID, "partially-guarded", planningmodel.CreateTaskTemplateApplyInput{})
	must(t, err)
	if len(batch.Items) != 2 || batch.Items[1].OwnerID != issue.ID || !slices.Equal(batch.Items[1].PredecessorIDs, []string{batch.Items[0].ID}) {
		t.Fatalf("admin action bypass did not leave ordinary task constraints active: %+v", batch)
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, issue.ID, lifecycleFixtureRevision(t, world, admin, project.ID, issue.ID), true)
	requireDomainError(t, err, http.StatusConflict, "record_has_active_children")

	appTitle := "应用写入仍需类型授权"
	before = actionPolicyCounts(t, db, admin.TenantID, project.ID)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, app), project.ID, appIssue.ID, workitemtx.UpdateRecordTxInput{Revision: appIssue.Revision, Title: &appTitle})
	assertForbidden(err)
	assertUnchanged(before)
	makeRecord(app, "open-entry", "省略动作规则保留应用旧行为")
	draft = *restrictedRelease.Definition
	draft.Types[1].ActionPolicy.Create.Applications = true
	draft.Types[1].ActionPolicy.Update.Applications = true
	appEnabled := publishAPITestTemplate(t, world, admin, space.ID, draft)
	enabledRelease, err := world.Definition.TemplateRelease(ctx, definitionActorForAPITest(t, admin), appEnabled.ID, appEnabled.Revision)
	must(t, err)
	if enabledRelease.Definition == nil {
		t.Fatal("application-enabled template lost its definition")
	}
	_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, *enabledRelease.Definition)
	must(t, err)
	_, err = world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, app), project.ID, "issue")
	must(t, err)
	createdByApp := makeRecord(app, "issue", "已明确允许的应用创建")
	appIssue, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, app), project.ID, appIssue.ID, workitemtx.UpdateRecordTxInput{Revision: appIssue.Revision, Title: &appTitle})
	must(t, err)
	if appIssue.Title != appTitle {
		t.Fatalf("app update ignored current policy or altered a pinned revision: old=%+v new=%+v", appIssue, createdByApp)
	}
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, appReader), project.ID, appIssue.ID, workitemtx.UpdateRecordTxInput{Revision: appIssue.Revision, Title: &appTitle})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, app), project.ID, appIssue.ID, workitemtx.UpdateRecordTxInput{Revision: appIssue.Revision, Status: &closed})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, "viewer")
	must(t, err)
	_, err = world.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, app), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "项目未授予写权限"}, "")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, assignee.MemberID, "viewer")
	must(t, err)
	_, err = world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, assignee), project.ID, "issue")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
}
