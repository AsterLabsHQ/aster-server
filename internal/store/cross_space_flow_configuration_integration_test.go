package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"ones.local/backend/internal/store"
)

func TestCrossSpaceFlowConfigurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	sender := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	receiver := store.Principal{TenantID: sender.TenantID, MemberID: "zhou"}
	member := store.Principal{TenantID: sender.TenantID, MemberID: "chen"}
	const forward, reverse = store.CrossSpaceSyncSourceToTarget, store.CrossSpaceSyncTargetToSource
	source, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(sender), "流程联动来源")
	must(t, err)
	target, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(receiver), "流程联动接收")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(sender), source.ID, receiver.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(receiver), target.ID, sender.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(receiver), target.ID, member.MemberID, "member")
	must(t, err)
	origin := sampleProjectDefinition()
	origin.Revision = 1
	origin.Types[0].WorkflowIDs = append(origin.Types[0].WorkflowIDs, "node-flow")
	origin.Workflows = append(origin.Workflows, store.ProjectWorkflow{ID: "node-flow", Key: "node-flow", Name: "节点反馈", InitialStatusID: "draft",
		Statuses: []store.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "active", Name: "处理中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"}},
		NodeFlow: &store.ProjectNodeFlow{StartNodeID: "prepare", InProgressStatusID: "active", CompletedStatusID: "done",
			Nodes: []store.ProjectWorkflowNode{{ID: "prepare", Name: "公开准备", RoleIDs: []string{"qa"}},
				{ID: "confined-node", Name: "受限评审", RoleIDs: []string{"qa"}, Restricted: true}},
			Edges: []store.ProjectNodeEdge{{From: "prepare", To: "confined-node"}},
		}})
	originRelease := publishDefinitionFixture(t, repo, sender, source.ID, origin)
	destination := sampleProjectDefinition()
	destination.Revision = 1
	targetRelease := publishDefinitionFixture(t, repo, receiver, target.ID, destination)
	sourceProject, err := createProjectFromDefinition(ctx, repo, sender, store.CreateProjectInput{Name: "流程联动来源项目", SpaceID: source.ID}, originRelease.Revision)
	must(t, err)
	targetProject, err := createProjectFromDefinition(ctx, repo, receiver, store.CreateProjectInput{Name: "流程联动接收项目", SpaceID: target.ID}, targetRelease.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(receiver), targetProject.ID, sender.MemberID, "editor")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(sender), source.ID, store.CreateCrossSpaceRelationInput{
		Name: "版本交付联动", ReverseName: "接收交付反馈",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.ID, ProjectID: sourceProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular", "node-flow"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.ID, ProjectID: targetProject.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, relation.Revision)
	must(t, err)
	_, err = crossSpace.ListCrossSpaceFlows(ctx, store.CrossSpaceActorForTest(member), target.ID, relation.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	app := installConfigurationTestApp(t, repo, sender, "流程联动权限应用")
	_, err = crossSpace.ListCrossSpaceFlows(ctx, store.CrossSpaceActorForTest(app), target.ID, relation.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	incompleteApp := app
	incompleteApp.InstallationID = ""
	_, err = crossSpace.ListCrossSpaceFlows(ctx, store.CrossSpaceActorForTest(incompleteApp), target.ID, relation.ID)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	state := func(actor store.Principal, spaceID, direction string) store.CrossSpaceFlowDirection {
		t.Helper()
		views, err := crossSpace.ListCrossSpaceFlows(ctx, store.CrossSpaceActorForTest(actor), spaceID, relation.ID)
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
		len(initial.PrerequisiteTargetWorkflows) != 2 || !slices.ContainsFunc(initial.PrerequisiteTargetWorkflows, func(workflow store.CrossSpaceFlowWorkflow) bool {
		return workflow.ID == "hotfix" && len(workflow.Transitions) == 1
	}) {
		t.Fatalf("unguarded target catalog or pre-consent metadata incorrect: %+v", initial)
	}
	grantInput := store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular", "node-flow"}}
	_, err = crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, forward, grantInput)
	requireDomainError(t, err, http.StatusForbidden, "cross_space_flow_side_forbidden")
	granted, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, forward, grantInput)
	must(t, err)
	reverseGrant, err := crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, reverse,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"hotfix"}})
	must(t, err)
	if !granted.Grant.Current || granted.Grant.Revision != 1 || reverseGrant.Grant.Revision != 1 || len(granted.TargetWorkflows) != 0 {
		t.Fatalf("grant sides or revision isolation failed: %+v %+v", granted, reverseGrant)
	}
	checkNodes := func(view store.CrossSpaceFlowDirection, want []store.CrossSpaceFlowItem) {
		t.Helper()
		for _, workflow := range view.SourceWorkflows {
			if workflow.ID == "node-flow" && slices.Equal(workflow.Nodes, want) {
				return
			}
		}
		t.Fatalf("unexpected authorized node metadata: %+v", view.SourceWorkflows)
	}
	checkNodes(state(receiver, target.ID, forward), []store.CrossSpaceFlowItem{{ID: "prepare", Name: "公开准备"}})
	statusRule := store.CrossSpaceFlowRule{Name: "常规交付", Source: store.CrossSpaceFlowSource{Kind: store.CrossSpaceFlowStatusTransition,
		WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"},
		Target: store.CrossSpaceFlowTarget{WorkflowID: "regular", FromStatusID: "open", ToStatusID: "closed"}}
	nodeRule := store.CrossSpaceFlowRule{Name: "公开节点完成", Source: store.CrossSpaceFlowSource{Kind: store.CrossSpaceFlowNodeCompleted,
		WorkflowID: "node-flow", NodeID: "prepare"}, Target: statusRule.Target}
	input := store.CrossSpaceFlowRulesInput{ExpectedGrantRevision: granted.Grant.Revision, Enabled: true}
	invalidRule := nodeRule
	invalidRule.Source.NodeID = "confined-node"
	input.Rules = []store.CrossSpaceFlowRule{invalidRule}
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_flow_rules")
	invalidRule = statusRule
	invalidRule.Target.WorkflowID = "hotfix"
	input.Rules = []store.CrossSpaceFlowRule{invalidRule}
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_flow_rules")
	prerequisite := invalidRule
	prerequisite.Name, prerequisite.Mode = "受限流转前置", store.CrossSpaceFlowPrerequisite
	input.Rules = []store.CrossSpaceFlowRule{statusRule, nodeRule, prerequisite}
	configured, err := crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, forward, input)
	must(t, err)
	senderView := state(sender, source.ID, forward)
	if !configured.Effective || len(configured.Rule.Rules) != 3 || len(senderView.Rule.Rules)+len(senderView.PrerequisiteTargetWorkflows) != 0 ||
		!slices.ContainsFunc(configured.Rule.Rules, func(rule store.CrossSpaceFlowRule) bool {
			return rule.Mode == store.CrossSpaceFlowPrerequisite && rule.Target.WorkflowID == "hotfix"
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
	unchanged, err := crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, forward, input)
	must(t, err)
	if unchanged.Rule.Revision != configured.Rule.Revision {
		t.Fatal("equivalent rule ordering advanced the revision")
	}
	fieldGrant, err := crossSpace.SetCrossSpaceSyncGrant(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, forward,
		store.CrossSpaceSyncGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}, FieldIDs: []string{"evidence"}})
	must(t, err)
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, forward, store.CrossSpaceSyncRuleInput{
		ExpectedGrantRevision: fieldGrant.Grant.Revision, Enabled: true,
		Mappings: []store.CrossSpaceSyncFieldMapping{{SourceFieldID: "evidence", TargetFieldID: "evidence"}},
	})
	must(t, err)
	_, err = crossSpace.ListCrossSpaceFlows(ctx, store.CrossSpaceActorForTest(sender), sourceProject.ID, relation.ID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	from, err := createRecordForTest(repo, ctx, sender, sourceProject.ID, store.CreateRecordInput{TypeID: "bug", Title: "来源缺陷"}, "")
	must(t, err)
	to, err := createRecordForTest(repo, ctx, receiver, targetProject.ID, store.CreateRecordInput{TypeID: "bug", Title: "目标缺陷"}, "")
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(sender), sourceProject.ID, from.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: targetProject.ID, TargetRecordID: to.ID,
	})
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, sender, sourceProject.ID, from.ID, store.UpdateRecordInput{Revision: from.Revision,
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
		draft, err := definitionFixtureDraft(ctx, repo, sender, source.ID)
		must(t, err)
		for _, workflow := range draft.Workflows {
			if workflow.ID == "node-flow" {
				for i := range workflow.NodeFlow.Nodes {
					if workflow.NodeFlow.Nodes[i].ID == nodeID {
						workflow.NodeFlow.Nodes[i].Restricted = restricted
						publishToProject(t, repo, sender, sourceProject, draft)
						return
					}
				}
			}
		}
		t.Fatalf("missing node flow configuration %s", nodeID)
	}
	setNodeRestriction("confined-node", false)
	checkNodes(state(receiver, target.ID, forward), []store.CrossSpaceFlowItem{{ID: "prepare", Name: "公开准备"}})
	setNodeRestriction("prepare", true)
	if stale := state(receiver, target.ID, forward); stale.Grant.Current || stale.Effective || len(stale.SourceWorkflows)+len(stale.Grant.WorkflowIDs)+len(stale.Rule.Rules) != 0 {
		t.Fatalf("obsolete release exposed source metadata or remained actionable: %+v", stale)
	}
	grantInput.ExpectedRevision, grantInput.WorkflowIDs = granted.Grant.Revision, []string{"regular"}
	_, err = crossSpace.SetCrossSpaceFlowGrant(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, forward, grantInput)
	must(t, err)
	if narrowed := state(receiver, target.ID, forward); !narrowed.Grant.Current || narrowed.Effective ||
		len(narrowed.Rule.Rules) != 2 || slices.ContainsFunc(narrowed.Rule.Rules, func(rule store.CrossSpaceFlowRule) bool {
		return rule.Source.WorkflowID != "regular"
	}) {
		t.Fatalf("narrowed grant did not redact old rule while staling its generation: %+v", narrowed)
	}
	_, err = crossSpace.SetCrossSpaceFlowRules(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_flow_grant_revision")
	if independent := state(sender, source.ID, reverse); !independent.Grant.Current || independent.Grant.Revision != reverseGrant.Grant.Revision {
		t.Fatalf("forward rewrite disturbed the reverse grant: %+v", independent)
	}
	fields, err := crossSpace.ListCrossSpaceSync(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID)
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
