package crossspace_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceNodeSyncConfigurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	sender := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	receiver := testworld.Actor{TenantID: sender.TenantID, MemberID: "zhou"}
	member := testworld.Actor{TenantID: sender.TenantID, MemberID: "chen"}
	const forward, reverse = crossspacemodel.CrossSpaceSyncSourceToTarget, crossspacemodel.CrossSpaceSyncTargetToSource
	sourceSpace, err := world.Definition.CreateSpace(ctx, definitionActor(sender), "节点同步来源空间")
	must(t, err)
	targetSpace, err := world.Definition.CreateSpace(ctx, definitionActor(receiver), "节点同步接收空间")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(sender), sourceSpace.ID, receiver.MemberID, "member")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(receiver), targetSpace.ID, sender.MemberID, "member")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(receiver), targetSpace.ID, member.MemberID, "member")
	must(t, err)
	origin := projectfixture.NodeFlowDefinition()
	originNodes := origin.Workflows[0].NodeFlow.Nodes
	originNodes[0].AssigneeMode, originNodes[0].RoleIDs = configengine.NodeAssigneeModeDirect, nil
	originNodes[2].Restricted = true
	originNodes[4].Completion, originNodes[4].RoleIDs, originNodes[4].ReturnToNodeIDs = "automatic", nil, nil
	destination := projectfixture.NodeFlowDefinition()
	destinationNodes := destination.Workflows[0].NodeFlow.Nodes
	destinationNodes[0].RoleIDs = []string{"lead", "qa"}
	destinationNodes[1].AssigneeMode, destinationNodes[1].RoleIDs = configengine.NodeAssigneeModeDirect, nil
	sourceProject, err := createConfiguredProject(ctx, world.Definition, sender, configmodel.CreateProjectInput{Name: "节点同步来源项目", SpaceID: sourceSpace.ID}, origin)
	must(t, err)
	targetProject, err := createConfiguredProject(ctx, world.Definition, receiver, configmodel.CreateProjectInput{Name: "节点同步接收项目", SpaceID: targetSpace.ID}, destination)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(receiver), targetProject.ID, sender.MemberID, "viewer")
	must(t, err)
	// The first project configuration is also its first definition revision.
	sourceConfig, err := world.Definition.Config(ctx, definitionActor(sender), sourceProject.ID)
	must(t, err)
	targetConfig, err := world.Definition.Config(ctx, definitionActor(receiver), targetProject.ID)
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sender), sourceSpace.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "交付节点同步", ReverseName: "接收节点更新",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: sourceSpace.ID, ProjectID: sourceProject.ID, TypeID: "delivery", WorkflowIDs: []string{"delivery-flow"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: targetSpace.ID, ProjectID: targetProject.ID, TypeID: "delivery", WorkflowIDs: []string{"delivery-flow"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	must(t, world.Definition.RemoveSpaceMember(ctx, definitionActor(sender), sourceSpace.ID, receiver.MemberID))
	must(t, world.Definition.RemoveSpaceMember(ctx, definitionActor(receiver), targetSpace.ID, sender.MemberID))

	node := func(id string) crossspacemodel.CrossSpaceNodeSyncNodeRef {
		return crossspacemodel.CrossSpaceNodeSyncNodeRef{WorkflowID: "delivery-flow", NodeID: id}
	}
	grantNode := func(id string, includeSchedule bool) crossspacemodel.CrossSpaceNodeSyncGrantNode {
		return crossspacemodel.CrossSpaceNodeSyncGrantNode{CrossSpaceNodeSyncNodeRef: node(id), IncludeSchedule: includeSchedule}
	}
	state := func(actor testworld.Actor, spaceID, direction string) crossspacemodel.CrossSpaceNodeSyncDirection {
		t.Helper()
		views, err := crossSpace.ListCrossSpaceNodeSync(ctx, crossSpaceActor(actor), spaceID, relation.ID)
		must(t, err)
		if len(views) != 2 || views[0].Direction != forward || views[1].Direction != reverse {
			t.Fatalf("expected both independently scoped directions: %+v", views)
		}
		if direction == forward {
			return views[0]
		}
		return views[1]
	}
	assertNodeIDs := func(nodes []crossspacemodel.CrossSpaceNodeSyncCatalogNode, want ...string) {
		t.Helper()
		var ids []string
		for _, item := range nodes {
			if item.WorkflowID != "delivery-flow" || item.WorkflowName == "" || item.NodeName == "" {
				t.Fatalf("unexpected node metadata: %+v", item)
			}
			ids = append(ids, item.NodeID)
		}
		slices.Sort(ids)
		if !slices.Equal(ids, want) {
			t.Fatalf("node choices = %v, want %v", ids, want)
		}
	}
	_, err = crossSpace.ListCrossSpaceNodeSync(ctx, crossSpaceActor(member), targetSpace.ID, relation.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	app := installConfigurationTestApp(t, world, sender, "节点联动权限应用")
	_, err = crossSpace.ListCrossSpaceNodeSync(ctx, crossSpaceActor(app), targetSpace.ID, relation.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	initial := state(receiver, targetSpace.ID, forward)
	if len(initial.SourceNodes)+len(initial.Grant.Nodes)+len(initial.Rule.Rules) != 0 || initial.Effective {
		t.Fatalf("initial target view exposed ungranted nodes: %+v", initial)
	}
	assertNodeIDs(initial.TargetNodes, "build", "intake", "quick", "ship", "verify")
	originView := state(sender, sourceSpace.ID, forward)
	assertNodeIDs(originView.SourceNodes, "build", "intake", "quick")
	if initial.DefinitionRevision != targetConfig.Revision || originView.DefinitionRevision != sourceConfig.Revision {
		t.Fatalf("definition revision must describe the viewer's local endpoint: sender=%+v receiver=%+v", originView, initial)
	}
	publishCrossSpaceTestModule(t, world, sender, sourceProject, "delivery")
	publishCrossSpaceTestModule(t, world, receiver, targetProject, "delivery")
	if sourceView, targetView := state(sender, sourceSpace.ID, forward), state(receiver, targetSpace.ID, forward); sourceView.DefinitionRevision != originView.DefinitionRevision || targetView.DefinitionRevision != initial.DefinitionRevision {
		t.Fatalf("editing modules changed definition revisions: sender=%+v receiver=%+v", sourceView, targetView)
	}
	grant := crossspacemodel.CrossSpaceNodeSyncGrantInput{Enabled: true, ExpectedDefinitionRevision: sourceConfig.Revision, Nodes: []crossspacemodel.CrossSpaceNodeSyncGrantNode{
		grantNode("intake", false), grantNode("build", true),
	}}
	_, err = crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, grant)
	requireDomainError(t, err, http.StatusForbidden, "cross_space_node_sync_side_forbidden")
	_, err = crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(sender), sourceSpace.ID, relation.ID, forward, crossspacemodel.CrossSpaceNodeSyncGrantInput{
		Enabled: true, ExpectedDefinitionRevision: sourceConfig.Revision, Nodes: []crossspacemodel.CrossSpaceNodeSyncGrantNode{grantNode("verify", false)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_node_sync_grant")
	granted, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(sender), sourceSpace.ID, relation.ID, forward, grant)
	must(t, err)
	if granted.Grant.Revision != 1 || !granted.Grant.Current || len(granted.TargetNodes) != 0 {
		t.Fatalf("unexpected source grant state: %+v", granted)
	}
	incoming := state(receiver, targetSpace.ID, forward)
	assertNodeIDs(incoming.SourceNodes, "build", "intake")
	if incoming.SourceSpaceID != sourceSpace.ID || incoming.TargetSpaceID != targetSpace.ID || len(incoming.Grant.Nodes) != 2 ||
		!slices.Contains(incoming.Grant.Nodes, grantNode("intake", false)) || !slices.Contains(incoming.Grant.Nodes, grantNode("build", true)) {
		t.Fatalf("direction or per-node schedule consent lost: %+v", incoming)
	}
	reverseGrant, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, reverse,
		crossspacemodel.CrossSpaceNodeSyncGrantInput{Enabled: true, ExpectedDefinitionRevision: targetConfig.Revision,
			Nodes: []crossspacemodel.CrossSpaceNodeSyncGrantNode{grantNode("quick", false)}})
	must(t, err)
	grant.ExpectedRevision = granted.Grant.Revision
	slices.Reverse(grant.Nodes)
	unchangedGrant, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(sender), sourceSpace.ID, relation.ID, forward, grant)
	must(t, err)
	if unchangedGrant.Grant.Revision != granted.Grant.Revision {
		t.Fatal("node order advanced the grant revision")
	}

	onlyPeople := crossspacemodel.CrossSpaceNodeSyncRule{Name: "接收节点负责人", Mode: crossspacemodel.CrossSpaceNodeSyncAssignees,
		Source: node("intake"), Target: node("intake"), TargetRoleID: "qa"}
	withSchedule := crossspacemodel.CrossSpaceNodeSyncRule{Name: "接收负责人及排期", Mode: crossspacemodel.CrossSpaceNodeSyncAssigneesAndSchedule,
		Source: node("build"), Target: node("build")}
	input := crossspacemodel.CrossSpaceNodeSyncRulesInput{ExpectedGrantRevision: granted.Grant.Revision,
		ExpectedDefinitionRevision: targetConfig.Revision, Enabled: true}
	input.Rules = []crossspacemodel.CrossSpaceNodeSyncRule{onlyPeople}
	_, err = crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(sender), sourceSpace.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusForbidden, "cross_space_node_sync_side_forbidden")
	for _, bad := range []struct {
		name   string
		change func(*crossspacemodel.CrossSpaceNodeSyncRule)
	}{
		{"schedule not granted", func(rule *crossspacemodel.CrossSpaceNodeSyncRule) {
			rule.Mode = crossspacemodel.CrossSpaceNodeSyncAssigneesAndSchedule
		}},
		{"ungranted source", func(rule *crossspacemodel.CrossSpaceNodeSyncRule) { rule.Source = node("quick") }},
		{"unknown target role", func(rule *crossspacemodel.CrossSpaceNodeSyncRule) { rule.TargetRoleID = "developer" }},
		{"missing target role", func(rule *crossspacemodel.CrossSpaceNodeSyncRule) { rule.TargetRoleID = "" }},
		{"role on independently assigned node", func(rule *crossspacemodel.CrossSpaceNodeSyncRule) { rule.Target = node("build") }},
	} {
		t.Run(bad.name, func(t *testing.T) {
			rule := onlyPeople
			bad.change(&rule)
			badInput := input
			badInput.Rules = []crossspacemodel.CrossSpaceNodeSyncRule{rule}
			_, err := crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, badInput)
			requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_node_sync_rules")
		})
	}
	input.Rules = []crossspacemodel.CrossSpaceNodeSyncRule{onlyPeople, withSchedule}
	configured, err := crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, input)
	must(t, err)
	if !configured.Effective || configured.Rule.Revision != 1 || configured.Rule.GrantRevision != granted.Grant.Revision || len(configured.Rule.Rules) != 2 {
		t.Fatalf("enabled rules missing or ineffective: %+v", configured)
	}
	for _, saved := range configured.Rule.Rules {
		ruleID, err := uuid.Parse(saved.ID)
		must(t, err)
		if ruleID.Version() != 7 {
			t.Fatalf("unexpected node sync rule system ID: %s", ruleID)
		}
		if saved.Mode == onlyPeople.Mode && saved.TargetRoleID != onlyPeople.TargetRoleID {
			t.Fatalf("selected target role omitted: %+v", saved)
		}
	}
	sourceView := state(sender, sourceSpace.ID, forward)
	if len(sourceView.TargetNodes)+len(sourceView.Rule.Rules) != 0 {
		t.Fatalf("receiving rule leaked to the source: %+v", sourceView)
	}
	_, err = crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_node_sync_rule_revision")
	input.ExpectedRevision, input.Rules = configured.Rule.Revision, slices.Clone(configured.Rule.Rules)
	slices.Reverse(input.Rules)
	unchangedRule, err := crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, input)
	must(t, err)
	if unchangedRule.Rule.Revision != configured.Rule.Revision {
		t.Fatal("rule order advanced the rule revision")
	}
	downgrade := grant
	downgrade.Nodes = slices.Clone(grant.Nodes)
	for i := range downgrade.Nodes {
		downgrade.Nodes[i].IncludeSchedule = false
	}
	downgraded, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(sender), sourceSpace.ID, relation.ID, forward, downgrade)
	must(t, err)
	if read := state(receiver, targetSpace.ID, forward); read.Effective || !read.Grant.Current ||
		read.Rule.Revision != configured.Rule.Revision || !reflect.DeepEqual(read.Rule.Rules, configured.Rule.Rules) {
		t.Fatalf("schedule downgrade did not retain the approved-node mapping as an ineffective draft: %+v", read)
	}
	resubmit := input
	resubmit.ExpectedGrantRevision = downgraded.Grant.Revision
	_, err = crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, resubmit)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_node_sync_rules")
	revoked, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(sender), sourceSpace.ID, relation.ID, forward,
		crossspacemodel.CrossSpaceNodeSyncGrantInput{ExpectedRevision: downgraded.Grant.Revision})
	must(t, err)
	if read := state(receiver, targetSpace.ID, forward); read.Effective || read.Grant.Current ||
		len(read.SourceNodes)+len(read.Grant.Nodes)+len(read.Rule.Rules) != 0 {
		t.Fatalf("revocation did not hide source metadata and old rules: %+v", read)
	}
	if independent := state(sender, sourceSpace.ID, reverse); !independent.Grant.Current || independent.Grant.Revision != reverseGrant.Grant.Revision {
		t.Fatalf("forward revocation altered reverse consent: %+v", independent)
	}
	grant.ExpectedRevision = revoked.Grant.Revision
	regranted, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(sender), sourceSpace.ID, relation.ID, forward, grant)
	must(t, err)
	if read := state(receiver, targetSpace.ID, forward); read.Effective || !read.Grant.Current || read.Rule.Revision != configured.Rule.Revision {
		t.Fatalf("renewed consent did not require receiver re-confirmation: %+v", read)
	}
	_, err = crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_node_sync_grant_revision")
	input.ExpectedGrantRevision, input.Rules = regranted.Grant.Revision, nil
	confirmed, err := crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, input)
	must(t, err)
	if !confirmed.Effective || confirmed.Rule.GrantRevision != regranted.Grant.Revision || !reflect.DeepEqual(confirmed.Rule.Rules, configured.Rule.Rules) {
		t.Fatalf("reconfirming consent lost existing rule IDs or mappings: %+v", confirmed)
	}

	draft := readProjectDefinition(t, world, sender, sourceProject.ID)
	draft.Workflows[0].NodeFlow.Nodes[0].Name = "受理源单"
	_, err = publishProjectDefinition(ctx, world.Definition, sender, sourceProject.ID, draft)
	must(t, err)
	if renamed := state(receiver, targetSpace.ID, forward); !renamed.Effective || !renamed.Grant.Current {
		t.Fatalf("non-structural node rename invalidated consent: %+v", renamed)
	}
	grant.ExpectedRevision = regranted.Grant.Revision
	_, err = crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(sender), sourceSpace.ID, relation.ID, forward, grant)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_node_sync_definition_revision")
	draft = readProjectDefinition(t, world, receiver, targetProject.ID)
	for i := range draft.Roles {
		if draft.Roles[i].ID == "qa" {
			draft.Roles[i].Multiple = false
		}
	}
	updatedTargetRelease, err := publishProjectDefinition(ctx, world.Definition, receiver, targetProject.ID, draft)
	must(t, err)
	if revised := state(receiver, targetSpace.ID, forward); revised.Effective || !revised.Grant.Current || len(revised.Rule.Rules) != 2 {
		t.Fatalf("target role cardinality changed without requiring a new receiver decision: %+v", revised)
	}
	input.ExpectedRevision = confirmed.Rule.Revision
	_, err = crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_node_sync_definition_revision")
	input.ExpectedDefinitionRevision = updatedTargetRelease.Revision
	_, err = crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_node_sync_rules")
	input.Rules = slices.Clone(confirmed.Rule.Rules)
	repinned, err := crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward, input)
	must(t, err)
	if !repinned.Effective || repinned.Rule.Revision != confirmed.Rule.Revision+1 || len(repinned.Rule.Rules) != len(confirmed.Rule.Rules) {
		t.Fatalf("explicit receiver confirmation did not pin the revised role: %+v", repinned)
	}
	for _, saved := range confirmed.Rule.Rules {
		if !slices.ContainsFunc(repinned.Rule.Rules, func(next crossspacemodel.CrossSpaceNodeSyncRule) bool {
			return next.ID == saved.ID && next.TargetRoleID == saved.TargetRoleID
		}) {
			t.Fatalf("re-pinning changed rule identity or target: %+v", repinned.Rule.Rules)
		}
	}
	draft = readProjectDefinition(t, world, receiver, targetProject.ID)
	draft.Workflows[0].NodeFlow.Nodes[0].RoleIDs = []string{"lead"}
	draft.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	_, err = publishProjectDefinition(ctx, world.Definition, receiver, targetProject.ID, draft)
	must(t, err)
	changedTarget := state(receiver, targetSpace.ID, forward)
	if changedTarget.Effective || !changedTarget.Grant.Current {
		t.Fatalf("obsolete target rules stayed effective or invalidated source consent: %+v", changedTarget)
	}
	draft = readProjectDefinition(t, world, sender, sourceProject.ID)
	draft.Workflows[0].NodeFlow.Nodes[1].AssigneeMode = configengine.NodeAssigneeModeDirect
	draft.Workflows[0].NodeFlow.Nodes[1].RoleIDs = nil
	updatedOriginRelease, err := publishProjectDefinition(ctx, world.Definition, sender, sourceProject.ID, draft)
	must(t, err)
	if revised := state(receiver, targetSpace.ID, forward); revised.Grant.Current || revised.Effective ||
		len(revised.SourceNodes)+len(revised.Rule.Rules) != 0 {
		t.Fatalf("same-ID source assignment mode change retained old consent: %+v", revised)
	}
	assertNodeIDs(state(sender, sourceSpace.ID, forward).SourceNodes, "build", "intake", "quick")
	grant.ExpectedRevision = regranted.Grant.Revision
	grant.ExpectedDefinitionRevision = updatedOriginRelease.Revision
	revisedGrant, err := crossSpace.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceActor(sender), sourceSpace.ID, relation.ID, forward, grant)
	must(t, err)
	if !revisedGrant.Grant.Current || revisedGrant.Grant.Revision != regranted.Grant.Revision+1 {
		t.Fatalf("new source grant did not pin the revised mode: %+v", revisedGrant)
	}
	draft = readProjectDefinition(t, world, sender, sourceProject.ID)
	draft.Types[0].Disabled = true
	_, err = publishProjectDefinition(ctx, world.Definition, sender, sourceProject.ID, draft)
	must(t, err)
	if disabled := state(receiver, targetSpace.ID, forward); disabled.Effective || disabled.Grant.Current ||
		len(disabled.SourceNodes)+len(disabled.Grant.Nodes)+len(disabled.Rule.Rules) != 0 {
		t.Fatalf("disabled origin type exposed obsolete node consent: %+v", disabled)
	}
	_, err = crossSpace.SetCrossSpaceNodeSyncRules(ctx, crossSpaceActor(receiver), targetSpace.ID, relation.ID, forward,
		crossspacemodel.CrossSpaceNodeSyncRulesInput{ExpectedRevision: repinned.Rule.Revision})
	must(t, err)

	var audited, unsafe, outbox, jobs int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (
		WHERE details ?| ARRAY['nodes','rules','sourceNodes','targetNodes','workflowId','nodeId','targetRoleId','includeSchedule','mode'])
		FROM audit_events WHERE tenant_id=$1 AND details->>'relationId'=$2
		AND event_type IN ('project.cross_space_node_sync_grant_updated','project.cross_space_node_sync_rules_updated')`,
		sender.TenantID, relation.ID).Scan(&audited, &unsafe))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE customer_visible)
		FROM event_outbox WHERE tenant_id=$1 AND event_type LIKE 'project.cross_space_node_sync_%'`,
		sender.TenantID).Scan(&outbox))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM cross_space_sync_jobs WHERE tenant_id=$1 AND relation_id=$2`,
		sender.TenantID, relation.ID).Scan(&jobs))
	if audited != 20 || unsafe != 0 || outbox != 0 || jobs != 0 {
		t.Fatalf("expected scoped private configuration audit without execution jobs, got audit=%d unsafe=%d outbox=%d jobs=%d", audited, unsafe, outbox, jobs)
	}
}
