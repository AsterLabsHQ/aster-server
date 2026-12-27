package crossspace_test

import (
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

func TestCrossSpaceStatusCannotArchiveTargetOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const direction = crossspacemodel.CrossSpaceSyncSourceToTarget
	project := func(name string, archive bool) definitionmodel.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name)
		must(t, err)
		definition := projectfixture.SampleDefinition()
		definition.Workflows[0].Statuses[1].ArchiveOnEnter = archive
		result, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, definition)
		must(t, err)
		return result
	}
	source, target := project("归档联动发送", false), project("归档联动接收", true)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "完成时联动归档", ReverseName: "归档来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(owner), source.SpaceID, relation.ID, direction,
		crossspacemodel.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction, crossspacemodel.CrossSpaceFlowRulesInput{
		Enabled: true, ExpectedGrantRevision: grant.Grant.Revision,
		Rules: []crossspacemodel.CrossSpaceFlowRule{{Name: "关闭接收工作项",
			Source: crossspacemodel.CrossSpaceFlowSource{Kind: crossspacemodel.CrossSpaceFlowStatusTransition, WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
			Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
		}},
	})
	must(t, err)
	from, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "来源项"}, "")
	must(t, err)
	to, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), target.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "待联动归档项"}, "")
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: to.ID,
	})
	must(t, err)
	closed := "closed"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(owner), source.ID, from.ID, workitemtx.UpdateRecordTxInput{Revision: from.Revision, Status: &closed})
	must(t, err)
	worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
	must(t, err)
	if !worked {
		t.Fatal("expected a pending cross-space transition job")
	}
	jobs, err := crossSpace.ListCrossSpaceSyncRuns(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, direction, crossspacemodel.ReceiptPageQuery{})
	must(t, err)
	if len(jobs.Items) != 1 || jobs.Items[0].Kind != "status_transition" || jobs.Items[0].Status != "skipped" || jobs.Items[0].Code != "target_action_denied" {
		t.Fatalf("worker used complete topology without authority: %+v", jobs.Items)
	}
	current, err := world.WorkItems.Record(ctx, workItemActor(owner), target.ID, to.ID)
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
