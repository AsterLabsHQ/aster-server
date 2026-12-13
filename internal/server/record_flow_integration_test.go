package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordFlowOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, actor), "工作项运行空间")
	must(t, err)
	config := projectfixture.RecordFlowDefinition()
	draft := config
	v1 := publishAPITestTemplate(t, world, actor, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, actor, configmodel.CreateProjectInput{Name: "采用流程项目", SpaceID: space.ID}, v1)
	must(t, err)
	qa := testworld.Actor{TenantID: actor.TenantID, MemberID: "zhou", RequestID: "qa-transition"}
	editor := testworld.Actor{TenantID: actor.TenantID, MemberID: "chen"}
	for _, member := range []testworld.Actor{qa, editor} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, actor), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	_, err = world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, qa), project.ID)
	must(t, err)
	createForm, err := world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, editor), project.ID, "issue")
	must(t, err)
	if createForm.ConfigRevision != 1 ||
		createForm.DefaultWorkflowID != "ordinary" || len(createForm.Workflows) != 2 ||
		createForm.Workflows[0].ID != "ordinary" || createForm.Workflows[1].ID != "hotfix" ||
		createForm.Workflows[0].Name == "" || createForm.Workflows[1].Name == "" || createForm.CanAssignRoles {
		t.Fatalf("create form did not preserve the revision, workflow choices and role permissions: %+v", createForm)
	}

	defaultItem, err := createAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "常规缺陷"}, "")
	must(t, err)
	if defaultItem.WorkflowID != "ordinary" || defaultItem.Status != "open" || string(defaultItem.Values["switch"]) != "true" ||
		string(defaultItem.Values["effort"]) != "8" {
		t.Fatalf("default workflow or bound field defaults missing: %+v", defaultItem)
	}
	input := workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "紧急修复", WorkflowID: "hotfix", RoleAssignments: map[string][]string{"qa": {qa.MemberID}},
		Values: map[string]json.RawMessage{"switch": json.RawMessage("false"), "effort": json.RawMessage("0"), "memo": json.RawMessage("null")}}
	_, err = createAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, input, "")
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	invalid := input
	invalid.WorkflowID = "unbound-flow"
	_, err = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, invalid, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_workflow")
	invalid = input
	invalid.RoleAssignments = map[string][]string{"qa": {qa.MemberID, editor.MemberID}}
	_, err = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, invalid, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_cardinality")
	invalid.RoleAssignments = map[string][]string{"qa": {"fang"}}
	_, err = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, invalid, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_member")
	first, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, input, "flow-hotfix")
	must(t, err)
	if first.WorkflowID != "hotfix" || first.Status != "triage" ||
		string(first.Values["switch"]) != "false" || string(first.Values["effort"]) != "0" || first.Values["memo"] != nil ||
		string(first.Values["severity"]) != `"high"` || len(first.FlowTransitions) != 1 || first.FlowTransitions[0].Form == nil ||
		len(first.RoleDefinitions) != 2 || !slices.Equal(first.RoleAssignments["qa"], []string{qa.MemberID}) {
		t.Fatalf("adopted creation lost selected workflow, roles or explicit default overrides: %+v", first)
	}
	detailForm, err := world.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, actor), project.ID, first.ID)
	must(t, err)
	if len(detailForm.Workflows) != 0 || detailForm.DefaultWorkflowID != "" {
		t.Fatalf("detail form exposed creation-only metadata: %+v", detailForm)
	}
	withoutWorkflow, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: "支持成员角色的基础任务", RoleAssignments: map[string][]string{"developer": {qa.MemberID, editor.MemberID}},
	}, "")
	must(t, err)
	if withoutWorkflow.WorkflowID != "" || withoutWorkflow.Status != "todo" || len(withoutWorkflow.RoleAssignments["developer"]) != 2 {
		t.Fatalf("type without bound workflow did not retain generic behavior and configured roles: %+v", withoutWorkflow)
	}
	revokeItem, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, input, "flow-revoke")
	must(t, err)
	approved := "approved"
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: first.Revision, Status: &approved})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: first.Revision, Status: &approved,
		RoleAssignments: map[string][]string{"qa": {editor.MemberID}}})
	requireDomainError(t, err, http.StatusBadRequest, "role_status_update_conflict")
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: first.Revision, RoleAssignments: map[string][]string{}})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, qa, project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: first.Revision, Status: &approved})
	requireDomainError(t, err, http.StatusBadRequest, "transition_required_field")
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, qa, project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: first.Revision, Status: &approved,
		TransitionValues: map[string]json.RawMessage{"effort": json.RawMessage("31")}})
	requireDomainError(t, err, http.StatusBadRequest, "unknown_transition_field")

	draft.Types[0].FieldBindings = slices.DeleteFunc(draft.Types[0].FieldBindings, func(binding configmodel.ProjectFieldBinding) bool {
		return binding.FieldID == "proof"
	})
	draft.Forms[0].Fields = []configmodel.ProjectFormField{{FieldID: "handoff", Required: true}}
	draft.Fields[5].Kind = "number"
	draft.Workflows[1].Statuses[1].ID = "accepted-v2"
	draft.Workflows[1].Transitions[0].To = "accepted-v2"
	v2 := publishAPITestTemplate(t, world, actor, space.ID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, world, actor, project.ID, v2)
	must(t, err)
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, qa, project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: first.Revision,
		Values: map[string]json.RawMessage{"proof": json.RawMessage(`"cannot use ordinary editing"`)}})
	requireDomainError(t, err, http.StatusBadRequest, "unknown_field")
	numbered, err := updateAPITestRecord(t, world.WorkItems, ctx, qa, project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: first.Revision,
		Values: map[string]json.RawMessage{"handoff": json.RawMessage("12")}})
	must(t, err)
	updated, err := updateAPITestRecord(t, world.WorkItems, ctx, qa, project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: numbered.Revision, Status: &approved,
		TransitionValues: map[string]json.RawMessage{"proof": json.RawMessage(`"核对通过"`), "handoff": json.RawMessage(`"historical-only review evidence"`)}})
	must(t, err)
	if updated.Status != "approved" || string(updated.Values["proof"]) != `"核对通过"` || string(updated.Values["handoff"]) != "12" {
		t.Fatalf("history form could not finish without corrupting active field values: %+v", updated)
	}
	ordinary, err := updateAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: updated.Revision,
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

	newItem, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "采用新版流程", WorkflowID: "hotfix"}, "")
	must(t, err)
	if newItem.FlowTransitions[0].To != "accepted-v2" || newItem.FlowTransitions[0].Form.Fields[0].Kind != "number" {
		t.Fatalf("new record did not pin to the adopted v2 graph: %+v", newItem)
	}
	archived, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, actor), project.ID, first.ID, lifecycleFixtureRevision(t, world, actor, project.ID, first.ID), true)
	must(t, err)
	if archived.WorkflowID != "hotfix" || archived.FlowTransitions[0].Form.Fields[0].ID != "proof" {
		t.Fatalf("archive changed pinned flow metadata: %+v", archived)
	}
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, actor), project.ID, qa.MemberID))
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, actor), project.ID, qa.MemberID, "editor")
	must(t, err)
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, qa, project.ID, revokeItem.ID, workitemtx.UpdateRecordTxInput{Revision: revokeItem.Revision + 1, Status: &approved})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	rejoined, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, qa), project.ID, revokeItem.ID)
	must(t, err)
	if rejoined.Revision != revokeItem.Revision+1 || len(rejoined.RoleAssignments) != 0 {
		t.Fatalf("rejoining restored a stale runtime role grant: %+v", rejoined)
	}
	exerciseTemplateFlowGuards(t, world, actor, qa, project.ID, newItem.ID)
}

func exerciseTemplateFlowGuards(t *testing.T, world *projectfixture.World, admin, qa testworld.Actor, projectID, parentID string) {
	t.Helper()
	ctx := t.Context()
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), projectID)
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{{ID: "guarded-pack", Name: "需要检查的交付", ParentTypeID: "issue",
		Items: []configmodel.TaskTemplateItem{
			{ID: "prepare", TypeID: "guarded-task", Title: "先准备"},
			{ID: "deliver", TypeID: "guarded-task", Title: "再提交", DependsOn: []string{"prepare"}},
		}}}
	config, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), projectID, projectContent(config))
	must(t, err)
	application, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, qa), projectID, parentID, "guarded-pack", planningmodel.CreateTaskTemplateApplyInput{})
	must(t, err)
	if len(application.Items) != 2 || application.Items[1].WorkflowID != "guarded-flow" {
		t.Fatalf("generated tasks did not use the current adopted definition: %+v", application.Items)
	}
	before, after := application.Items[0], application.Items[1]
	started, done := "started", "done"
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, qa, projectID, before.ID, workitemtx.UpdateRecordTxInput{Revision: before.Revision, Status: &started})
	requireDomainError(t, err, http.StatusForbidden, "transition_role_required")
	assign := map[string][]string{"qa": {qa.MemberID}}
	before, err = updateAPITestRecord(t, world.WorkItems, ctx, admin, projectID, before.ID, workitemtx.UpdateRecordTxInput{Revision: before.Revision, RoleAssignments: assign})
	must(t, err)
	after, err = updateAPITestRecord(t, world.WorkItems, ctx, admin, projectID, after.ID, workitemtx.UpdateRecordTxInput{Revision: after.Revision, RoleAssignments: assign})
	must(t, err)
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, qa, projectID, after.ID, workitemtx.UpdateRecordTxInput{Revision: after.Revision, Status: &started})
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	before, err = updateAPITestRecord(t, world.WorkItems, ctx, qa, projectID, before.ID, workitemtx.UpdateRecordTxInput{Revision: before.Revision, Status: &started})
	must(t, err)
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, qa, projectID, before.ID, workitemtx.UpdateRecordTxInput{Revision: before.Revision, Status: &done})
	must(t, err)
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, qa, projectID, after.ID, workitemtx.UpdateRecordTxInput{Revision: after.Revision, Status: &started})
	must(t, err)
}
