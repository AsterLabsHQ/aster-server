package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceFlowPrerequisitesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	const direction = store.CrossSpaceSyncSourceToTarget
	const unmet = "cross_space_flow_prerequisite_unmet"
	project := func(name string, config store.ProjectDefinition) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), name+"空间")
		must(t, err)
		config.Revision = 1
		release := publishDefinitionFixture(t, repo, owner, space.ID, config)
		result, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return result
	}
	sourceConfig := sampleProjectDefinition()
	sourceConfig.Types[0].VisibilityRules = []store.WorkItemVisibilityRule{{ID: "private-origin", Name: "来源隐私",
		Match: "all", Participants: true, Conditions: []store.WorkItemVisibilityCondition{
			{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"private"`)},
		}}}
	sourceConfig.Workflows[0].Statuses = append(sourceConfig.Workflows[0].Statuses,
		store.WorkflowStatus{ID: "queued", Name: "待交付", Category: "in_progress"})
	sourceConfig.Workflows[0].Transitions = append(sourceConfig.Workflows[0].Transitions,
		store.ProjectWorkflowTransition{From: "open", To: "queued"}, store.ProjectWorkflowTransition{From: "queued", To: "closed"},
		store.ProjectWorkflowTransition{From: "closed", To: "open"})
	targetConfig := sampleProjectDefinition()
	targetConfig.Workflows[0].Transitions = append(targetConfig.Workflows[0].Transitions, store.ProjectWorkflowTransition{From: "closed", To: "open"})
	source, target := project("前置判断来源", sourceConfig), project("前置判断接收", targetConfig)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "状态前置关联", ReverseName: "状态前置来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular", "hotfix"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	must(t, err)
	configured, err := crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision, Rules: []store.CrossSpaceFlowRule{{
			Name: "指定流转前置", Mode: store.CrossSpaceFlowPrerequisite,
			Source: store.CrossSpaceFlowSource{Kind: store.CrossSpaceFlowStatusTransition, WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
			Target: store.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
		}},
	})
	must(t, err)
	create := func(projectID, workflowID, title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, owner, projectID, store.CreateRecordInput{TypeID: "bug", WorkflowID: workflowID, Title: title}, "")
		must(t, err)
		return item
	}
	read := func(projectID, recordID string) store.Record {
		t.Helper()
		item, err := readWorkItemRecord(repo, ctx, owner, projectID, recordID)
		must(t, err)
		return item
	}
	transition := func(projectID, recordID, status string) error {
		t.Helper()
		item := read(projectID, recordID)
		_, err := updateRecordForTest(repo, ctx, owner, projectID, recordID, store.UpdateRecordInput{Revision: item.Revision, Status: &status})
		return err
	}
	receiver := create(target.ID, "regular", "接收项")
	blocked := func() {
		t.Helper()
		before := read(target.ID, receiver.ID)
		requireDomainError(t, transition(target.ID, receiver.ID, "closed"), http.StatusConflict, unmet)
		if after := read(target.ID, receiver.ID); after.Revision != before.Revision || after.Status != before.Status {
			t.Fatalf("unmet prerequisite changed receiver revision/status: %d/%s -> %d/%s", before.Revision, before.Status, after.Revision, after.Status)
		}
	}
	connect := func(item store.Record) {
		t.Helper()
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(owner), source.ID, item.ID, store.CreateCrossSpaceRecordLinkInput{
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
	must(t, transition(target.ID, receiver.ID, "closed"))
	must(t, transition(target.ID, receiver.ID, "open"))
	setPrivacy := func(value string) {
		t.Helper()
		item := read(source.ID, first.ID)
		_, err := updateRecordForTest(repo, ctx, owner, source.ID, first.ID, store.UpdateRecordInput{Revision: item.Revision,
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(value)}})
		must(t, err)
	}
	setPrivacy(`"private"`)
	blocked() // Even a project administrator cannot satisfy the gate from a private peer.
	setPrivacy(`null`)
	_, err = setWorkItemArchived(repo, ctx, owner, source.ID, second.ID, lifecycleFixtureRevision(t, repo, owner, source.ID, second.ID), true)
	must(t, err)
	blocked()
	_, err = setWorkItemArchived(repo, ctx, owner, source.ID, second.ID, lifecycleFixtureRevision(t, repo, owner, source.ID, second.ID), false)
	must(t, err)
	must(t, transition(target.ID, receiver.ID, "closed"))
	must(t, transition(target.ID, receiver.ID, "open"))
	revoked, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{ExpectedRevision: grant.Grant.Revision})
	must(t, err)
	blocked()
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	blocked()
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, direction,
		store.CrossSpaceFlowRulesInput{ExpectedRevision: configured.Rule.Revision, ExpectedGrantRevision: revoked.Grant.Revision})
	must(t, err)
	must(t, transition(target.ID, receiver.ID, "closed"))
	worked, err := store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
	must(t, err)
	if worked {
		t.Fatal("a manual status prerequisite unexpectedly produced a synchronization job")
	}
}
