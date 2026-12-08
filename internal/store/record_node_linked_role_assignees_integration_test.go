package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestRecordNodeLinkedRoleAssigneesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	lead := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	developer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "节点联动角色")
	must(t, err)

	config := nodeFlowConfiguration()
	config.Roles[1].Multiple = true
	config.Types[0].RoleAppearancePolicies = map[string]store.RoleAppearancePolicy{
		"developer": {Mode: "always", AllowOverride: true},
	}
	config.Types[0].VisibilityRules = []store.WorkItemVisibilityRule{{
		ID: "private", Name: "限参与人", Match: "all", Participants: true,
		Conditions: []store.WorkItemVisibilityCondition{{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"private"`)}},
	}}
	graph := config.Workflows[0].NodeFlow
	graph.Nodes[0].RoleIDs = []string{"lead", "developer"}
	graph.Nodes[0].Completion = "all"
	graph.Nodes[1].AssigneeMode = store.NodeAssigneeModeRoleScope
	graph.Nodes[1].AssigneeDefaults = &store.NodeAssigneeDefaults{
		Mode:     store.NodeAssigneeDefaultsFirstMatch,
		Fallback: &store.NodeAssigneeDefaultSource{RoleIDs: []string{"developer"}},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "写回联动角色", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{lead, developer} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "按节点指定角色",
		RoleAssignments: map[string][]string{"lead": {lead.MemberID}, "qa": {viewer.MemberID}},
	}, "")
	must(t, err)
	readFlow := func(actor store.Principal) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, actor, project.ID, item.ID)
		must(t, err)
		return flow
	}
	set := func(actor store.Principal, nodeID, roleID string, revision store.RecordNodeRevision, ids ...string) (store.RecordNodeFlow, error) {
		t.Helper()
		return setWorkItemNodeAssignees(repo, ctx, actor, project.ID, item.ID, nodeID, store.SetRecordNodeAssigneesInput{
			Revision: revision, RoleID: roleID, MemberIDs: append([]string{}, ids...),
		})
	}
	assertIntake := func(flow store.RecordNodeFlow, expected ...string) {
		t.Helper()
		assignees := requireNodeState(t, flow, "intake", "active").AssigneeIDs
		slices.Sort(expected)
		if !slices.Equal(assignees, expected) {
			t.Fatalf("intake assignees = %v, want %v", assignees, expected)
		}
	}
	inMyWork := func(actor store.Principal) bool {
		t.Helper()
		page, err := readWorkItemMyWork(repo, ctx, actor, store.MyWorkQuery{})
		must(t, err)
		return slices.ContainsFunc(page.Items, func(work store.MyWorkItem) bool {
			return work.Record.ID == item.ID && work.Project.ID == project.ID
		})
	}

	initial := readFlow(admin)
	start := requireNodeState(t, initial, "intake", "active")
	if !start.CanEditAssignees || len(start.EditableAssigneeRoleIDs) != 2 ||
		!slices.Contains(start.EditableAssigneeRoleIDs, "lead") || !slices.Contains(start.EditableAssigneeRoleIDs, "developer") ||
		!slices.Contains(start.AssignableMemberIDs, developer.MemberID) || slices.Contains(start.AssignableMemberIDs, viewer.MemberID) {
		t.Fatalf("unexpected admin role edit projection: %+v", start)
	}
	assertIntake(initial, lead.MemberID)
	for _, actor := range []store.Principal{lead, viewer} {
		node := requireNodeState(t, readFlow(actor), "intake", "active")
		if node.CanEditAssignees || len(node.EditableAssigneeRoleIDs) != 0 {
			t.Fatalf("non-admin received write controls: %+v", node)
		}
		_, err = set(actor, "intake", "developer", start.LinkedRoleRevisions["developer"], developer.MemberID)
		requireStatus(t, err, http.StatusForbidden)
	}
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite,
		store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage}
	credential := installLinkTestApplication(t, repo, admin, project, "节点联动的应用身份", "editor", scopes)
	application := issueEventTestPrincipal(t, repo, credential, scopes)
	_, err = repo.RecordNodeFlow(ctx, application, project.ID, item.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = set(application, "intake", "developer", start.LinkedRoleRevisions["developer"], developer.MemberID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(application), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{"work_item.roles_changed"},
	})
	must(t, err)
	_, err = set(admin, "intake", "", unrelatedNodeFixtureRevision, developer.MemberID)
	requireDomainError(t, err, http.StatusForbidden, "node_assignees_edit_forbidden")
	_, err = set(admin, "intake", "qa", unrelatedNodeFixtureRevision, developer.MemberID)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_linked_node_role")
	_, err = set(admin, "build", "developer", unrelatedNodeFixtureRevision, developer.MemberID)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_linked_node_role")
	_, err = set(admin, "intake", "lead", start.LinkedRoleRevisions["lead"], lead.MemberID, developer.MemberID)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_cardinality")
	_, err = set(admin, "intake", "developer", start.LinkedRoleRevisions["developer"], viewer.MemberID)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_node_assignee")
	if readFlow(admin).Revision != initial.Revision {
		t.Fatal("a rejected role edit advanced the work item revision")
	}
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, viewer.MemberID, false)
	must(t, err)

	assigned, err := set(admin, "intake", "developer", start.LinkedRoleRevisions["developer"], admin.MemberID, developer.MemberID)
	must(t, err)
	if assigned.Revision != initial.Revision+1 {
		t.Fatalf("linked-role change used the wrong work item revision: %d -> %d", initial.Revision, assigned.Revision)
	}
	assertIntake(assigned, admin.MemberID, developer.MemberID, lead.MemberID)
	if got := requireNodeState(t, assigned, "build", "inactive").AssigneeIDs; len(got) != 2 ||
		!slices.Contains(got, admin.MemberID) || !slices.Contains(got, developer.MemberID) {
		t.Fatalf("the role change did not fill the dependent empty role-scoped node: %v", got)
	}
	var retained bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_role_assignments
		WHERE (tenant_id,project_id,record_id,role_id,member_id)=($1,$2,$3,'qa',$4))`,
		admin.TenantID, project.ID, item.ID, viewer.MemberID).Scan(&retained))
	if !retained {
		t.Fatal("changing a linked role removed the unrelated historical role assignment")
	}
	plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, item.ID)
	must(t, err)
	if !slices.ContainsFunc(plan.Rows, func(row store.RecordPlanRow) bool {
		return row.NodeID == "intake" && len(row.AssigneeIDs) == 3 &&
			slices.Contains(row.AssigneeIDs, developer.MemberID) && slices.Contains(row.AssigneeIDs, lead.MemberID)
	}) || !inMyWork(developer) || !inMyWork(lead) {
		t.Fatalf("plan or My Work did not show the linked node owners: %+v", plan.Rows)
	}
	_, err = set(admin, "intake", "developer", start.LinkedRoleRevisions["developer"], developer.MemberID)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	noOp, err := set(admin, "intake", "developer", requireNodeState(t, assigned, "intake", "active").LinkedRoleRevisions["developer"], developer.MemberID, admin.MemberID)
	must(t, err)
	if noOp.Revision != assigned.Revision {
		t.Fatal("same role members in a different order advanced the revision")
	}

	voted, err := repo.ActOnRecordNode(ctx, developer, project.ID, item.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, developer, project.ID, item.ID, "intake"), Attempt: start.Attempt, Action: "confirm",
	})
	must(t, err)
	if !slices.Equal(requireNodeState(t, voted, "intake", "active").ConfirmedMemberIDs, []string{developer.MemberID}) {
		t.Fatal("eligible member did not record a confirmation")
	}
	replaced, err := set(admin, "intake", "developer", nodeAssigneeFixtureRevision(t, repo, admin, project.ID, item.ID, "intake", "developer"), admin.MemberID)
	must(t, err)
	assertIntake(replaced, admin.MemberID, lead.MemberID)
	if replaced.Revision != voted.Revision+1 ||
		len(requireNodeState(t, replaced, "intake", "active").ConfirmedMemberIDs) != 0 || inMyWork(developer) {
		t.Fatalf("removing the role member did not revoke their vote and My Work assignment: %+v", replaced)
	}
	var targeted, refill, revoked, independent int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE a.event_type='work_item.roles_changed' AND a.resource_revision=$4
			AND a.details='{"roleIds":["developer"]}'::jsonb
			AND o.customer_payload->'data'='{"roleIds":["developer"]}'::jsonb),
		count(*) FILTER (WHERE a.event_type='work_item.node_assignees_changed' AND a.resource_revision=$4
			AND a.details->>'nodeId'='build'),
		count(*) FILTER (WHERE a.event_type='work_item.node_confirmations_revoked' AND a.resource_revision=$5),
		(SELECT count(*) FROM record_node_assignees n
			WHERE (n.tenant_id,n.project_id,n.record_id,n.node_id)=($1,$2,$3,'intake'))
		FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE (a.tenant_id,a.project_id,a.resource_id)=($1,$2,$3::uuid::text)`,
		admin.TenantID, project.ID, item.ID, assigned.Revision, replaced.Revision).Scan(&targeted, &refill, &revoked, &independent))
	if targeted != 1 || refill != 1 || revoked != 1 || independent != 0 {
		t.Fatalf("expected scoped role audit, dependent refill, vote revocation and no independent intake rows, got %d/%d/%d/%d",
			targeted, refill, revoked, independent)
	}

	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Workflows[0].NodeFlow.Nodes[0].RoleIDs = []string{"qa", "developer"}
	newRelease := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	currentConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, currentConfig.Revision, newRelease.Revision)
	must(t, err)
	_, err = set(admin, "intake", "qa", unrelatedNodeFixtureRevision, admin.MemberID)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_linked_node_role")
	cleared, err := set(admin, "intake", "lead", nodeAssigneeFixtureRevision(t, repo, admin, project.ID, item.ID, "intake", "lead"))
	must(t, err)
	assertIntake(cleared, admin.MemberID)
	latest, err := readWorkItemRecord(repo, ctx, admin, project.ID, item.ID)
	must(t, err)
	if len(latest.RoleAssignments["lead"]) != 0 || !slices.Equal(latest.RoleAssignments["developer"], []string{admin.MemberID}) {
		t.Fatalf("clearing one role altered another role on the old pin: %+v", latest.RoleAssignments)
	}

	inactive, err := updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{
		Revision: cleared.Revision, RoleAppearanceOverrides: map[string]bool{"developer": false},
	})
	must(t, err)
	if got := requireNodeState(t, readFlow(admin), "intake", "active").EditableAssigneeRoleIDs; !slices.Equal(got, []string{"lead"}) {
		t.Fatalf("inactive role stayed editable: %v", got)
	}
	_, err = set(admin, "intake", "developer", unrelatedNodeFixtureRevision, admin.MemberID)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_linked_node_role")
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, item.ID, store.UpdateRecordInput{
		Revision: inactive.Revision, RoleAppearanceOverrides: map[string]bool{"developer": true},
	})
	must(t, err)
	leadAssigned, err := set(admin, "intake", "lead", nodeAssigneeFixtureRevision(t, repo, admin, project.ID, item.ID, "intake", "lead"), lead.MemberID)
	must(t, err)
	_, err = set(admin, "intake", "developer", requireNodeState(t, leadAssigned, "intake", "active").LinkedRoleRevisions["developer"], lead.MemberID)
	must(t, err)
	complete, err := repo.ActOnRecordNode(ctx, lead, project.ID, item.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, lead, project.ID, item.ID, "intake"), Attempt: start.Attempt, Action: "confirm",
		Values: map[string]json.RawMessage{"extended": json.RawMessage(`false`)},
	})
	must(t, err)
	if requireNodeState(t, complete, "intake", "completed").CanEditAssignees {
		t.Fatal("completed linked node still projects edit authority")
	}
	_, err = set(admin, "intake", "lead", unrelatedNodeFixtureRevision, admin.MemberID)
	requireDomainError(t, err, http.StatusForbidden, "node_assignees_edit_forbidden")

	private, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "内部节点联动",
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"private"`)},
	}, "")
	must(t, err)
	_, err = setWorkItemNodeAssignees(repo, ctx, admin, project.ID, private.ID, "intake", store.SetRecordNodeAssigneesInput{
		Revision: nodeAssigneeFixtureRevision(t, repo, admin, project.ID, private.ID, "intake", "qa"), RoleID: "qa", MemberIDs: []string{lead.MemberID},
	})
	must(t, err)
	var assignedEventID, legacyEventID string
	must(t, db.QueryRowContext(ctx, `SELECT event_id::text FROM event_outbox
		WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.roles_changed'
			AND payload #>> '{resource,id}'=$3 AND (payload #>> '{resource,revision}')::bigint=$4`,
		admin.TenantID, project.ID, item.ID, assigned.Revision).Scan(&assignedEventID))
	// The public feed uses the event ID and omits the internal record revision.
	var markedEvents int
	must(t, db.QueryRowContext(ctx, `WITH marked AS (
		UPDATE event_outbox SET customer_visible=true, customer_payload=NULL
		WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.roles_changed'
			AND payload #>> '{resource,id}'=$3 AND (payload #>> '{resource,revision}')::bigint=$4
		RETURNING event_id::text
	) SELECT count(*), COALESCE(min(event_id), '') FROM marked`,
		admin.TenantID, project.ID, item.ID, cleared.Revision).Scan(&markedEvents, &legacyEventID))
	if markedEvents != 1 {
		t.Fatalf("expected one role event without a customer snapshot, marked %d", markedEvents)
	}
	events, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(application), subscription.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	var foundScopedEvent bool
	for _, event := range events.Items {
		if event.Resource.ID != item.ID {
			t.Fatalf("application received a role event for an inaccessible work item: %+v", event)
		}
		if event.ID == legacyEventID {
			t.Fatalf("an application received a historical role event without a customer snapshot: %+v", event)
		}
		if event.Resource.Revision != 0 {
			t.Fatalf("customer role event included the internal record revision: %+v", event)
		}
		if event.ID == assignedEventID {
			foundScopedEvent = event.Type == "work_item.roles_changed" && len(event.Data) == 1 &&
				string(event.Data["roleIds"]) == `["developer"]`
		}
	}
	if !foundScopedEvent {
		t.Fatal("application did not receive the role IDs for the public assignment event")
	}
}
