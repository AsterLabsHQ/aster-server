package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordNodeAssigneeDefaultsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "节点默认人员")
	must(t, err)
	_, err = world.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForAPITest(t, owner), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: []definitionmodel.BusinessLineDefinition{
		{ID: "shipping-id", RoutingKey: "shipping", Name: "交付线", Active: true},
	}})
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types[0].IsTask = true
	config.Types[0].BusinessLineForm = &configmodel.ProjectBusinessLineForm{CreateMode: "optional"}
	config.Types[0].RoleDefaultRules = []configmodel.RoleDefaultRule{{ID: "qa-default", RoleID: "qa", BindingKey: "qa"}}
	config.Types[0].VisibilityRules = []configmodel.WorkItemVisibilityRule{{ID: "private", Name: "私有交付", Match: "all", Participants: true,
		Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "evidence", Operator: "equals", Value: json.RawMessage(`"private"`)}},
	}}
	rules := []configmodel.NodeAssigneeDefaultRule{
		{ID: "extended", BindingKey: "extended", Conditions: []configmodel.ProjectFormCondition{{FieldID: "extended", Equals: json.RawMessage(`true`)}}},
		{ID: "shipping", BusinessLineKey: "shipping", BindingKey: "shipping"},
	}
	graph := config.Workflows[0].NodeFlow
	for i, mode := range []string{configengine.NodeAssigneeDefaultsFirstMatch, configengine.NodeAssigneeDefaultsUnion} {
		node := &graph.Nodes[i]
		node.AssigneeMode, node.RoleIDs = workitemmodel.NodeAssigneeModeDirect, nil
		node.AssigneeDefaults = &configmodel.NodeAssigneeDefaults{Mode: mode, Rules: slices.Clone(rules), Fallback: &configmodel.NodeAssigneeDefaultSource{BindingKey: "normal"}}
	}
	graph.Nodes[2].AssigneeMode = workitemmodel.NodeAssigneeModeRoleScope
	graph.Nodes[2].AssigneeDefaults = &configmodel.NodeAssigneeDefaults{Mode: configengine.NodeAssigneeDefaultsFirstMatch, Fallback: &configmodel.NodeAssigneeDefaultSource{RoleIDs: []string{"qa"}}}
	graph.Nodes[3].AssigneeMode, graph.Nodes[3].RoleIDs = workitemmodel.NodeAssigneeModeDirect, nil
	graph.Nodes[3].AssigneeDefaults = &configmodel.NodeAssigneeDefaults{Mode: configengine.NodeAssigneeDefaultsFirstMatch,
		Rules:    []configmodel.NodeAssigneeDefaultRule{{ID: "empty", BusinessLineKey: "shipping", BindingKey: "empty"}},
		Fallback: &configmodel.NodeAssigneeDefaultSource{BindingKey: "normal"},
	}
	graph.Nodes[4].AssigneeMode, graph.Nodes[4].RoleIDs = workitemmodel.NodeAssigneeModeDirect, nil
	graph.Nodes[4].AssigneeDefaults = &configmodel.NodeAssigneeDefaults{Mode: configengine.NodeAssigneeDefaultsFirstMatch, Fallback: &configmodel.NodeAssigneeDefaultSource{BindingKey: "normal"}}
	release := publishAPITestTemplate(t, world, owner, space.ID, config)
	projectInput := configmodel.CreateProjectInput{Name: "默认负责人项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision}
	preview, err := world.Definition.PreviewProjectCreation(ctx, definitionActorForAPITest(t, owner), projectInput)
	must(t, err)
	routing := preview.Dependencies.BusinessLineRouting
	if !preview.CanCreate || routing == nil || len(routing.Bindings) != 1 || routing.Bindings[0].Key != "shipping" ||
		!slices.Equal(routing.Bindings[0].BusinessLineIDs, []string{"shipping-id"}) ||
		!slices.Equal(preview.Dependencies.RoleDefaultBindingKeys, []string{"empty", "extended", "normal", "qa", "shipping"}) {
		t.Fatalf("project preview did not expose node default binding dependencies: %+v", preview.Dependencies)
	}
	projectInput.PreviewHash = preview.PreviewHash
	project, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, owner), projectInput)
	must(t, err)
	for _, memberID := range []string{"chen", "zhou"} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, memberID, "editor")
		must(t, err)
	}
	projectConfig, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	projectConfig.TaskTemplates = []configmodel.TaskTemplate{{ID: "delivery-pack", Name: "交付工序", ParentTypeID: "delivery",
		Items: []configmodel.TaskTemplateItem{{ID: "delivery-task", TypeID: "delivery", Title: "工序交付"}},
	}}
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, owner), project.ID, projectContent(projectConfig))
	must(t, err)
	bindings, err := world.WorkItems.ReplaceProjectRoleDefaultBindings(ctx, workItemActorForAPITest(t, owner), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{
			{Key: "normal", MemberIDs: []string{owner.MemberID}}, {Key: "extended", MemberIDs: []string{"chen"}},
			{Key: "shipping", MemberIDs: []string{"chen", "zhou"}}, {Key: "qa", MemberIDs: []string{"zhou"}},
		},
	})
	must(t, err)
	createInput := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "按规则分配", Values: map[string]json.RawMessage{"extended": json.RawMessage(`true`)}, BusinessLineID: "shipping-id"}
	staleRevision := bindings.Revision - 1
	createInput.ExpectedRoleDefaultsRevision = &staleRevision
	_, err = createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, createInput, "")
	requireDomainError(t, err, http.StatusConflict, "stale_role_defaults_revision")
	createInput.ExpectedRoleDefaultsRevision = &bindings.Revision
	item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, createInput, "defaults-once")
	must(t, err)
	assertRoster := func(recordID, nodeID string, want ...string) {
		t.Helper()
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), project.ID, recordID)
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
	replay, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, createInput, "defaults-once")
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
		count(*) FILTER (WHERE event_type='work_item.node_assignees_changed' AND payload->'resource'->>'revision'='1' AND NOT (customer_payload->'resource' ? 'revision')
			AND customer_payload->'data' ? 'nodeId' AND NOT (customer_payload->'data' ? 'memberIds'))
		FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND payload->'resource'->>'id'=$3`, owner.TenantID, project.ID, item.ID).
		Scan(&created, &firstDefault, &lastDefault, &activated, &defaults, &redacted))
	if !(created < firstDefault && lastDefault < activated && defaults == 4 && redacted == defaults) {
		t.Fatalf("default event sequencing or visibility invalid: %d, %d, %d, %d, %d, %d", created, firstDefault, lastDefault, activated, defaults, redacted)
	}
	cleared, err := world.WorkItems.SetRecordNodeAssignees(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, "intake", workitemmodel.SetRecordNodeAssigneesInput{Revision: nodeAssigneeFixtureRevision(t, world, owner, project.ID, item.ID, "intake", ""), MemberIDs: []string{}})
	must(t, err)
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: cleared.Revision, Values: map[string]json.RawMessage{"extended": json.RawMessage(`false`)}})
	must(t, err)
	assertRoster(item.ID, "intake", "chen", "zhou")
	assertRoster(item.ID, "build", "chen", "zhou")
	privateInput := createInput
	privateInput.Title = "不可见的候选人"
	privateInput.Values = map[string]json.RawMessage{"extended": json.RawMessage(`true`), "evidence": json.RawMessage(`"private"`)}
	private, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, privateInput, "")
	must(t, err)
	assertRoster(private.ID, "intake")
	assertRoster(private.ID, "build", "zhou")
	assertRoster(private.ID, "verify", "zhou")

	child, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, owner), project.ID, item.ID, "delivery-pack", planningmodel.CreateTaskTemplateApplyInput{})
	must(t, err)
	if len(child.Items) != 1 {
		t.Fatalf("expected one child task: %+v", child.Items)
	}
	assertRoster(child.Items[0].ID, "intake", owner.MemberID)
	assertRoster(child.Items[0].ID, "verify", "zhou")
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	installation := installLinkTestApplication(t, world, owner, project, "节点默认执行者", "editor",
		[]string{openplatformbiz.ApplicationScopeEventsRead, openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite})
	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, owner), project.ID, "spawn-delivery", automationmodel.AutomationRuleInput{
		Name: "生成默认交付项", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "delivery"},
		Actions: []automationmodel.AutomationAction{{Kind: "create_record", TypeID: "delivery", Title: "自动生成交付"}},
	})
	must(t, err)
	_, err = createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "自动化来源"}, "")
	must(t, err)
	drainAutomation(t, ctx, world)
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, owner), project.ID, "spawn-delivery", automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].Status != "succeeded" || runs.Items[0].ResultRecordID == "" {
		t.Fatalf("automation did not create a default-assigned work item: %+v", runs.Items)
	}
	assertRoster(runs.Items[0].ResultRecordID, "intake", owner.MemberID)
	assertRoster(runs.Items[0].ResultRecordID, "verify", "zhou")
}
