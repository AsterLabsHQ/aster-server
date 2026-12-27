package crossspace_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceFlowConfigurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	sender := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	receiver := testworld.Actor{TenantID: sender.TenantID, MemberID: "zhou"}
	member := testworld.Actor{TenantID: sender.TenantID, MemberID: "chen"}
	const forward, reverse = crossspacemodel.CrossSpaceSyncSourceToTarget, crossspacemodel.CrossSpaceSyncTargetToSource
	source, err := world.Definition.CreateSpace(ctx, definitionActor(sender), "流程联动来源")
	must(t, err)
	target, err := world.Definition.CreateSpace(ctx, definitionActor(receiver), "流程联动接收")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(sender), source.ID, receiver.MemberID, "member")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(receiver), target.ID, sender.MemberID, "member")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(receiver), target.ID, member.MemberID, "member")
	must(t, err)
	origin := projectfixture.SampleDefinition()
	origin.Revision = 1
	origin.Types[0].WorkflowIDs = append(origin.Types[0].WorkflowIDs, "node-flow")
	origin.Workflows = append(origin.Workflows, configmodel.ProjectWorkflow{ID: "node-flow", Key: "node-flow", Name: "节点反馈", InitialStatusID: "draft",
		Statuses: []configmodel.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "active", Name: "处理中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"}},
		NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []configmodel.ProjectWorkflowNode{{ID: "prepare", Name: "公开准备", RoleIDs: []string{"qa"}},
				{ID: "confined-node", Name: "受限评审", RoleIDs: []string{"qa"}, Restricted: true}},
			Edges: []configmodel.ProjectNodeEdge{{From: "prepare", To: "confined-node"}},
		}})
	destination := projectfixture.SampleDefinition()
	destination.Revision = 1
	sourceProject, err := createConfiguredProject(ctx, world.Definition, sender, configmodel.CreateProjectInput{Name: "流程联动来源项目", SpaceID: source.ID}, origin)
	must(t, err)
	targetProject, err := createConfiguredProject(ctx, world.Definition, receiver, configmodel.CreateProjectInput{Name: "流程联动接收项目", SpaceID: target.ID}, destination)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(receiver), targetProject.ID, sender.MemberID, "editor")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sender), source.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "版本交付联动", ReverseName: "接收交付反馈",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.ID, ProjectID: sourceProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular", "node-flow"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.ID, ProjectID: targetProject.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(receiver), target.ID, relation.ID, relation.Revision)
	must(t, err)
	_, err = crossSpace.ListCrossSpaceFlows(ctx, crossSpaceActor(member), target.ID, relation.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	app := installConfigurationTestApp(t, world, sender, "流程联动权限应用")
	_, err = crossSpace.ListCrossSpaceFlows(ctx, crossSpaceActor(app), target.ID, relation.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	incompleteApp := crossSpaceActor(app)
	incompleteApp.InstallationID = ""
	_, err = crossSpace.ListCrossSpaceFlows(ctx, incompleteApp, target.ID, relation.ID)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	state := func(actor testworld.Actor, spaceID, direction string) crossspacemodel.CrossSpaceFlowDirection {
		t.Helper()
		views, err := crossSpace.ListCrossSpaceFlows(ctx, crossSpaceActor(actor), spaceID, relation.ID)
		must(t, err)
		if len(views) != 2 || views[0].Direction != forward || views[1].Direction != reverse {
			t.Fatalf("unexpected directional response: %+v", views)
		}
		if direction == forward {
			return views[0]
		}
		return views[1]
	}
	if initial := state(receiver, target.ID, forward); len(initial.SourceWorkflows) != 0 || len(initial.TargetWorkflows) != 1 || initial.TargetWorkflows[0].ID != "regular" ||
		len(initial.PrerequisiteTargetWorkflows) != 2 || !slices.ContainsFunc(initial.PrerequisiteTargetWorkflows, func(workflow crossspacemodel.CrossSpaceFlowWorkflow) bool {
		return workflow.ID == "hotfix" && len(workflow.Transitions) == 1
	}) {
		t.Fatalf("unguarded target catalog or pre-consent metadata incorrect: %+v", initial)
	}
	grantInput := crossspacemodel.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular", "node-flow"}}
	_, err = crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(receiver), target.ID, relation.ID, forward, grantInput)
	requireDomainError(t, err, http.StatusForbidden, "cross_space_flow_side_forbidden")
	granted, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(sender), source.ID, relation.ID, forward, grantInput)
	must(t, err)
	reverseGrant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(receiver), target.ID, relation.ID, reverse,
		crossspacemodel.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"hotfix"}})
	must(t, err)
	if !granted.Grant.Current || granted.Grant.Revision != 1 || reverseGrant.Grant.Revision != 1 || len(granted.TargetWorkflows) != 0 {
		t.Fatalf("grant sides or revision isolation failed: %+v %+v", granted, reverseGrant)
	}
	checkNodes := func(view crossspacemodel.CrossSpaceFlowDirection, want []crossspacemodel.CrossSpaceFlowItem) {
		t.Helper()
		for _, workflow := range view.SourceWorkflows {
			if workflow.ID == "node-flow" && slices.Equal(workflow.Nodes, want) {
				return
			}
		}
		t.Fatalf("unexpected authorized node metadata: %+v", view.SourceWorkflows)
	}
	checkNodes(state(receiver, target.ID, forward), []crossspacemodel.CrossSpaceFlowItem{{ID: "prepare", Name: "公开准备"}})
	statusRule := crossspacemodel.CrossSpaceFlowRule{Name: "常规交付", Source: crossspacemodel.CrossSpaceFlowSource{Kind: crossspacemodel.CrossSpaceFlowStatusTransition,
		WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
		Target: crossspacemodel.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"}}
	nodeRule := crossspacemodel.CrossSpaceFlowRule{Name: "公开节点完成", Source: crossspacemodel.CrossSpaceFlowSource{Kind: crossspacemodel.CrossSpaceFlowNodeCompleted,
		WorkflowID: "node-flow", NodeID: "prepare"}, Target: statusRule.Target}
	input := crossspacemodel.CrossSpaceFlowRulesInput{ExpectedGrantRevision: granted.Grant.Revision, Enabled: true}
	invalidRule := nodeRule
	invalidRule.Source.NodeID = "confined-node"
	input.Rules = []crossspacemodel.CrossSpaceFlowRule{invalidRule}
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(receiver), target.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_flow_rules")
	invalidRule = statusRule
	invalidRule.Target.WorkflowID = "hotfix"
	input.Rules = []crossspacemodel.CrossSpaceFlowRule{invalidRule}
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(receiver), target.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_flow_rules")
	prerequisite := invalidRule
	prerequisite.Name, prerequisite.Mode = "受限流转前置", crossspacemodel.CrossSpaceFlowPrerequisite
	input.Rules = []crossspacemodel.CrossSpaceFlowRule{statusRule, nodeRule, prerequisite}
	configured, err := crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(receiver), target.ID, relation.ID, forward, input)
	must(t, err)
	senderView := state(sender, source.ID, forward)
	if !configured.Effective || len(configured.Rule.Rules) != 3 || len(senderView.Rule.Rules)+len(senderView.PrerequisiteTargetWorkflows) != 0 ||
		!slices.ContainsFunc(configured.Rule.Rules, func(rule crossspacemodel.CrossSpaceFlowRule) bool {
			return rule.Mode == crossspacemodel.CrossSpaceFlowPrerequisite && rule.Target.WorkflowID == "hotfix"
		}) {
		t.Fatalf("rule configuration or source privacy failed: %+v", configured)
	}
	for _, rule := range configured.Rule.Rules {
		id, err := uuid.Parse(rule.ID)
		must(t, err)
		if id.Version() != 7 {
			t.Fatalf("expected system-generated rule UUIDv7: %s", id)
		}
	}
	input.ExpectedRevision, input.Rules = configured.Rule.Revision, slices.Clone(configured.Rule.Rules)
	slices.Reverse(input.Rules)
	unchanged, err := crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(receiver), target.ID, relation.ID, forward, input)
	must(t, err)
	if unchanged.Rule.Revision != configured.Rule.Revision {
		t.Fatal("equivalent rule ordering advanced the revision")
	}
	fieldGrant, err := crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(sender), source.ID, relation.ID, forward,
		crossspacemodel.CrossSpaceSyncGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}, FieldIDs: []string{"evidence"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(receiver), target.ID, relation.ID, forward, crossspacemodel.CrossSpaceSyncRuleInput{
		ExpectedGrantRevision: fieldGrant.Grant.Revision, Enabled: true,
		Mappings: []crossspacemodel.CrossSpaceSyncFieldMapping{{SourceFieldID: "evidence", TargetFieldID: "evidence"}},
	})
	must(t, err)
	_, err = crossSpace.ListCrossSpaceFlows(ctx, crossSpaceActor(sender), sourceProject.ID, relation.ID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	from, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(sender), sourceProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "来源缺陷"}, "")
	must(t, err)
	to, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(receiver), targetProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "目标缺陷"}, "")
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(sender), sourceProject.ID, from.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: targetProject.ID, TargetRecordID: to.ID,
	})
	must(t, err)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActor(sender), sourceProject.ID, from.ID, workitemtx.UpdateRecordTxInput{Revision: from.Revision,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"field only"`)}})
	must(t, err)
	var fieldJobs, flowJobs int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE workflow_rule_id = ''), count(*) FILTER (WHERE workflow_rule_id <> '')
		FROM cross_space_sync_jobs WHERE (tenant_id,relation_id,direction)=($1,$2,$3)`, sender.TenantID, relation.ID, forward).Scan(&fieldJobs, &flowJobs))
	if fieldJobs != 1 || flowJobs != 0 {
		t.Fatalf("field-only edit should queue only field sync, got field=%d flow=%d", fieldJobs, flowJobs)
	}
	setNodeRestriction := func(nodeID string, restricted bool) {
		t.Helper()
		current, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActor(sender), sourceProject.ID)
		must(t, err)
		draft := current.Configuration
		for _, workflow := range draft.Workflows {
			if workflow.ID == "node-flow" {
				for i := range workflow.NodeFlow.Nodes {
					if workflow.NodeFlow.Nodes[i].ID == nodeID {
						workflow.NodeFlow.Nodes[i].Restricted = restricted
						_, err := publishProjectDefinition(ctx, world.Definition, sender, sourceProject.ID, draft)
						must(t, err)
						return
					}
				}
			}
		}
		t.Fatalf("missing node flow configuration %s", nodeID)
	}
	setNodeRestriction("confined-node", false)
	checkNodes(state(receiver, target.ID, forward), []crossspacemodel.CrossSpaceFlowItem{{ID: "prepare", Name: "公开准备"}})
	setNodeRestriction("prepare", true)
	if stale := state(receiver, target.ID, forward); stale.Grant.Current || stale.Effective || len(stale.SourceWorkflows)+len(stale.Grant.WorkflowIDs)+len(stale.Rule.Rules) != 0 {
		t.Fatalf("obsolete release exposed source metadata or remained actionable: %+v", stale)
	}
	grantInput.ExpectedRevision, grantInput.WorkflowIDs = granted.Grant.Revision, []string{"regular"}
	_, err = crossSpace.SetCrossSpaceFlowGrant(ctx, crossSpaceActor(sender), source.ID, relation.ID, forward, grantInput)
	must(t, err)
	if narrowed := state(receiver, target.ID, forward); !narrowed.Grant.Current || narrowed.Effective ||
		len(narrowed.Rule.Rules) != 2 || slices.ContainsFunc(narrowed.Rule.Rules, func(rule crossspacemodel.CrossSpaceFlowRule) bool {
		return rule.Source.WorkflowID != "regular"
	}) {
		t.Fatalf("narrowed grant did not redact old rule while staling its generation: %+v", narrowed)
	}
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, crossSpaceActor(receiver), target.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_flow_grant_revision")
	if independent := state(sender, source.ID, reverse); !independent.Grant.Current || independent.Grant.Revision != reverseGrant.Grant.Revision {
		t.Fatalf("forward rewrite disturbed the reverse grant: %+v", independent)
	}
	fields, err := crossSpace.ListCrossSpaceSync(ctx, crossSpaceActor(receiver), target.ID, relation.ID)
	must(t, err)
	if len(fields) != 2 || !fields[0].Effective || fields[0].Grant.Revision != fieldGrant.Grant.Revision {
		t.Fatalf("workflow definition or consent changed field authorization: %+v", fields)
	}
	var audited, unsafe int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE details ?| ARRAY['workflowIds','sourceWorkflows','targetWorkflows','rules','nodeId'])
		FROM audit_events WHERE tenant_id=$1 AND event_type LIKE 'project.cross_space_flow_%' AND details->>'relationId'=$2`,
		sender.TenantID, relation.ID).Scan(&audited, &unsafe))
	if audited != 8 || unsafe != 0 {
		t.Fatalf("expected redacted two-sided configuration audit, got count=%d unsafe=%d", audited, unsafe)
	}
}
