package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationNodeSelectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "自动化节点多选")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	graph := definition.Workflows[0].NodeFlow
	for _, id := range []string{"audit", "handoff"} {
		graph.Nodes = append(graph.Nodes, configmodel.ProjectWorkflowNode{ID: id, Name: id, Completion: "any", RoleIDs: []string{"qa"}})
		graph.Edges = append(graph.Edges, configmodel.ProjectNodeEdge{From: "intake", To: id})
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "节点多选项目", SpaceID: space.ID}, definition)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := automationmodel.ExecutorScopes()
	installed := installAutomationApp(t, world, admin, project, "节点多选执行者", "editor", scopes)
	server := memberTestHandler(t, world, admin, api.Config{})
	request := func(method, route string, body any, want int) []byte {
		t.Helper()
		var content []byte
		if body != nil {
			var err error
			content, err = json.Marshal(body)
			must(t, err)
		}
		req := httptest.NewRequest(method, "/open/v1/projects/"+project.ID+"/automation-rules/"+route, bytes.NewReader(content))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s: status %d, want %d: %s", method, route, response.Code, want, response.Body)
		}
		return response.Body.Bytes()
	}
	dates := automationmodel.AutomationTrigger{
		EventType: "work_item.date_reached", TypeID: "delivery", WorkflowID: "delivery-flow", NodeIDs: []string{"review", "handoff"},
		Deadline: &automationmodel.AutomationDeadline{Source: "node_planned_start", LocalTime: "09:00", TimeZone: "UTC"},
	}
	dwell := automationmodel.AutomationTrigger{
		EventType: "work_item.dwell_elapsed", TypeID: "delivery", WorkflowID: "delivery-flow", NodeIDs: []string{"review", "handoff"},
		Dwell: &automationmodel.AutomationDwell{Source: "node", DurationMinutes: 2},
	}
	selected := []string{"handoff", "review"}
	input := func(name, value string, trigger automationmodel.AutomationTrigger) automationmodel.AutomationRuleInput {
		encoded, err := json.Marshal(value)
		must(t, err)
		return automationmodel.AutomationRuleInput{Name: name, Enabled: true, InstallationID: installed.Installation.ID, Trigger: trigger,
			Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": encoded}}}}
	}
	for _, item := range []struct {
		id      string
		trigger automationmodel.AutomationTrigger
	}{
		{"subset-dates", dates}, {"subset-dwell", dwell},
	} {
		invalid := item.trigger
		invalid.NodeIDs = []string{"review", "missing"}
		request(http.MethodPut, "invalid-"+item.id, input("未知节点", "invalid", invalid), http.StatusBadRequest)
		var saved automationmodel.AutomationRule
		must(t, json.Unmarshal(request(http.MethodPut, item.id, input(item.id, item.id, item.trigger), http.StatusOK), &saved))
		if !slices.Equal(saved.Trigger.NodeIDs, selected) || saved.Trigger.NodeID != "" {
			t.Fatalf("rule did not persist the canonical subset: %+v", saved.Trigger)
		}
	}
	record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		Title: "同时到期的并行节点", TypeID: "delivery", RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "qa": {admin.MemberID}},
	}, "")
	must(t, err)
	flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
	must(t, err)
	flow, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, "intake", workitemmodel.RecordNodeActionInput{
		Action: "confirm", Attempt: 1, Revision: automationNodeActionRevision(t, world, admin, project.ID, record.ID, "intake"),
	})
	must(t, err)
	for _, id := range []string{"audit", "handoff", "review"} {
		if workflowBatchAttempt(t, flow, id, 1).State != "active" {
			t.Fatalf("test fixture did not activate %s", id)
		}
	}
	record, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
	must(t, err)
	day := time.Now().UTC().AddDate(0, 0, 5).Truncate(24 * time.Hour)
	plan := []planningmodel.RecordPlanNodeSchedule{
		{NodeID: "audit", Schedule: planningmodel.Schedule{StartDate: day.AddDate(0, 0, -1).Format(time.DateOnly)}},
		{NodeID: "handoff", Schedule: planningmodel.Schedule{StartDate: day.Format(time.DateOnly)}},
		{NodeID: "review", Schedule: planningmodel.Schedule{StartDate: day.Format(time.DateOnly)}},
	}
	_, err = world.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, record.ID, planningmodel.UpdateRecordPlanInput{
		RecordRevision: automationPlanRootRevision(t, world, admin, project.ID, record.ID), SettingsRevision: automationPlanSettingsRevision(t, world, admin, project.ID, record.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: plan},
	})
	must(t, err)
	preview := func(id, node string) automationmodel.AutomationPreview {
		t.Helper()
		var result automationmodel.AutomationPreview
		must(t, json.Unmarshal(request(http.MethodPost, id+":preview", automationmodel.AutomationPreviewInput{RecordID: record.ID, NodeID: node}, http.StatusOK), &result))
		return result
	}
	verifySelection := func(id, reason string, now time.Time, worker func(time.Time) (bool, error)) {
		t.Helper()
		if excluded := preview(id, "audit"); excluded.Status != "skipped" || excluded.ReasonCode != reason ||
			excluded.SourceNodeID != "" || excluded.ScheduledFor != nil {
			t.Fatalf("explicitly previewed node outside the subset: %+v", excluded)
		}
		first := preview(id, "")
		if first.Status != "would_apply" || first.SourceNodeID != "handoff" || first.ScheduledFor == nil || first.ScheduledFor.After(now) {
			t.Fatalf("default preview did not select the first eligible node: %+v", first)
		}
		if second := preview(id, "review"); second.Status != "would_apply" || second.SourceNodeID != "review" ||
			second.ScheduledFor == nil || !second.ScheduledFor.Equal(*first.ScheduledFor) {
			t.Fatalf("explicitly selected node lost the shared trigger time: %+v", second)
		}
		advanced, err := worker(first.ScheduledFor.Add(-time.Microsecond))
		must(t, err)
		if advanced {
			t.Fatal("an unselected or premature node was claimed")
		}
		for occurrence := range 3 {
			advanced, err = worker(*first.ScheduledFor)
			must(t, err)
			if advanced != (occurrence < 2) {
				t.Fatalf("occurrence %d: worker advanced=%t", occurrence, advanced)
			}
		}
		var page automationmodel.AutomationRunPage
		must(t, json.Unmarshal(request(http.MethodGet, id+"/runs", nil, http.StatusOK), &page))
		var nodes []string
		for _, run := range page.Items {
			if run.SourceRecordID != record.ID || run.SourceNodeAttempt != 1 || run.EventID != "" ||
				run.ScheduledFor == nil || !run.ScheduledFor.Equal(*first.ScheduledFor) || run.Status != "succeeded" {
				t.Fatalf("incorrect receipt provenance: %+v", run)
			}
			nodes = append(nodes, run.SourceNodeID)
		}
		slices.Sort(nodes)
		if !slices.Equal(nodes, selected) {
			t.Fatalf("receipts covered %v, expected %v", nodes, selected)
		}
	}
	verifySelection("subset-dwell", "dwell_not_applicable", time.Now().Add(3*time.Minute), func(at time.Time) (bool, error) {
		return world.Automation.RunNextDwellAutomation(ctx, at)
	})
	verifySelection("subset-dates", "deadline_not_set", day.Add(9*time.Hour), func(at time.Time) (bool, error) {
		return world.Automation.RunNextDeadlineAutomation(ctx, at)
	})
}
