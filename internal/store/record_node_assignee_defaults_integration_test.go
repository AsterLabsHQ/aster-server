package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordNodeAssigneeDefaultsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.NewTestAutomationStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "节点默认人员")
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: []store.BusinessLineDefinition{
		{ID: "shipping-id", RoutingKey: "shipping", Name: "交付线", Active: true},
	}})
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types[0].IsTask = true
	config.Types[0].BusinessLineForm = &store.ProjectBusinessLineForm{CreateMode: "optional"}
	config.Types[0].RoleDefaultRules = []store.RoleDefaultRule{{ID: "qa-default", RoleID: "qa", BindingKey: "qa"}}
	config.Types[0].VisibilityRules = []store.WorkItemVisibilityRule{{ID: "private", Name: "私有交付", Match: "all", Participants: true,
		Conditions: []store.WorkItemVisibilityCondition{{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"private"`)}},
	}}
	rules := []store.NodeAssigneeDefaultRule{
		{ID: "extended", BindingKey: "extended", Conditions: []store.ProjectFormCondition{{FieldID: "extended", Equals: json.RawMessage(`true`)}}},
		{ID: "shipping", BusinessLineKey: "shipping", BindingKey: "shipping"},
	}
	graph := config.Workflows[0].NodeFlow
	for i, mode := range []string{store.NodeAssigneeDefaultsFirstMatch, store.NodeAssigneeDefaultsUnion} {
		node := &graph.Nodes[i]
		node.AssigneeMode, node.RoleIDs = store.NodeAssigneeModeDirect, nil
		node.AssigneeDefaults = &store.NodeAssigneeDefaults{Mode: mode, Rules: slices.Clone(rules), Fallback: &store.NodeAssigneeDefaultSource{BindingKey: "normal"}}
	}
	graph.Nodes[2].AssigneeMode = store.NodeAssigneeModeRoleScope
	graph.Nodes[2].AssigneeDefaults = &store.NodeAssigneeDefaults{Mode: store.NodeAssigneeDefaultsFirstMatch, Fallback: &store.NodeAssigneeDefaultSource{RoleIDs: []string{"qa"}}}
	graph.Nodes[3].AssigneeMode, graph.Nodes[3].RoleIDs = store.NodeAssigneeModeDirect, nil
	graph.Nodes[3].AssigneeDefaults = &store.NodeAssigneeDefaults{Mode: store.NodeAssigneeDefaultsFirstMatch,
		Rules:    []store.NodeAssigneeDefaultRule{{ID: "empty", BusinessLineKey: "shipping", BindingKey: "empty"}},
		Fallback: &store.NodeAssigneeDefaultSource{BindingKey: "normal"},
	}
	graph.Nodes[4].AssigneeMode, graph.Nodes[4].RoleIDs = store.NodeAssigneeModeDirect, nil
	graph.Nodes[4].AssigneeDefaults = &store.NodeAssigneeDefaults{Mode: store.NodeAssigneeDefaultsFirstMatch, Fallback: &store.NodeAssigneeDefaultSource{BindingKey: "normal"}}
	release := publishDefinitionFixture(t, repo, owner, space.ID, config)
	projectInput := definitionProjectInput(t, repo, owner, "默认负责人项目", space.ID, release.Revision)
	preview, err := previewProjectInOwnSpace(repo, ctx, owner, projectInput)
	must(t, err)
	routing := preview.Dependencies.BusinessLineRouting
	if !preview.CanCreate || routing == nil || len(routing.Bindings) != 1 || routing.Bindings[0].Key != "shipping" ||
		!slices.Equal(routing.Bindings[0].BusinessLineIDs, []string{"shipping-id"}) ||
		!slices.Equal(preview.Dependencies.RoleDefaultBindingKeys, []string{"empty", "extended", "normal", "qa", "shipping"}) {
		t.Fatalf("project preview did not expose node default binding dependencies: %+v", preview.Dependencies)
	}
	projectInput.PreviewHash = preview.PreviewHash
	project, err := createProjectInOwnSpace(repo, ctx, owner, projectInput)
	must(t, err)
	for _, memberID := range []string{"chen", "zhou"} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, memberID, "editor")
		must(t, err)
	}
	projectConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	projectConfig.TaskTemplates = []store.TaskTemplate{{ID: "delivery-pack", Name: "交付工序", ParentTypeID: "delivery",
		Items: []store.TaskTemplateItem{{ID: "delivery-task", TypeID: "delivery", Title: "工序交付"}},
	}}
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(owner), project.ID, projectContent(projectConfig))
	must(t, err)
	bindings, err := workItemServiceForTest(repo).ReplaceProjectRoleDefaultBindings(ctx, workItemActorForTest(owner), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{
			{Key: "normal", MemberIDs: []string{owner.MemberID}}, {Key: "extended", MemberIDs: []string{"chen"}},
			{Key: "shipping", MemberIDs: []string{"chen", "zhou"}}, {Key: "qa", MemberIDs: []string{"zhou"}},
		},
	})
	must(t, err)
	createInput := store.CreateRecordInput{TypeID: "delivery", Title: "按规则分配", Values: map[string]json.RawMessage{"extended": json.RawMessage(`true`)}, BusinessLineID: "shipping-id"}
	staleRevision := bindings.Revision - 1
	createInput.ExpectedRoleDefaultsRevision = &staleRevision
	_, err = createRecordForTest(repo, ctx, owner, project.ID, createInput, "")
	requireDomainError(t, err, http.StatusConflict, "stale_role_defaults_revision")
	createInput.ExpectedRoleDefaultsRevision = &bindings.Revision
	item, err := createRecordForTest(repo, ctx, owner, project.ID, createInput, "defaults-once")
	must(t, err)
	assertRoster := func(recordID, nodeID string, want ...string) {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, owner, project.ID, recordID)
		must(t, err)
		for _, node := range flow.Nodes {
			if node.NodeID == nodeID {
				if !slices.Equal(node.AssigneeIDs, want) {
					t.Fatalf("%s has assignees %v, want %v", nodeID, node.AssigneeIDs, want)
				}
				return
			}
		}
		t.Fatalf("node %s not found", nodeID)
	}
	assertRoster(item.ID, "intake", "chen")
	assertRoster(item.ID, "build", "chen", "zhou")
	assertRoster(item.ID, "verify", "zhou")
	assertRoster(item.ID, "quick")
	assertRoster(item.ID, "ship", owner.MemberID)
	if item.Revision != 1 {
		t.Fatalf("initial owner roster changed record revision: %d", item.Revision)
	}
	replay, err := createRecordForTest(repo, ctx, owner, project.ID, createInput, "defaults-once")
	must(t, err)
	if replay.ID != item.ID {
		t.Fatalf("idempotent creation derived a second roster: %s != %s", replay.ID, item.ID)
	}
	var created int64
	var firstDefault, lastDefault, activated int64
	var defaults, redacted int
	must(t, db.QueryRowContext(ctx, `SELECT
		min(position) FILTER (WHERE event_type='work_item.created'),
		min(position) FILTER (WHERE event_type='work_item.node_assignees_changed'),
		max(position) FILTER (WHERE event_type='work_item.node_assignees_changed'),
		min(position) FILTER (WHERE event_type='work_item.node_activated'),
		count(*) FILTER (WHERE event_type='work_item.node_assignees_changed'),
		count(*) FILTER (WHERE event_type='work_item.node_assignees_changed' AND customer_payload->'resource'->>'revision'='1'
			AND customer_payload->'data' ? 'nodeId' AND NOT (customer_payload->'data' ? 'memberIds'))
		FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND payload->'resource'->>'id'=$3`, owner.TenantID, project.ID, item.ID).
		Scan(&created, &firstDefault, &lastDefault, &activated, &defaults, &redacted))
	if !(created < firstDefault && lastDefault < activated && defaults == 4 && redacted == defaults) {
		t.Fatalf("default event sequencing or visibility invalid: %d, %d, %d, %d, %d, %d", created, firstDefault, lastDefault, activated, defaults, redacted)
	}
	cleared, err := setWorkItemNodeAssignees(repo, ctx, owner, project.ID, item.ID, "intake", store.SetRecordNodeAssigneesInput{Revision: nodeAssigneeFixtureRevision(t, repo, owner, project.ID, item.ID, "intake", ""), MemberIDs: []string{}})
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, owner, project.ID, item.ID, store.UpdateRecordInput{Revision: cleared.Revision, Values: map[string]json.RawMessage{"extended": json.RawMessage(`false`)}})
	must(t, err)
	assertRoster(item.ID, "intake", "chen", "zhou")
	assertRoster(item.ID, "build", "chen", "zhou")
	privateInput := createInput
	privateInput.Title = "不可见的候选人"
	privateInput.Values = map[string]json.RawMessage{"extended": json.RawMessage(`true`), "evidence": json.RawMessage(`"private"`)}
	private, err := createRecordForTest(repo, ctx, owner, project.ID, privateInput, "")
	must(t, err)
	assertRoster(private.ID, "intake")
	assertRoster(private.ID, "build", "zhou")
	assertRoster(private.ID, "verify", "zhou")

	child, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, owner, project.ID, item.ID, "delivery-pack", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(child.Items) != 1 {
		t.Fatalf("expected one child task: %+v", child.Items)
	}
	assertRoster(child.Items[0].ID, "intake", owner.MemberID)
	assertRoster(child.Items[0].ID, "verify", "zhou")
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	installation := installLinkTestApplication(t, repo, owner, project, "节点默认执行者", "editor",
		[]string{store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(owner), project.ID, "spawn-delivery", store.AutomationRuleInput{
		Name: "生成默认交付项", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "delivery"},
		Action:  store.AutomationAction{Kind: "create_record", TypeID: "delivery", Title: "自动生成交付"},
	})
	must(t, err)
	_, err = createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "自动化来源"}, "")
	must(t, err)
	drainAutomation(t, ctx, repo)
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(owner), project.ID, "spawn-delivery", automationkit.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "succeeded" || runs.Items[0].ResultRecordID == "" {
		t.Fatalf("automation did not create a default-assigned work item: %+v", runs.Items)
	}
	assertRoster(runs.Items[0].ResultRecordID, "intake", owner.MemberID)
	assertRoster(runs.Items[0].ResultRecordID, "verify", "zhou")
}
