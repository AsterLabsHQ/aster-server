package crossspace_test

import (
	"encoding/json"
	"net/http"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceFlowPrerequisitesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const direction = crossspacemodel.CrossSpaceSyncSourceToTarget
	const unmet = "cross_space_flow_prerequisite_unmet"
	project := func(name string, config configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name+"空间")
		must(t, err)
		result, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, config)
		must(t, err)
		return result
	}
	sourceConfig := projectfixture.SampleDefinition()
	sourceConfig.Types[0].VisibilityRules = []configmodel.WorkItemVisibilityRule{{ID: "private-origin", Name: "来源隐私",
		Match: "all", Participants: true, Conditions: []configmodel.WorkItemVisibilityCondition{
			{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"private"`)},
		}}}
	sourceConfig.Workflows[0].Statuses = append(sourceConfig.Workflows[0].Statuses,
		configmodel.WorkflowStatus{ID: "queued", Name: "待交付", Category: "in_progress"})
	sourceConfig.Workflows[0].Transitions = append(sourceConfig.Workflows[0].Transitions,
		configmodel.ProjectWorkflowTransition{From: "open", To: "queued"}, configmodel.ProjectWorkflowTransition{From: "queued", To: "closed"},
		configmodel.ProjectWorkflowTransition{From: "closed", To: "open"})
	targetConfig := projectfixture.SampleDefinition()
	targetConfig.Workflows[0].Transitions[0].FormID = "verify"
	targetConfig.Workflows[0].Transitions = append(targetConfig.Workflows[0].Transitions, configmodel.ProjectWorkflowTransition{From: "closed", To: "open"})
	source, target := project("前置判断来源", sourceConfig), project("前置判断接收", targetConfig)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "状态前置关联", ReverseName: "状态前置来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular", "hotfix"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, direction,
		crossspacemodel.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	must(t, err)
	configured, err := crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction, crossspacemodel.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision, Rules: []crossspacemodel.CrossSpaceFlowRule{{
			Name: "指定流转前置", Mode: crossspacemodel.CrossSpaceFlowPrerequisite,
			Source: crossspacemodel.CrossSpaceFlowSource{Kind: crossspacemodel.CrossSpaceFlowStatusTransition, WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
			Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
		}},
	})
	must(t, err)
	create := func(projectID, workflowID, title string) workitemmodel.Record {
		t.Helper()
		item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), projectID, workitemmodel.CreateWorkItemInput{TypeID: "bug", WorkflowID: workflowID, Title: title}, "")
		must(t, err)
		return item
	}
	read := func(projectID, recordID string) workitemmodel.Record {
		t.Helper()
		item, err := world.WorkItems.Record(ctx, workItemActor(owner), projectID, recordID)
		must(t, err)
		return item
	}
	move := func(projectID, recordID, status string, form map[string]json.RawMessage) error {
		t.Helper()
		item := read(projectID, recordID)
		_, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), projectID, recordID,
			workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &status, TransitionValues: form})
		return err
	}
	transition := func(projectID, recordID, status string) error { return move(projectID, recordID, status, nil) }
	verified := map[string]json.RawMessage{"evidence": json.RawMessage(`"已验证"`)}
	receiver := create(target.ID, "regular", "接收项")
	blocked := func() {
		t.Helper()
		before := read(target.ID, receiver.ID)
		// The form of this transition is empty at first. It must not hide the condition.
		requireDomainError(t, transition(target.ID, receiver.ID, "closed"), http.StatusConflict, unmet)
		reachable, err := world.WorkItems.RecordTransitionTargets(ctx, workItemActor(owner), target.ID, []string{receiver.ID})
		must(t, err)
		if targets := reachable.Items[0].Targets; len(targets) != 1 || targets[0].Allowed || targets[0].RequiresForm || targets[0].Code != unmet {
			t.Fatalf("the transition targets hide the unmet prerequisite: %+v", reachable.Items[0])
		}
		if after := read(target.ID, receiver.ID); after.Revision != before.Revision || after.Status != before.Status {
			t.Fatalf("unmet prerequisite changed receiver revision/status: %d/%s -> %d/%s", before.Revision, before.Status, after.Revision, after.Status)
		}
	}
	connect := func(item workitemmodel.Record) {
		t.Helper()
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, item.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: receiver.ID,
		})
		must(t, err)
	}
	blocked() // At least one matching origin is required.
	first, second := create(source.ID, "regular", "匹配来源一"), create(source.ID, "regular", "匹配来源二")
	connect(first)
	connect(second)
	connect(create(source.ID, "hotfix", "不参与规则的关联项"))
	must(t, transition(source.ID, first.ID, "closed"))
	blocked() // One valid origin does not excuse another incomplete origin.
	must(t, transition(source.ID, second.ID, "queued"))
	must(t, transition(source.ID, second.ID, "closed"))
	blocked() // The same destination status does not prove the configured prior edge.
	must(t, transition(source.ID, second.ID, "open"))
	must(t, transition(source.ID, second.ID, "closed"))
	_, err = db.ExecContext(ctx, `UPDATE spaces SET deleted_at = statement_timestamp(), deleted_by_member_id = $3, lifecycle_revision = 2
		WHERE (tenant_id, id) = ($1, $2)`, owner.TenantID, source.SpaceID, owner.MemberID)
	must(t, err)
	blocked() // The existing gate stays in place while its origins are recycled.
	_, err = db.ExecContext(ctx, `UPDATE spaces SET deleted_at = NULL, deleted_by_member_id = NULL, lifecycle_revision = 3
		WHERE (tenant_id, id) = ($1, $2)`, owner.TenantID, source.SpaceID)
	must(t, err)
	must(t, move(target.ID, receiver.ID, "closed", verified))
	must(t, transition(target.ID, receiver.ID, "open"))
	setPrivacy := func(value string) {
		t.Helper()
		item := read(source.ID, first.ID)
		_, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), source.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(value)}})
		must(t, err)
	}
	setPrivacy(`"private"`)
	blocked() // Even a project administrator cannot satisfy the gate from a private peer.
	setPrivacy(`null`)
	archived, err := world.WorkItems.SetRecordArchived(ctx, workItemActor(owner), source.ID, second.ID, read(source.ID, second.ID).WorkItemRevision, true)
	must(t, err)
	blocked()
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActor(owner), source.ID, second.ID, archived.WorkItemRevision, false)
	must(t, err)
	must(t, move(target.ID, receiver.ID, "closed", verified))
	must(t, transition(target.ID, receiver.ID, "open"))
	revoked, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, direction,
		crossspacemodel.CrossSpaceFlowGrantInput{ExpectedRevision: grant.Grant.Revision})
	must(t, err)
	blocked()
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	blocked()
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction,
		crossspacemodel.CrossSpaceFlowRulesInput{ExpectedRevision: configured.Rule.Revision, ExpectedGrantRevision: revoked.Grant.Revision})
	must(t, err)
	must(t, move(target.ID, receiver.ID, "closed", verified))
	worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("a manual status prerequisite unexpectedly produced a synchronization job")
	}
}
