package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceProjectOwnedSyncAndPrerequisiteOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.CrossSpaceStoreForTest(openProjectModelTestDB(t, ctx))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	const direction = store.CrossSpaceSyncSourceToTarget
	sourceSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "自有定义联动来源空间")
	must(t, err)
	targetSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "自有定义联动接收空间")
	must(t, err)
	localProject := func(spaceID, name string) store.Project {
		t.Helper()
		project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: name, SpaceID: spaceID})
		must(t, err)
		draft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		draft, err = definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: sampleProjectDefinition(),
		})
		must(t, err)
		_, err = definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.PublishProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
		})
		must(t, err)
		return project
	}
	source := localProject(sourceSpace.ID, "授权发送项目")
	target := localProject(targetSpace.ID, "明确指定的接收项目")
	sibling := localProject(targetSpace.ID, "同空间的独立接收项目")
	endpoint := func(project store.Project) store.CrossSpaceRelationEndpoint {
		return store.CrossSpaceRelationEndpoint{SpaceID: project.SpaceID, ProjectID: project.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}}
	}
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "项目交付联动", ReverseName: "项目交付来源", Source: endpoint(source), Target: endpoint(target),
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	spaceAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), source.SpaceID, spaceAdmin.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), source.ID, spaceAdmin.MemberID, "editor")
	must(t, err)
	_, err = crossSpace.ListCrossSpaceSync(ctx, store.CrossSpaceActorForTest(spaceAdmin), source.SpaceID, relation.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	fieldInput := store.CrossSpaceSyncGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}, FieldIDs: []string{"evidence"}}
	_, err = crossSpace.SetCrossSpaceSyncGrant(ctx, store.CrossSpaceActorForTest(spaceAdmin), source.SpaceID, relation.ID, direction, fieldInput)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	fieldGrant, err := crossSpace.SetCrossSpaceSyncGrant(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, relation.ID, direction, fieldInput)
	must(t, err)
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, direction, store.CrossSpaceSyncRuleInput{
		Enabled: true, ExpectedGrantRevision: fieldGrant.Grant.Revision,
		Mappings: []store.CrossSpaceSyncFieldMapping{{SourceFieldID: "evidence", TargetFieldID: "evidence"}},
	})
	must(t, err)
	flowGrant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: flowGrant.Grant.Revision, Rules: []store.CrossSpaceFlowRule{{
			Name: "等待授权项目流转", Mode: store.CrossSpaceFlowPrerequisite,
			Source: store.CrossSpaceFlowSource{Kind: store.CrossSpaceFlowStatusTransition, WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
			Target: store.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
		}},
	})
	must(t, err)
	create := func(projectID, title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, owner, projectID, store.CreateRecordInput{TypeID: "bug", WorkflowID: "regular", Title: title}, "")
		must(t, err)
		return record
	}
	from, to, unrelated := create(source.ID, "授权来源"), create(target.ID, "明示接收"), create(sibling.ID, "同空间旁支")
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(owner), source.ID, from.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: to.ID,
	})
	must(t, err)
	closeRecord := func(projectID string, record store.Record) error {
		t.Helper()
		closed := "closed"
		_, err := updateRecordForTest(repo, ctx, owner, projectID, record.ID, store.UpdateRecordInput{Revision: record.Revision, Status: &closed})
		return err
	}
	requireDomainError(t, closeRecord(target.ID, to), http.StatusConflict, "cross_space_flow_prerequisite_unmet")
	must(t, closeRecord(sibling.ID, unrelated))

	const evidence = `"已授权的来源更新"`
	from, err = updateRecordForTest(repo, ctx, owner, source.ID, from.ID, store.UpdateRecordInput{Revision: from.Revision,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(evidence)}})
	must(t, err)
	worked, err := store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("project-owned source did not enqueue a field sync job")
	}
	to, err = readWorkItemRecord(repo, ctx, owner, target.ID, to.ID)
	must(t, err)
	hidden, err := readWorkItemRecord(repo, ctx, owner, sibling.ID, unrelated.ID)
	must(t, err)
	if string(to.Values["evidence"]) != evidence || string(hidden.Values["evidence"]) == evidence {
		t.Fatalf("field sync target evidence %s, sibling evidence %s", to.Values["evidence"], hidden.Values["evidence"])
	}
	requireDomainError(t, closeRecord(target.ID, to), http.StatusConflict, "cross_space_flow_prerequisite_unmet")
	must(t, closeRecord(source.ID, from))
	must(t, closeRecord(target.ID, to))
}
