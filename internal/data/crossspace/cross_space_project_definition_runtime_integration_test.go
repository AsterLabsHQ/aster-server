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

func TestCrossSpaceProjectOwnedSyncAndPrerequisiteOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	crossSpace := world.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const direction = crossspacemodel.CrossSpaceSyncSourceToTarget
	sourceSpace, err := world.Definition.CreateSpace(ctx, definitionActor(owner), "自有定义联动来源空间")
	must(t, err)
	targetSpace, err := world.Definition.CreateSpace(ctx, definitionActor(owner), "自有定义联动接收空间")
	must(t, err)
	localProject := func(spaceID, name string) definitionmodel.Project {
		t.Helper()
		project, err := world.Definition.CreateProject(ctx, definitionActor(owner), configmodel.CreateProjectInput{Name: name, SpaceID: spaceID})
		must(t, err)
		draft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActor(owner), project.ID)
		must(t, err)
		draft, err = world.Definition.SaveProjectDefinitionDraft(ctx, definitionActor(owner), project.ID, configmodel.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: projectfixture.SampleDefinition(),
		})
		must(t, err)
		_, err = world.Definition.PublishProjectDefinitionDraft(ctx, definitionActor(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		})
		must(t, err)
		return project
	}
	source := localProject(sourceSpace.ID, "授权发送项目")
	target := localProject(targetSpace.ID, "明确指定的接收项目")
	sibling := localProject(targetSpace.ID, "同空间的独立接收项目")
	endpoint := func(project definitionmodel.Project) crossspacemodel.CrossSpaceRelationEndpoint {
		return crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: project.SpaceID, ProjectID: project.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}}
	}
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "项目交付联动", ReverseName: "项目交付来源", Source: endpoint(source), Target: endpoint(target),
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	spaceAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(owner), source.SpaceID, spaceAdmin.MemberID, "admin")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(owner), source.ID, spaceAdmin.MemberID, "editor")
	must(t, err)
	_, err = crossSpace.ListCrossSpaceSync(ctx, crossSpaceActor(spaceAdmin), source.SpaceID, relation.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	fieldInput := crossspacemodel.CrossSpaceSyncGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}, FieldIDs: []string{"evidence"}}
	_, err = crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(spaceAdmin), source.SpaceID, relation.ID, direction, fieldInput)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	fieldGrant, err := crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, direction, fieldInput)
	must(t, err)
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction, crossspacemodel.CrossSpaceSyncRuleInput{
		Enabled: true, ExpectedGrantRevision: fieldGrant.Grant.Revision,
		Mappings: []crossspacemodel.CrossSpaceSyncFieldMapping{{SourceFieldID: "evidence", TargetFieldID: "evidence"}},
	})
	must(t, err)
	flowGrant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, direction,
		crossspacemodel.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction, crossspacemodel.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: flowGrant.Grant.Revision, Rules: []crossspacemodel.CrossSpaceFlowRule{{
			Name: "等待授权项目流转", Mode: crossspacemodel.CrossSpaceFlowPrerequisite,
			Source: crossspacemodel.CrossSpaceFlowSource{Kind: crossspacemodel.CrossSpaceFlowStatusTransition, WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
			Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
		}},
	})
	must(t, err)
	create := func(projectID, title string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), projectID, workitemmodel.CreateWorkItemInput{TypeID: "bug", WorkflowID: "regular", Title: title}, "")
		must(t, err)
		return record
	}
	from, to, unrelated := create(source.ID, "授权来源"), create(target.ID, "明示接收"), create(sibling.ID, "同空间旁支")
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: to.ID,
	})
	must(t, err)
	closeRecord := func(projectID string, record workitemmodel.Record) error {
		t.Helper()
		closed := "closed"
		_, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), projectID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &closed})
		return err
	}
	requireDomainError(t, closeRecord(target.ID, to), http.StatusConflict, "cross_space_flow_prerequisite_unmet")
	must(t, closeRecord(sibling.ID, unrelated))

	const evidence = `"已授权的来源更新"`
	from, err = world.WorkItems.UpdateRecord(ctx, workItemActor(owner), source.ID, from.ID, workitemtx.UpdateRecordTxInput{Revision: from.Revision,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(evidence)}})
	must(t, err)
	worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("project-owned source did not enqueue a field sync job")
	}
	to, err = world.WorkItems.Record(ctx, workItemActor(owner), target.ID, to.ID)
	must(t, err)
	hidden, err := world.WorkItems.Record(ctx, workItemActor(owner), sibling.ID, unrelated.ID)
	must(t, err)
	if string(to.Values["evidence"]) != evidence || string(hidden.Values["evidence"]) == evidence {
		t.Fatalf("field sync target evidence %s, sibling evidence %s", to.Values["evidence"], hidden.Values["evidence"])
	}
	requireDomainError(t, closeRecord(target.ID, to), http.StatusConflict, "cross_space_flow_prerequisite_unmet")
	must(t, closeRecord(source.ID, from))
	must(t, closeRecord(target.ID, to))
}
