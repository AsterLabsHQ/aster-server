package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseRecordFlow(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, actor, "工作项运行空间")
	must(t, err)
	config := recordFlowTestConfiguration()
	draft, err := repo.SaveSpaceDraft(ctx, actor, space.ID, config)
	must(t, err)
	v1, err := repo.PublishSpaceDraft(ctx, actor, space.ID, draft.Revision)
	must(t, err)
	project, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "采用流程项目", SpaceID: space.ID, SpaceReleaseRevision: v1.Revision})
	must(t, err)
	qa := store.Principal{TenantID: actor.TenantID, MemberID: "zhou", RequestID: "qa-transition"}
	editor := store.Principal{TenantID: actor.TenantID, MemberID: "chen"}
	for _, member := range []store.Principal{qa, editor} {
		_, err = repo.SetProjectMember(ctx, actor, project.ID, member.MemberID, "editor")
		must(t, err)
	}
	_, err = repo.SpaceRelease(ctx, qa, space.ID, v1.Revision)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	view, err := repo.Workspace(ctx, qa, project.ID)
	must(t, err)
	if view.SpaceRelease == nil || view.SpaceRelease.Revision != v1.Revision || len(view.SpaceRelease.Configuration.Fields) != 7 ||
		len(view.SpaceRelease.Configuration.Roles) != 2 || len(view.SpaceRelease.Configuration.Workflows) != 3 || len(view.SpaceRelease.Configuration.Forms) != 1 {
		t.Fatalf("workspace lost runtime definitions or returned unbound space data: %+v", view.SpaceRelease)
	}
	createForm, err := repo.CreateRecordForm(ctx, editor, project.ID, "issue")
	must(t, err)
	if createForm.SpaceReleaseRevision != v1.Revision || createForm.ConfigRevision != 1 ||
		createForm.DefaultWorkflowID != "ordinary" || len(createForm.Workflows) != 2 ||
		createForm.Workflows[0].ID != "ordinary" || createForm.Workflows[1].ID != "hotfix" ||
		createForm.Workflows[0].Name == "" || createForm.Workflows[1].Name == "" || createForm.CanAssignRoles {
		t.Fatalf("create form did not preserve the revision, workflow choices and role permissions: %+v", createForm)
	}

	defaultItem, err := repo.CreateRecord(ctx, editor, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "常规缺陷"}, "")
	must(t, err)
	if defaultItem.WorkflowID != "ordinary" || defaultItem.Status != "open" || string(defaultItem.Values["switch"]) != "true" ||
		string(defaultItem.Values["effort"]) != "8" {
		t.Fatalf("default workflow or bound field defaults missing: %+v", defaultItem)
	}
	input := store.CreateRecordInput{TypeID: "issue", Title: "紧急修复", WorkflowID: "hotfix", RoleAssignments: map[string][]string{"qa": {qa.MemberID}},
		Values: map[string]json.RawMessage{"switch": json.RawMessage("false"), "effort": json.RawMessage("0"), "memo": json.RawMessage("null")}}
	_, err = repo.CreateRecord(ctx, editor, project.ID, input, "")
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	invalid := input
	invalid.WorkflowID = "unbound-flow"
	_, err = repo.CreateRecord(ctx, actor, project.ID, invalid, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_workflow")
	invalid = input
	invalid.RoleAssignments = map[string][]string{"qa": {qa.MemberID, editor.MemberID}}
	_, err = repo.CreateRecord(ctx, actor, project.ID, invalid, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_cardinality")
	invalid.RoleAssignments = map[string][]string{"qa": {"fang"}}
	_, err = repo.CreateRecord(ctx, actor, project.ID, invalid, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_member")
	first, err := repo.CreateRecord(ctx, actor, project.ID, input, "flow-hotfix")
	must(t, err)
	if first.WorkflowID != "hotfix" || first.Status != "triage" || first.SpaceReleaseRevision != v1.Revision ||
		string(first.Values["switch"]) != "false" || string(first.Values["effort"]) != "0" || first.Values["memo"] != nil ||
		string(first.Values["severity"]) != `"high"` || len(first.FlowTransitions) != 1 || first.FlowTransitions[0].Form == nil ||
		len(first.RoleDefinitions) != 2 || !slices.Equal(first.RoleAssignments["qa"], []string{qa.MemberID}) {
		t.Fatalf("adopted creation lost selected workflow, roles or explicit default overrides: %+v", first)
	}
	detailForm, err := repo.RecordDetailForm(ctx, actor, project.ID, first.ID)
	must(t, err)
	if len(detailForm.Workflows) != 0 || detailForm.DefaultWorkflowID != "" || detailForm.SpaceReleaseRevision != 0 {
		t.Fatalf("detail form exposed creation-only metadata: %+v", detailForm)
	}
	withoutWorkflow, err := repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{
		TypeID: "task", Title: "支持成员角色的基础任务", RoleAssignments: map[string][]string{"developer": {qa.MemberID, editor.MemberID}},
	}, "")
	must(t, err)
	if withoutWorkflow.WorkflowID != "" || withoutWorkflow.SpaceReleaseRevision != 1 || withoutWorkflow.Status != "todo" || len(withoutWorkflow.RoleAssignments["developer"]) != 2 {
		t.Fatalf("type without bound workflow did not retain generic behavior and configured roles: %+v", withoutWorkflow)
	}
	revokeItem, err := repo.CreateRecord(ctx, actor, project.ID, input, "flow-revoke")
	must(t, err)
	approved := "approved"
	_, err = repo.UpdateRecord(ctx, actor, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision, Status: &approved})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	_, err = repo.UpdateRecord(ctx, editor, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision, Status: &approved,
		RoleAssignments: map[string][]string{"qa": {editor.MemberID}}})
	requireDomainError(t, err, http.StatusBadRequest, "role_status_update_conflict")
	_, err = repo.UpdateRecord(ctx, editor, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision, RoleAssignments: map[string][]string{}})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.UpdateRecord(ctx, qa, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision, Status: &approved})
	requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
	_, err = repo.UpdateRecord(ctx, qa, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision, Status: &approved,
		TransitionValues: map[string]json.RawMessage{"effort": json.RawMessage("31")}})
	requireDomainError(t, err, http.StatusBadRequest, "unknown_transition_field")

	draft.Types[0].FieldBindings = slices.DeleteFunc(draft.Types[0].FieldBindings, func(binding store.SpaceFieldBinding) bool {
		return binding.FieldID == "proof"
	})
	draft.Forms[0].Fields = []store.SpaceFormField{{FieldID: "handoff", Required: true}}
	draft.Fields[5].Kind = "number"
	draft.Workflows[1].Statuses[1].ID = "accepted-v2"
	draft.Workflows[1].Transitions[0].To = "accepted-v2"
	draft, err = repo.SaveSpaceDraft(ctx, actor, space.ID, draft)
	must(t, err)
	v2, err := repo.PublishSpaceDraft(ctx, actor, space.ID, draft.Revision)
	must(t, err)
	_, err = repo.AdoptProjectSpaceRelease(ctx, actor, project.ID, 1, v2.Revision)
	must(t, err)
	_, err = repo.UpdateRecord(ctx, qa, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision,
		Values: map[string]json.RawMessage{"proof": json.RawMessage(`"cannot use ordinary editing"`)}})
	requireDomainError(t, err, http.StatusBadRequest, "unknown_field")
	numbered, err := repo.UpdateRecord(ctx, qa, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision,
		Values: map[string]json.RawMessage{"handoff": json.RawMessage("12")}})
	must(t, err)
	updated, err := repo.UpdateRecord(ctx, qa, project.ID, first.ID, store.UpdateRecordInput{Revision: numbered.Revision, Status: &approved,
		TransitionValues: map[string]json.RawMessage{"proof": json.RawMessage(`"核对通过"`), "handoff": json.RawMessage(`"historical-only review evidence"`)}})
	must(t, err)
	if updated.Status != "approved" || updated.SpaceReleaseRevision != v1.Revision || string(updated.Values["proof"]) != `"核对通过"` || string(updated.Values["handoff"]) != "12" {
		t.Fatalf("history form could not finish without corrupting active field values: %+v", updated)
	}
	ordinary, err := repo.UpdateRecord(ctx, editor, project.ID, first.ID, store.UpdateRecordInput{Revision: updated.Revision,
		Values: map[string]json.RawMessage{"effort": json.RawMessage("10")}})
	must(t, err)
	if string(ordinary.Values["proof"]) != `"核对通过"` {
		t.Fatalf("ordinary edits dropped historical attributes: %+v", ordinary.Values)
	}
	var privateCount, leaked int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE a.private_changes::text LIKE '%historical-only review evidence%'),
		count(*) FILTER (WHERE e.payload::text LIKE '%historical-only review evidence%' OR a.details::text LIKE '%historical-only review evidence%')
		FROM audit_events a JOIN event_outbox e ON e.event_id=a.id WHERE a.tenant_id=$1 AND a.project_id=$2 AND a.resource_id=$3`,
		actor.TenantID, project.ID, first.ID).Scan(&privateCount, &leaked))
	if privateCount != 1 || leaked != 0 {
		t.Fatalf("historical-only conflicting submission not isolated: private=%d leaked=%d", privateCount, leaked)
	}

	newItem, err := repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "采用新版流程", WorkflowID: "hotfix"}, "")
	must(t, err)
	if newItem.SpaceReleaseRevision != v2.Revision || newItem.FlowTransitions[0].To != "accepted-v2" || newItem.FlowTransitions[0].Form.Fields[0].Kind != "number" {
		t.Fatalf("new record did not pin to the adopted v2 graph: %+v", newItem)
	}
	archived, err := repo.SetRecordArchived(ctx, actor, project.ID, first.ID, ordinary.Revision, true)
	must(t, err)
	if archived.WorkflowID != "hotfix" || archived.SpaceReleaseRevision != 1 || archived.FlowTransitions[0].Form.Fields[0].ID != "proof" {
		t.Fatalf("archive changed pinned flow metadata: %+v", archived)
	}
	must(t, repo.RemoveProjectMember(ctx, actor, project.ID, qa.MemberID))
	_, err = repo.SetProjectMember(ctx, actor, project.ID, qa.MemberID, "editor")
	must(t, err)
	_, err = repo.UpdateRecord(ctx, qa, project.ID, revokeItem.ID, store.UpdateRecordInput{Revision: revokeItem.Revision + 1, Status: &approved})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	view, err = repo.Workspace(ctx, qa, project.ID)
	must(t, err)
	for _, record := range view.Records {
		if record.ID == revokeItem.ID && (record.Revision != revokeItem.Revision+1 || len(record.RoleAssignments) != 0) {
			t.Fatalf("rejoining restored a stale runtime role grant: %+v", record)
		}
	}
	exerciseTemplateFlowGuards(t, repo, actor, qa, project.ID, newItem.ID)
}

func exerciseTemplateFlowGuards(t *testing.T, repo *store.Store, admin, qa store.Principal, projectID, parentID string) {
	t.Helper()
	ctx := t.Context()
	config, err := repo.Config(ctx, admin, projectID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{{ID: "guarded-pack", Name: "需要检查的交付", ParentTypeID: "issue",
		Items: []store.TaskTemplateItem{
			{ID: "prepare", TypeID: "guarded-task", Title: "先准备"},
			{ID: "deliver", TypeID: "guarded-task", Title: "再提交", DependsOn: []string{"prepare"}},
		}}}
	config, err = repo.PublishConfig(ctx, admin, projectID, config)
	must(t, err)
	application, err := repo.ApplyTaskTemplate(ctx, qa, projectID, parentID, "guarded-pack", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(application.Items) != 2 || application.Items[1].WorkflowID != "guarded-flow" || application.Items[1].SpaceReleaseRevision != config.SpaceReleaseRevision {
		t.Fatalf("generated tasks did not use the current adopted definition: %+v", application.Items)
	}
	before, after := application.Items[0], application.Items[1]
	started, done := "started", "done"
	_, err = repo.UpdateRecord(ctx, qa, projectID, before.ID, store.UpdateRecordInput{Revision: before.Revision, Status: &started})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	assign := map[string][]string{"qa": {qa.MemberID}}
	before, err = repo.UpdateRecord(ctx, admin, projectID, before.ID, store.UpdateRecordInput{Revision: before.Revision, RoleAssignments: assign})
	must(t, err)
	after, err = repo.UpdateRecord(ctx, admin, projectID, after.ID, store.UpdateRecordInput{Revision: after.Revision, RoleAssignments: assign})
	must(t, err)
	_, err = repo.UpdateRecord(ctx, qa, projectID, after.ID, store.UpdateRecordInput{Revision: after.Revision, Status: &started})
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	before, err = repo.UpdateRecord(ctx, qa, projectID, before.ID, store.UpdateRecordInput{Revision: before.Revision, Status: &started})
	must(t, err)
	_, err = repo.UpdateRecord(ctx, qa, projectID, before.ID, store.UpdateRecordInput{Revision: before.Revision, Status: &done})
	must(t, err)
	_, err = repo.UpdateRecord(ctx, qa, projectID, after.ID, store.UpdateRecordInput{Revision: after.Revision, Status: &started})
	must(t, err)
}

func recordFlowTestConfiguration() store.SpaceConfiguration {
	return store.SpaceConfiguration{Revision: 1,
		Types: []store.SpaceType{
			{ID: "issue", Key: "issue", Name: "缺陷", RoleIDs: []string{"qa", "developer"}, WorkflowIDs: []string{"ordinary", "hotfix"}, DefaultWorkflowID: "ordinary",
				FieldBindings: []store.SpaceFieldBinding{
					{FieldID: "severity", Required: true, DefaultValue: json.RawMessage(`"high"`)},
					{FieldID: "switch", DefaultValue: json.RawMessage("true")}, {FieldID: "effort", DefaultValue: json.RawMessage("8")},
					{FieldID: "memo", DefaultValue: json.RawMessage(`"自动备注"`)}, {FieldID: "proof"}, {FieldID: "handoff"}, {FieldID: "phase"},
				}},
			{ID: "task", Key: "task", Name: "工序任务", IsTask: true, RoleIDs: []string{"developer"}},
			{ID: "guarded-task", Key: "guarded-task", Name: "待授权任务", IsTask: true, RoleIDs: []string{"qa"}, WorkflowIDs: []string{"guarded-flow"}, DefaultWorkflowID: "guarded-flow"},
		},
		Fields: []store.SpaceField{
			{ID: "severity", Key: "severity", Name: "紧急程度", Kind: "select", Options: []store.Option{{ID: "high", Label: "紧急"}}},
			{ID: "switch", Key: "switch", Name: "需要回归", Kind: "boolean"}, {ID: "effort", Key: "effort", Name: "工时", Kind: "number"},
			{ID: "memo", Key: "memo", Name: "备注", Kind: "text"}, {ID: "proof", Key: "proof", Name: "验证意见", Kind: "text"},
			{ID: "handoff", Key: "handoff", Name: "交接", Kind: "text"}, {ID: "phase", Key: "phase", Name: "阶段", Kind: "text"},
			{ID: "unbound", Key: "unbound", Name: "空间独有字段", Kind: "text"},
		},
		Roles: []store.SpaceRole{{ID: "qa", Key: "qa", Name: "测试"}, {ID: "developer", Key: "developer", Name: "开发", Multiple: true}, {ID: "unbound-role", Key: "unbound-role", Name: "空间独有角色"}},
		Workflows: []store.SpaceWorkflow{
			{ID: "ordinary", Key: "ordinary", Name: "常规缺陷", InitialStatusID: "open", Statuses: []store.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已关闭", Category: "done"},
			}, Transitions: []store.SpaceWorkflowTransition{{From: "open", To: "closed"}}},
			{ID: "hotfix", Key: "hotfix", Name: "紧急修复", InitialStatusID: "triage", Statuses: []store.WorkflowStatus{
				{ID: "triage", Name: "待测试", Category: "todo"}, {ID: "approved", Name: "获批", Category: "done"},
			}, Transitions: []store.SpaceWorkflowTransition{{From: "triage", To: "approved", RoleIDs: []string{"qa"}, FormID: "qa-form"}}},
			{ID: "unbound-flow", Key: "unbound-flow", Name: "空间独有流程", InitialStatusID: "draft", Statuses: []store.WorkflowStatus{{ID: "draft", Name: "未开始", Category: "todo"}}},
			{ID: "guarded-flow", Key: "guarded-flow", Name: "任务处理", InitialStatusID: "queued", Statuses: []store.WorkflowStatus{
				{ID: "queued", Name: "待处理", Category: "todo"}, {ID: "started", Name: "已开始", Category: "in_progress"}, {ID: "done", Name: "完成", Category: "done"},
			}, Transitions: []store.SpaceWorkflowTransition{{From: "queued", To: "started", RoleIDs: []string{"qa"}}, {From: "started", To: "done"}}},
		},
		Forms: []store.SpaceForm{
			{ID: "qa-form", Key: "qa-form", Name: "测试确认", TypeID: "issue", Context: "transition", Fields: []store.SpaceFormField{{FieldID: "proof", Required: true}, {FieldID: "handoff", Required: true}}},
			{ID: "unused-form", Key: "unused-form", Name: "待启用的表单", TypeID: "issue", Context: "transition"},
		},
	}
}
