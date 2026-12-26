package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordNodeAssigneesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	second := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "fang"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "节点直接指派")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	graph := config.Workflows[0].NodeFlow
	graph.Nodes[0].AssigneeMode, graph.Nodes[0].RoleIDs, graph.Nodes[0].Completion = workitemmodel.NodeAssigneeModeDirect, nil, "all"
	graph.Nodes[1].AssigneeMode = workitemmodel.NodeAssigneeModeRoleScope
	graph.Nodes[1].Completion = "all"
	graph.Nodes[4].AssigneeMode, graph.Nodes[4].RoleIDs, graph.Nodes[4].Restricted = workitemmodel.NodeAssigneeModeDirect, nil, true
	config.Roles[1].Multiple = true
	config.Types[0].VisibilityRules = []configmodel.WorkItemVisibilityRule{{ID: "private-delivery", Name: "私有交付", Match: "all", Participants: true,
		Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"private"`)}},
	}}
	alt := config.Workflows[0]
	alt.ID, alt.Key, alt.Name = "alt-flow", "alt-flow", "替代流程"
	config.Workflows = append(config.Workflows, alt)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, alt.ID)
	release := publishAPITestTemplate(t, world, owner, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "节点指派项目", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []testworld.Actor{first, second} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "双人会签",
		RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": {second.MemberID}}}, "")
	must(t, err)
	read := func(actor testworld.Actor) configmodel.RecordNodeFlow {
		t.Helper()
		result, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID)
		must(t, err)
		return result
	}
	set := func(actor testworld.Actor, nodeID string, revision workitemmodel.RecordNodeRevision, ids ...string) (configmodel.RecordNodeFlow, error) {
		t.Helper()
		return world.WorkItems.SetRecordNodeAssignees(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, nodeID, workitemmodel.SetRecordNodeAssigneesInput{
			Revision: revision, MemberIDs: append([]string{}, ids...),
		})
	}
	setAsOwner := func(nodeID string, ids ...string) configmodel.RecordNodeFlow {
		t.Helper()
		result, err := set(owner, nodeID, nodeAssigneeFixtureRevision(t, world, owner, project.ID, item.ID, nodeID, ""), ids...)
		must(t, err)
		return result
	}
	myWorkContains := func(actor testworld.Actor) bool {
		t.Helper()
		page, err := world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, actor), workitemmodel.MyWorkQuery{})
		must(t, err)
		return slices.ContainsFunc(page.Items, func(work workitemmodel.MyWorkItem) bool {
			return work.Record.ID == item.ID && work.Project.ID == project.ID
		})
	}
	initial := read(owner)
	initialStep := requireNodeState(t, initial, "intake", "active")
	if !initialStep.CanEditAssignees || initialStep.AssigneeMode != workitemmodel.NodeAssigneeModeDirect || len(initialStep.AssigneeIDs) != 0 ||
		!slices.Contains(initialStep.AssignableMemberIDs, first.MemberID) || slices.Contains(initialStep.AssignableMemberIDs, viewer.MemberID) {
		t.Fatalf("unexpected independent owner projection: %+v", initialStep)
	}
	_, err = set(viewer, "intake", initialStep.AssigneeRevision, first.MemberID)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = set(owner, "intake", initialStep.AssigneeRevision, viewer.MemberID)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_node_assignee")
	_, err = set(owner, "quick", mismatchedApplicationNodeRevision, first.MemberID)
	requireDomainError(t, err, http.StatusForbidden, "node_assignees_edit_forbidden")
	_, err = set(owner, "build", requireNodeState(t, initial, "build", "inactive").AssigneeRevision, first.MemberID)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_node_assignee")
	if !requireNodeState(t, initial, "ship", "inactive").CanEditAssignees || requireNodeState(t, read(first), "ship", "inactive").CanEditAssignees {
		t.Fatal("only the project admin should manage restricted assignees without an applicable business-line grant")
	}
	_, err = set(first, "ship", mismatchedApplicationNodeRevision, first.MemberID)
	requireDomainError(t, err, http.StatusForbidden, "node_assignees_edit_forbidden")
	scoped := setAsOwner("build", second.MemberID)
	var assignedRecordID string
	must(t, db.QueryRowContext(ctx, `SELECT record_id FROM record_node_assignees
		WHERE (tenant_id,project_id,record_id,node_id,member_id)=($1,$2,$3,'build',$4)`,
		owner.TenantID, project.ID, item.ID, second.MemberID).Scan(&assignedRecordID))
	if assignedRecordID != item.ID {
		t.Fatalf("node assignment changed the work item identity: %s", assignedRecordID)
	}
	restricted := setAsOwner("ship", first.MemberID)
	if !slices.Equal(requireNodeState(t, restricted, "ship", "inactive").AssigneeIDs, []string{first.MemberID}) {
		t.Fatal("project admin could not assign the restricted node without a business line")
	}
	scopedStep := requireNodeState(t, scoped, "build", "inactive")
	if !slices.Equal(scopedStep.AssignableMemberIDs, []string{second.MemberID}) || myWorkContains(second) {
		t.Fatalf("role scope must restrict choices and future assignments stay out of My Work: %+v", scopedStep)
	}
	assigned := setAsOwner("intake", first.MemberID, second.MemberID)
	if got := requireNodeState(t, assigned, "intake", "active").AssigneeIDs; !slices.Equal(got, []string{second.MemberID, first.MemberID}) {
		t.Fatalf("unexpected direct assignee IDs: %v", got)
	}
	if !myWorkContains(first) || !myWorkContains(second) {
		t.Fatal("active direct node assignments were not shown in My Work")
	}
	plan, err := world.Planning.RecordPlan(ctx, planningActorForAPITest(t, owner), project.ID, item.ID)
	must(t, err)
	if !slices.ContainsFunc(plan.Rows, func(row planningbiz.RecordPlanRow) bool {
		return row.NodeID == "intake" && slices.Equal(row.AssigneeIDs, []string{second.MemberID, first.MemberID})
	}) {
		t.Fatalf("record plan did not project direct node assignments: %+v", plan.Rows)
	}
	_, err = set(owner, "intake", initialStep.AssigneeRevision, first.MemberID)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	unchanged, err := set(owner, "intake", requireNodeState(t, assigned, "intake", "active").AssigneeRevision, second.MemberID, first.MemberID)
	must(t, err)
	if unchanged.Revision != assigned.Revision {
		t.Fatal("identical assignment advanced the record revision")
	}
	var audit, projected int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE o.customer_visible
		AND o.customer_payload->'data' = jsonb_build_object('nodeId','intake','workflowId','delivery-flow'))
		FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.resource_id,a.event_type)=($1,$2,$3,'work_item.node_assignees_changed')
		AND a.details->>'nodeId'='intake' AND a.details->'memberIds'='["chen","zhou"]'::jsonb`,
		owner.TenantID, project.ID, item.ID).Scan(&audit, &projected))
	if audit != 1 || projected != 1 {
		t.Fatalf("expected one internal audit and one redacted event for changed assignment; got %d and %d", audit, projected)
	}
	history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(history.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
		return entry.Type == "work_item.node_assignees_changed" && string(entry.Data) == `{"nodeId":"intake","workflowId":"delivery-flow"}`
	}) {
		t.Fatalf("record history did not redact node owner IDs: %+v", history.Items)
	}
	setEvidence := func(value string) {
		t.Helper()
		_, err := updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, item.ID, workitemtx.UpdateRecordTxInput{
			Revision: read(owner).Revision, Values: map[string]json.RawMessage{"evidence": json.RawMessage(value)},
		})
		must(t, err)
	}
	setEvidence(`"private"`)
	private := read(owner)
	privateStep := requireNodeState(t, private, "intake", "active")
	if slices.Contains(privateStep.AssignableMemberIDs, first.MemberID) || slices.Contains(privateStep.AssigneeIDs, first.MemberID) || myWorkContains(first) {
		t.Fatalf("an editor without record audience access appeared as a node owner or candidate: %+v", privateStep)
	}
	_, err = set(owner, "intake", privateStep.AssigneeRevision, first.MemberID)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_node_assignee")
	setEvidence(`null`)
	assigned = read(owner)

	confirm := func(actor testworld.Actor, flow configmodel.RecordNodeFlow) (configmodel.RecordNodeFlow, error) {
		return world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
			Revision: batchNodeActionFixtureRevision(t, world, actor, project.ID, item.ID, "intake"), Attempt: requireNodeState(t, flow, "intake", "active").Attempt, Action: "confirm",
		})
	}
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: mismatchedApplicationNodeRevision, Attempt: requireNodeState(t, assigned, "intake", "active").Attempt, Action: "confirm",
	})
	requireDomainError(t, err, http.StatusForbidden, "node_assignee_required")
	voted, err := confirm(first, assigned)
	must(t, err)
	if !slices.Equal(requireNodeState(t, voted, "intake", "active").ConfirmedMemberIDs, []string{first.MemberID}) {
		t.Fatal("the first direct owner vote was not recorded")
	}
	setAsOwner("intake", second.MemberID)
	readded := setAsOwner("intake", first.MemberID, second.MemberID)
	if got := requireNodeState(t, readded, "intake", "active").ConfirmedMemberIDs; len(got) != 0 {
		t.Fatalf("removed assignment vote resurfaced on reassign: %v", got)
	}
	_, err = confirm(first, readded)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, first.MemberID, "viewer")
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, first.MemberID, "editor")
	must(t, err)
	if got := requireNodeState(t, read(owner), "intake", "active").ConfirmedMemberIDs; len(got) != 0 {
		t.Fatalf("project write eligibility restoration resurfaced revoked vote: %v", got)
	}

	adopted, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	for _, targetWorkflow := range []string{alt.ID, "delivery-flow"} {
		input := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: adopted.Revision,
			Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: item.ID, ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, item.ID), TargetWorkflowID: targetWorkflow}}}
		preview, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input)
		must(t, err)
		_, err = world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input, preview.PreviewHash)
		must(t, err)
		migrated := read(owner)
		if migrated.WorkflowID != targetWorkflow || len(requireNodeState(t, migrated, "intake", "active").AssigneeIDs) != 0 || myWorkContains(first) {
			t.Fatalf("assignment leaked into migrated pin %s: %+v", targetWorkflow, migrated)
		}
	}

	// A role-scope selection regains eligibility with the same role, but not its old vote.
	updateScope := func(ids ...string) {
		t.Helper()
		_, err := updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, item.ID, workitemtx.UpdateRecordTxInput{
			Revision: read(owner).Revision, RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "developer": ids},
		})
		must(t, err)
	}
	updateScope(first.MemberID, second.MemberID)
	setAsOwner("build", first.MemberID)
	cleared := setAsOwner("build")
	if len(requireNodeState(t, cleared, "build", "inactive").AssigneeIDs) != 0 {
		t.Fatal("empty replacement did not clear the node assignment")
	}
	setAsOwner("build", first.MemberID, second.MemberID)
	intake := setAsOwner("intake", first.MemberID)
	built, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, first), project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, first, project.ID, item.ID, "intake"), Attempt: requireNodeState(t, intake, "intake", "active").Attempt, Action: "confirm",
		Values: map[string]json.RawMessage{"extended": json.RawMessage("false")},
	})
	must(t, err)
	build := requireNodeState(t, built, "build", "active")
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, first), project.ID, item.ID, "build", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, first, project.ID, item.ID, "build"), Attempt: build.Attempt, Action: "confirm",
	})
	must(t, err)
	updateScope(second.MemberID)
	if myWorkContains(first) {
		t.Fatal("role-scope owner who lost their role still appears in My Work")
	}
	updateScope(first.MemberID, second.MemberID)
	if got := requireNodeState(t, read(owner), "build", "active").ConfirmedMemberIDs; len(got) != 0 || !myWorkContains(first) {
		t.Fatalf("role-scope restoration should restore eligibility without the old vote: %v", got)
	}
}
