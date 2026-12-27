package definition_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseProjectTemplateSimulation(t *testing.T, db *sql.DB, repo *projectfixture.World, owner, editor, foreign testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "流程模拟验收空间")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "member")
	must(t, err)
	save := func(name string, definitions configmodel.ProjectDefinition) configmodel.ProjectTemplateDraft {
		t.Helper()
		template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
			Name: name, SpaceID: space.ID, DraftOnly: true,
		})
		must(t, err)
		draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: 1, Name: name, Definition: &definitions,
		})
		must(t, err)
		return draft
	}
	statusDefinitions := projectfixture.SampleDefinition()
	statusDefinitions.Types[0].CreateFormID = "simulation-create"
	statusDefinitions.Types[0].FieldBindings[1].ReadRoleIDs = []string{"developer"}
	statusDefinitions.Types[0].FieldBindings[1].WriteRoleIDs = []string{"developer"}
	// A visible field in the initial sample controls whether evidence is required.
	statusDefinitions.Forms = append(statusDefinitions.Forms, configmodel.ProjectForm{
		ID: "simulation-create", Key: "simulation-create", Name: "模拟创建", TypeID: "bug", Context: "create",
		RequiredRoleIDs: []string{"qa"}, Fields: []configmodel.ProjectFormField{{FieldID: "priority"}, {
			FieldID: "evidence", RequiredWhen: &configmodel.ProjectFormCondition{FieldID: "priority", Equals: json.RawMessage(`"normal"`)},
		}},
	})
	statusDraft := save("状态流模拟", statusDefinitions)
	nodeDraft := save("节点流模拟", projectfixture.NodeFlowDefinition())
	before := snapshotTemplateSimulationEffects(t, db, owner.TenantID)

	input := configmodel.TemplateSimulationInput{DraftRevision: statusDraft.DraftRevision, TypeID: "bug", WorkflowID: "hotfix"}
	_, err = repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(editor), statusDraft.ID, input)
	requireStatus(t, err, http.StatusForbidden)
	_, err = repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(foreign), statusDraft.ID, input)
	requireStatus(t, err, http.StatusNotFound)
	stale := input
	stale.DraftRevision--
	_, err = repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(owner), statusDraft.ID, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_template_draft")
	missingRole, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(owner), statusDraft.ID, input)
	must(t, err)
	if missingRole.CreationIssue == nil || missingRole.CreationIssue.Code != "create_form_required_role" || len(missingRole.Steps) != 0 {
		t.Fatalf("creation ignored its required role: %+v", missingRole)
	}
	input.RoleAssignments = map[string][]string{"qa": {"simulated-qa"}, "developer": {"simulated-dev"}}
	input.Values = map[string]json.RawMessage{"priority": json.RawMessage(`"normal"`)}
	conditionalFailure, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(owner), statusDraft.ID, input)
	must(t, err)
	if conditionalFailure.CreationIssue == nil || conditionalFailure.CreationIssue.Code != "create_form_required_field" {
		t.Fatalf("creation ignored its conditional field: %+v", conditionalFailure)
	}
	input.Values = nil
	passStatus := configmodel.TemplateSimulationStep{ActorID: "simulated-qa", Action: "transition", TargetStatusID: "closed",
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"回归通过"`)}}
	wrongRole := passStatus
	wrongRole.ActorID = "simulated-dev"
	input.Steps = []configmodel.TemplateSimulationStep{wrongRole, passStatus}
	denied, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(owner), statusDraft.ID, input)
	must(t, err)
	requireSimulationRejection(t, denied, 0, "open", "transition_role_required")
	if _, exists := denied.Values["evidence"]; exists {
		t.Fatalf("rejected step changed sample values: %+v", denied)
	}
	input.Steps = []configmodel.TemplateSimulationStep{passStatus}
	fieldDenied, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(owner), statusDraft.ID, input)
	must(t, err)
	requireSimulationRejection(t, fieldDenied, 0, "open", "field_write_forbidden")
	input.RoleAssignments["developer"] = []string{"simulated-dev", "simulated-qa"}
	missingEvidence := passStatus
	missingEvidence.Values = nil
	input.Steps = []configmodel.TemplateSimulationStep{missingEvidence, passStatus}
	missing, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(owner), statusDraft.ID, input)
	must(t, err)
	requireSimulationRejection(t, missing, 0, "open", "transition_required_field")
	input.Steps = []configmodel.TemplateSimulationStep{passStatus}
	status, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(owner), statusDraft.ID, input)
	must(t, err)
	if status.DraftRevision != statusDraft.DraftRevision || status.Mode != "status" || status.WorkflowID != "hotfix" ||
		status.Status != "closed" || string(status.Values["priority"]) != `"urgent"` || string(status.Values["evidence"]) != `"回归通过"` ||
		len(status.Transitions) != 1 || status.Transitions[0].Form == nil || len(status.Statuses) != 2 ||
		len(status.Steps) != 1 || !status.Steps[0].Accepted || status.Steps[0].Index != 0 {
		t.Fatalf("status replay lost its pinned workflow, default, role, or form: %+v", status)
	}
	checkSimulatedNodeTimeline(t, repo, owner, nodeDraft)
	unchanged, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), statusDraft.ID)
	must(t, err)
	if !reflect.DeepEqual(unchanged, statusDraft) {
		t.Fatalf("simulation modified the editable draft: %+v", unchanged)
	}
	if after := snapshotTemplateSimulationEffects(t, db, owner.TenantID); before != after {
		t.Fatalf("simulation created durable rows (projects, items, template releases, audits/outbox): before=%v after=%v", before, after)
	}

	// The same template and inputs agree with an actual member's runtime after publication.
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), statusDraft.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: statusDraft.DraftRevision})
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "流程模拟对照", SpaceID: space.ID, TemplateID: release.ID})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	actual, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", WorkflowID: "hotfix", Title: "流程模拟对照项",
		RoleAssignments: map[string][]string{"qa": {editor.MemberID}, "developer": {editor.MemberID}}}, "template-sim-actual")
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, actual.ID, workitemtx.UpdateRecordTxInput{Revision: actual.Revision, Status: &passStatus.TargetStatusID})
	requireDomainError(t, err, http.StatusBadRequest, missing.Steps[0].Issue.Code)
	actual, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, actual.ID, workitemtx.UpdateRecordTxInput{Revision: actual.Revision,
		Status: &passStatus.TargetStatusID, TransitionValues: passStatus.Values})
	must(t, err)
	if actual.Status != status.Status || !reflect.DeepEqual(actual.Values, status.Values) {
		t.Fatalf("model branch diverges from runtime: runtime=%+v simulation=%+v", actual, status)
	}
}

func checkSimulatedNodeTimeline(t *testing.T, repo *projectfixture.World, owner testworld.Actor, draft configmodel.ProjectTemplateDraft) {
	t.Helper()
	ctx := t.Context()
	step := func(node, actor string, values map[string]json.RawMessage) configmodel.TemplateSimulationStep {
		return configmodel.TemplateSimulationStep{Action: "confirm", NodeID: node, ActorID: actor, Values: values}
	}
	intake := step("intake", "sim-lead", map[string]json.RawMessage{"extended": json.RawMessage(`true`)})
	build := step("build", "sim-dev", nil)
	vote := step("verify", "sim-qa-one", nil)
	finishVerification := step("verify", "sim-qa-two", map[string]json.RawMessage{"evidence": json.RawMessage(`"多人验证"`)})
	ship := step("ship", "sim-lead", nil)
	input := configmodel.TemplateSimulationInput{DraftRevision: draft.DraftRevision, TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {"sim-lead"}, "developer": {"sim-dev"}, "qa": {"sim-qa-one", "sim-qa-two"}},
	}
	premature := vote
	premature.Values = finishVerification.Values
	input.Steps = []configmodel.TemplateSimulationStep{intake, premature, finishVerification}
	partial, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(owner), draft.ID, input)
	must(t, err)
	requireSimulationRejection(t, partial, 1, "building", "node_values_requires_completion")
	if partial.NodeFlow == nil || len(requireNodeState(t, *partial.NodeFlow, "verify", "active").ConfirmedMemberIDs) != 0 {
		t.Fatalf("rejected early form submission recorded a vote: %+v", partial)
	}
	requireNodeState(t, *partial.NodeFlow, "build", "active")
	requireNodeState(t, *partial.NodeFlow, "quick", "skipped")
	requireNodeState(t, *partial.NodeFlow, "ship", "inactive")

	invalidReturn := configmodel.TemplateSimulationStep{Action: "return", ActorID: "sim-lead", NodeID: "ship", TargetNodeID: "quick", Reason: "重新选择检查路径"}
	input.Steps = []configmodel.TemplateSimulationStep{intake, build, vote, finishVerification, invalidReturn, ship}
	blocked, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(owner), draft.ID, input)
	must(t, err)
	requireSimulationRejection(t, blocked, 4, "building", "invalid_node_return")
	requireNodeState(t, *blocked.NodeFlow, "ship", "active")
	verified := requireNodeState(t, *blocked.NodeFlow, "verify", "completed")
	if !slices.Equal(verified.ConfirmedMemberIDs, []string{"sim-qa-one", "sim-qa-two"}) {
		t.Fatalf("replay lost quorum votes: %+v", verified)
	}
	validReturn := invalidReturn
	validReturn.TargetNodeID = "intake"
	reopenedIntake := intake
	reopenedIntake.Values = map[string]json.RawMessage{"extended": json.RawMessage(`false`)}
	input.Steps = []configmodel.TemplateSimulationStep{intake, build, vote, finishVerification, validReturn, reopenedIntake,
		step("quick", "sim-qa-one", nil), build, ship}
	completed, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(owner), draft.ID, input)
	must(t, err)
	if completed.Mode != "node" || completed.WorkflowID != "delivery-flow" || completed.Status != "released" || completed.NodeFlow == nil ||
		completed.NodeFlow.State != "completed" ||
		len(completed.Steps) != len(input.Steps) || completed.Steps[4].Status != "draft" ||
		slices.ContainsFunc(completed.Steps, func(item configmodel.TemplateSimulationStepResult) bool { return !item.Accepted }) {
		t.Fatalf("node replay failed to return, choose fallback and complete: %+v", completed)
	}
	requireNodeState(t, *completed.NodeFlow, "verify", "skipped")
	requireNodeState(t, *completed.NodeFlow, "quick", "completed")
	if attempt := requireNodeAttempt(t, *completed.NodeFlow, "ship", 1); attempt.ReturnTargetNodeID != "intake" ||
		attempt.ReturningMemberID != "sim-lead" || attempt.InvalidatedAt == nil || attempt.ReturnReason != validReturn.Reason {
		t.Fatalf("simulation lost the returned attempt: %+v", attempt)
	}
}

func requireSimulationRejection(t *testing.T, result configmodel.TemplateSimulationResult, index int, status, code string) {
	t.Helper()
	if result.Status != status || len(result.Steps) != index+1 {
		t.Fatalf("simulation continued past step %d or changed status: %+v", index, result)
	}
	last := result.Steps[index]
	if last.Index != index || last.Status != status || last.Accepted || last.Issue == nil || last.Issue.Code != code {
		t.Fatalf("unexpected result for rejected step %d: %+v", index, last)
	}
}

func snapshotTemplateSimulationEffects(t *testing.T, db *sql.DB, tenantID string) [7]int64 {
	t.Helper()
	var counts [7]int64
	err := db.QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM projects WHERE tenant_id=$1),
		(SELECT count(*) FROM records WHERE tenant_id=$1),
		(SELECT count(*) FROM project_template_revisions WHERE tenant_id=$1),
		(SELECT count(*) FROM audit_events WHERE tenant_id=$1),
		(SELECT count(*) FROM event_outbox WHERE tenant_id=$1),
		(SELECT count(*) FROM space_audit_events WHERE tenant_id=$1),
		(SELECT count(*) FROM space_event_outbox WHERE tenant_id=$1)`, tenantID).
		Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4], &counts[5], &counts[6])
	must(t, err)
	return counts
}
