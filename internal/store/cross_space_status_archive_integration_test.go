package store_test

import (
	"testing"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/store"
)

func TestCrossSpaceStatusCannotArchiveTargetOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	const direction = store.CrossSpaceSyncSourceToTarget
	project := func(name string, archive bool) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), name)
		must(t, err)
		definition := sampleProjectDefinition()
		definition.Revision = 1
		definition.Workflows[0].Statuses[1].ArchiveOnEnter = archive
		release := publishDefinitionFixture(t, repo, owner, space.ID, definition)
		result, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return result
	}
	source, target := project("归档联动发送", false), project("归档联动接收", true)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "完成时联动归档", ReverseName: "归档来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(owner), source.SpaceID, relation.ID, direction,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, direction, store.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []store.CrossSpaceFlowRule{{Name: "关闭接收工作项",
			Source: store.CrossSpaceFlowSource{Kind: store.CrossSpaceFlowStatusTransition, WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
			Target: store.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
		}},
	})
	must(t, err)
	from, err := createRecordForTest(repo, ctx, owner, source.ID, store.CreateRecordInput{TypeID: "bug", Title: "来源项"}, "")
	must(t, err)
	to, err := createRecordForTest(repo, ctx, owner, target.ID, store.CreateRecordInput{TypeID: "bug", Title: "待联动归档项"}, "")
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(owner), source.ID, from.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: to.ID,
	})
	must(t, err)
	closed := "closed"
	_, err = updateRecordForTest(repo, ctx, owner, source.ID, from.ID, store.UpdateRecordInput{Revision: from.Revision, Status: &closed})
	must(t, err)
	worked, err := store.CrossSpaceServiceForTest(repo).RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("expected a pending cross-space transition job")
	}
	jobs, err := crossSpace.ListCrossSpaceSyncRuns(ctx, store.CrossSpaceActorForTest(owner), target.SpaceID, relation.ID, direction, crossspacekit.ReceiptPageQuery{})
	must(t, err)
	if len(jobs.Items) != 1 || jobs.Items[0].Kind != "status_transition" || jobs.Items[0].Status != "skipped" || jobs.Items[0].Code != "target_action_denied" {
		t.Fatalf("worker used complete topology without authority: %+v", jobs.Items)
	}
	current, err := readWorkItemRecord(repo, ctx, owner, target.ID, to.ID)
	must(t, err)
	if current.Status != to.Status || current.Revision != to.Revision || current.ArchivedAt != nil {
		t.Fatalf("worker committed part of the rejected transition: %+v", current)
	}
	var effects int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events a JOIN event_outbox e ON e.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.resource_id)=($1,$2,$3)
		AND a.event_type IN ('work_item.status_changed','work_item.archived')`, owner.TenantID, target.ID, to.ID).Scan(&effects))
	if effects != 0 {
		t.Fatalf("worker wrote effects for the rejected transition: %d", effects)
	}
}
