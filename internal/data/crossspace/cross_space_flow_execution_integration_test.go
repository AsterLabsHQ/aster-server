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

func TestCrossSpaceFlowExecutionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const forward, reverse = crossspacemodel.CrossSpaceSyncSourceToTarget, crossspacemodel.CrossSpaceSyncTargetToSource
	project := func(name string) definitionmodel.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(owner), name+"空间")
		must(t, err)
		draft := projectfixture.SampleDefinition()
		draft.Workflows[0].Transitions = append(draft.Workflows[0].Transitions, configmodel.ProjectWorkflowTransition{From: "closed", To: "open"})
		item, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, draft)
		must(t, err)
		return item
	}
	source, target := project("流程来源"), project("流程接收")
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(owner), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "流程交付", ReverseName: "流程回流",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	grant := func(spaceID, direction string, revision int64, enabled bool) crossspacemodel.CrossSpaceFlowDirection {
		t.Helper()
		state, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(owner), spaceID, relation.ID, direction,
			crossspacemodel.CrossSpaceFlowGrantInput{ExpectedRevision: revision, Enabled: enabled, WorkflowIDs: []string{"regular"}})
		must(t, err)
		return state
	}
	rules := func(spaceID, direction string, input crossspacemodel.CrossSpaceFlowRulesInput) crossspacemodel.CrossSpaceFlowDirection {
		t.Helper()
		state, err := crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(owner), spaceID, relation.ID, direction, input)
		must(t, err)
		return state
	}
	sender := grant(source.SpaceID, forward, 0, true)
	forwardRules := rules(target.SpaceID, forward, crossspacemodel.CrossSpaceFlowRulesInput{Enabled: true, ExpectedGrantRevision: sender.Grant.Revision,
		Rules: []crossspacemodel.CrossSpaceFlowRule{{Name: "关闭接收项",
			Source: crossspacemodel.CrossSpaceFlowSource{Kind: crossspacemodel.CrossSpaceFlowStatusTransition, WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
			Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
		}},
	})
	receiver := grant(target.SpaceID, reverse, 0, true)
	reverseRules := rules(source.SpaceID, reverse, crossspacemodel.CrossSpaceFlowRulesInput{Enabled: true, ExpectedGrantRevision: receiver.Grant.Revision,
		Rules: []crossspacemodel.CrossSpaceFlowRule{{Name: "回流到来源项",
			Source: crossspacemodel.CrossSpaceFlowSource{Kind: crossspacemodel.CrossSpaceFlowStatusTransition, WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
			Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "closed", ToStatusID: "open"},
		}},
	})
	create := func(projectID, title string) string {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(owner), projectID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		return record.ID
	}
	from, to := create(source.ID, "流程来源项"), create(target.ID, "流程接收项")
	edge, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(owner), source.ID, from, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: target.ID, TargetRecordID: to,
	})
	must(t, err)
	read := func(projectID, recordID string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.Record(ctx, workItemActor(owner), projectID, recordID)
		must(t, err)
		return record
	}
	transition := func(projectID, recordID, status string) int64 {
		t.Helper()
		before := read(projectID, recordID)
		after, err := world.WorkItems.UpdateRecord(ctx, workItemActor(owner), projectID, recordID, workitemtx.UpdateRecordTxInput{Revision: before.Revision, Status: &status})
		must(t, err)
		return after.Revision
	}
	consume := func(expected bool) {
		t.Helper()
		worked, err := crossSpace.RunNextCrossSpaceSync(ctx)
		must(t, err)
		if worked != expected {
			t.Fatalf("worker processed = %v, want %v", worked, expected)
		}
	}
	assertRun := func(originRevision int64, status, code string) string {
		t.Helper()
		var id, actualStatus, actualCode, ruleID, edgeID string
		var fields int
		must(t, db.QueryRowContext(ctx, `SELECT id,status,code,workflow_rule_id,edge_id,cardinality(field_ids) FROM cross_space_sync_jobs
			WHERE (tenant_id,source_project_id,source_record_id,source_revision,direction)=($1,$2,$3,$4,$5)`,
			owner.TenantID, source.ID, from, originRevision, forward).Scan(&id, &actualStatus, &actualCode, &ruleID, &edgeID, &fields))
		if actualStatus != status || actualCode != code || ruleID != forwardRules.Rule.Rules[0].ID || edgeID != edge.ID || fields != 0 {
			t.Fatalf("run %s: status=%q code=%q rule=%q edge=%q fields=%d, want %q/%q", id, actualStatus, actualCode, ruleID, edgeID, fields, status, code)
		}
		return id
	}
	assertTarget := func(status string) {
		t.Helper()
		if current := read(target.ID, to); current.Status != status {
			t.Fatalf("target status %q, want %q", current.Status, status)
		}
	}

	first := transition(source.ID, from, "closed")
	assertRun(first, "pending", "")
	publishCrossSpaceTestModule(t, world, owner, source, "bug")
	transition(source.ID, from, "open")
	last := transition(source.ID, from, "closed")
	publishCrossSpaceTestModule(t, world, owner, target, "bug")
	consume(true)
	assertRun(first, "skipped", "source_process_superseded")
	assertTarget("open")
	// Changes outside status keep both source and receiver status clocks stable.
	title := "异步期间的接收项标题"
	before := read(target.ID, to)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(owner), target.ID, to, workitemtx.UpdateRecordTxInput{Revision: before.Revision, Title: &title})
	must(t, err)
	consume(true)
	applied := assertRun(last, "succeeded", "applied")
	assertTarget("closed")
	if current := read(target.ID, to); current.Title != title {
		t.Fatal("status transition overwrote an unrelated title edit")
	}
	var system bool
	var previousStatus, status string
	must(t, db.QueryRowContext(ctx, `SELECT actor_member_id IS NULL AND actor_application_id IS NULL AND private_changes IS NULL,
		details->>'previousStatus', details->>'status' FROM audit_events
		WHERE (tenant_id,project_id,resource_id,event_type,actor_cross_space_sync_job_id)=($1,$2,$3,'work_item.status_changed',$4)`,
		owner.TenantID, target.ID, to, applied).Scan(&system, &previousStatus, &status))
	if !system || previousStatus != "open" || status != "closed" {
		t.Fatalf("unexpected flow provenance: %v %s -> %s", system, previousStatus, status)
	}
	consume(false)

	rules(source.SpaceID, reverse, crossspacemodel.CrossSpaceFlowRulesInput{ExpectedRevision: reverseRules.Rule.Revision,
		ExpectedGrantRevision: receiver.Grant.Revision})
	transition(target.ID, to, "open")
	transition(source.ID, from, "open")
	conflict := transition(source.ID, from, "closed")
	transition(target.ID, to, "closed")
	transition(target.ID, to, "open")
	consume(true)
	assertRun(conflict, "skipped", "target_status_changed")
	assertTarget("open")

	transition(source.ID, from, "open")
	revokedJob := transition(source.ID, from, "closed")
	revoked := grant(source.SpaceID, forward, sender.Grant.Revision, false)
	restored := grant(source.SpaceID, forward, revoked.Grant.Revision, true)
	rules(target.SpaceID, forward, crossspacemodel.CrossSpaceFlowRulesInput{ExpectedRevision: forwardRules.Rule.Revision,
		ExpectedGrantRevision: restored.Grant.Revision, Enabled: true, Rules: forwardRules.Rule.Rules})
	consume(true)
	assertRun(revokedJob, "skipped", "authorization_changed")
	assertTarget("open")
	consume(false)
}
