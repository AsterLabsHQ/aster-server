package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationCollectionWorkflowFiltersOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "周期规则流程筛选")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "task", Key: "task", Name: "事项"})
	graph := definition.Workflows[0].NodeFlow
	graph.Nodes[1].ReturnToNodeIDs = []string{"intake"}
	graph.Nodes = append(graph.Nodes, configmodel.ProjectWorkflowNode{ID: "handoff", Name: "交接", Completion: "any", RoleIDs: []string{"qa"}, ReturnToNodeIDs: []string{"intake"}})
	graph.Edges = append(graph.Edges, configmodel.ProjectNodeEdge{From: "intake", To: "handoff"})
	otherFlow := definition.Workflows[0]
	otherFlow.ID, otherFlow.Key, otherFlow.Name = "other-flow", "other-flow", "同名节点的其他流程"
	definition.Workflows = append(definition.Workflows, otherFlow)
	definition.Types[0].WorkflowIDs = append(definition.Types[0].WorkflowIDs, otherFlow.ID)
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: "launch", Key: "launch", Name: "计划上线", Kind: "date"},
		configmodel.ProjectField{ID: "private_launch", Key: "private_launch", Name: "内部日期", Kind: "date"},
	)
	definition.Types[1].RoleIDs = []string{"qa"}
	definition.Types[1].FieldBindings = []configmodel.ProjectFieldBinding{
		{FieldID: "evidence"}, {FieldID: "launch"}, {FieldID: "private_launch", ReadRoleIDs: []string{"qa"}},
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "流程筛选验收", SpaceID: space.ID}, definition)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := automationmodel.ExecutorScopes()
	installed := installAutomationApp(t, world, admin, project, "流程筛选执行者", "editor", scopes)
	server := memberTestHandler(t, world, admin, api.Config{})
	location, err := time.LoadLocation("Asia/Shanghai")
	must(t, err)
	wallDay := time.Now().In(location).AddDate(0, 0, 5)
	base := time.Date(wallDay.Year(), wallDay.Month(), wallDay.Day(), 0, 0, 0, 0, location)
	day := base.Format(time.DateOnly)

	request := func(method, path string, body any, want int) []byte {
		t.Helper()
		var content []byte
		if body != nil {
			var err error
			content, err = json.Marshal(body)
			must(t, err)
		}
		req := httptest.NewRequest(method, "/open/v1/projects/"+project.ID+"/automation-rules/"+path, bytes.NewReader(content))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, res.Code, want, res.Body)
		}
		return res.Body.Bytes()
	}
	newRule := func(kind, hour string, filters ...map[string]any) map[string]any {
		return map[string]any{"name": "周期筛选 " + kind, "installationId": installed.Installation.ID, "enabled": true,
			"trigger": map[string]any{"eventType": "automation.collection_scheduled", "typeId": kind, "collection": map[string]any{
				"frequency": "day", "every": 1, "startDate": day, "endDate": day, "localTime": hour, "timeZone": location.String(), "filters": filters,
			}},
			"actions": []map[string]any{{"kind": "set_fields", "values": map[string]any{"evidence": "批次命中"}}},
		}
	}
	put := func(id string, input map[string]any) automationmodel.AutomationRule {
		t.Helper()
		var saved automationmodel.AutomationRule
		must(t, json.Unmarshal(request(http.MethodPut, id, input, http.StatusOK), &saved))
		return saved
	}
	status := map[string]any{"kind": "status", "operator": "not_in", "workflowId": "issue-flow", "statusIds": []string{"closed", "open"}}
	category := map[string]any{"kind": "status_category", "operator": "in", "categories": []string{"in_progress"}}
	launch := map[string]any{"kind": "date_window", "source": "date_field", "fieldId": "launch", "fromDays": -2, "toDays": 0}
	request(http.MethodPut, "private-date", newRule("issue", "08:00", map[string]any{
		"kind": "date_window", "source": "date_field", "fieldId": "private_launch", "fromDays": -1, "toDays": 0,
	}), http.StatusBadRequest)
	request(http.MethodPut, "missing-bound-workflow", newRule("issue", "08:00", map[string]any{
		"kind": "status", "operator": "in", "statusIds": []string{"reviewing"},
	}), http.StatusBadRequest)
	statusRule := put("status-window", newRule("issue", "08:00", status, category, launch))
	put("active-and-present", newRule("delivery", "09:00",
		map[string]any{"kind": "active_node", "workflowId": "delivery-flow", "nodeIds": []string{"review"}},
		map[string]any{"kind": "workflow_node", "workflowId": "delivery-flow", "nodeIds": []string{"handoff"}},
		map[string]any{"kind": "date_window", "source": "planned_due_date", "fromDays": 0, "toDays": 0}))
	put("completion-window", newRule("delivery", "10:00", map[string]any{
		"kind": "date_window", "source": "node_completed_date", "workflowId": "delivery-flow", "nodeId": "review", "fromDays": -1, "toDays": -1,
	}))
	put("planned-start-window", newRule("delivery", "11:00", map[string]any{
		"kind": "date_window", "source": "planned_start_date", "fromDays": 0, "toDays": 0,
	}))
	put("graph-presence", newRule("delivery", "12:00",
		map[string]any{"kind": "workflow_node", "workflowId": "delivery-flow", "nodeIds": []string{"handoff"}},
		map[string]any{"kind": "date_window", "source": "planned_start_date", "fromDays": 0, "toDays": 0}))
	put("node-overdue", newRule("delivery", "13:00",
		map[string]any{"kind": "active_node", "workflowId": "delivery-flow", "nodeIds": []string{"review"}},
		map[string]any{"kind": "date_window", "source": "node_planned_due_date", "workflowId": "delivery-flow", "nodeId": "review", "fromDays": -2, "toDays": -1}))
	put("node-start-window", newRule("delivery", "14:00", map[string]any{
		"kind": "date_window", "source": "node_planned_start_date", "workflowId": "delivery-flow", "nodeId": "review", "fromDays": -3, "toDays": -3,
	}))

	createIssue := func(title, launchDay string, reviewing bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title}
		if launchDay != "" {
			value, err := json.Marshal(launchDay)
			must(t, err)
			input.Values = map[string]json.RawMessage{"launch": value}
		}
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, "")
		must(t, err)
		if reviewing {
			next := "reviewing"
			record, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &next})
			must(t, err)
		}
		return record
	}
	minimum := createIssue("日期窗口下界", base.AddDate(0, 0, -2).Format(time.DateOnly), true)
	for i := range 52 {
		createIssue(fmt.Sprintf("前一页不匹配的状态 %d", i), day, false)
	}
	maximum := createIssue("下一页日期窗口上界", day, true)
	createIssue("日期窗口外", base.AddDate(0, 0, 1).Format(time.DateOnly), true)
	brokenDate := createIssue("格式错误的日期", day, true)
	seedMalformedAutomationLaunchDate(t, ctx, db, admin.TenantID, project.ID, brokenDate.ID, "old-broken-date")

	createDelivery := func(title, workflow, planned string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title, WorkflowID: workflow,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "qa": {admin.MemberID}}}
		if planned != "" {
			input.Schedule = &workitemmodel.Schedule{StartDate: planned, DueDate: planned}
		}
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, "")
		must(t, err)
		return record
	}
	act := func(id, node, action string) workitemmodel.RecordNodeFlow {
		t.Helper()
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, id)
		must(t, err)
		input := workitemmodel.RecordNodeActionInput{Revision: requireNodeState(t, flow, node, "active").ActionRevision, Attempt: 1, Action: action}
		if action == "return" {
			input.TargetNodeID, input.Reason = "intake", "重新流转"
		}
		result, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, id, node, input)
		must(t, err)
		return result
	}
	running := createDelivery("正在进行的复核", "delivery-flow", day)
	runningOther := createDelivery("不同流程的同名活动节点", "other-flow", day)
	waiting := createDelivery("复核尚未开始", "delivery-flow", day)
	for _, record := range []workitemmodel.Record{running, runningOther, waiting} {
		_, err := world.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, record.ID, planningmodel.UpdateRecordPlanInput{
			RecordRevision: automationPlanRootRevision(t, world, admin, project.ID, record.ID), SettingsRevision: automationPlanSettingsRevision(t, world, admin, project.ID, record.ID),
			RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{
				NodeID: "review",
				Schedule: planningmodel.Schedule{
					StartDate: base.AddDate(0, 0, -3).Format(time.DateOnly),
					DueDate:   base.AddDate(0, 0, -2).Format(time.DateOnly),
				},
			}}},
		})
		must(t, err)
	}
	act(running.ID, "intake", "confirm")
	act(runningOther.ID, "intake", "confirm")
	complete := func(title, timestamp string) workitemmodel.Record {
		t.Helper()
		record := createDelivery(title, "delivery-flow", "")
		act(record.ID, "intake", "confirm")
		act(record.ID, "review", "confirm")
		_, err := db.ExecContext(ctx, `UPDATE record_node_attempts SET snapshot=jsonb_set(snapshot,'{closedAt}',to_jsonb($4::text))
			WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND node_id='review' AND attempt=1`, admin.TenantID, project.ID, record.ID, timestamp)
		must(t, err)
		return record
	}
	startWindow := base.AddDate(0, 0, -1)
	completed := complete("本地零点完成复核", startWindow.UTC().Format(time.RFC3339))
	lastNanosecond := complete("在次日本地零点前一纳秒完成", base.Add(-time.Nanosecond).Format(time.RFC3339Nano))
	complete("完成时间等于下一天零点", base.UTC().Format(time.RFC3339))
	complete("完成时间早于本地零点", startWindow.Add(-time.Second).UTC().Format(time.RFC3339))
	complete("格式错误的完成时间", "not-a-time")
	complete("错误完成时间不能跨日归一", startWindow.AddDate(0, 0, -1).Format(time.DateOnly)+"T24:00:00+08:00")
	invalidated := complete("已经退回的历史复核完成", startWindow.Add(time.Hour).UTC().Format(time.RFC3339))
	returned := act(invalidated.ID, "handoff", "return")
	if workflowBatchAttempt(t, returned, "review", 1).InvalidatedAt == nil {
		t.Fatal("fixture did not invalidate the previous completed review")
	}

	currentDraft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft := currentDraft.Configuration
	for i := range draft.Workflows {
		flow := &draft.Workflows[i]
		if flow.ID != "issue-flow" {
			continue
		}
		for i := range flow.Statuses {
			if flow.Statuses[i].ID == "reviewing" {
				flow.Statuses[i].Category = "todo"
			}
		}
		flow.Statuses = append(flow.Statuses, configmodel.WorkflowStatus{ID: "waived", Name: "已豁免", Category: "done"})
		flow.Transitions = append(flow.Transitions, configmodel.ProjectWorkflowTransition{From: "reviewing", To: "waived"})
	}
	_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, draft)
	must(t, err)
	fresh := createIssue("新流程版本重用了相同状态标识", day, true)
	put("exclude-waived", newRule("issue", "15:00", launch, map[string]any{
		"kind": "status", "operator": "not_in", "workflowId": "issue-flow", "statusIds": []string{"waived"},
	}))

	task, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: "默认流程",
	}, "")
	must(t, err)
	move := newRule("task", "16:00", map[string]any{
		"kind": "status", "operator": "in", "statusIds": []string{"todo"},
	})
	move["actions"] = []map[string]any{{"kind": "transition_status", "fromStatusId": "todo", "toStatusId": "in_progress"}}
	saved := request(http.MethodPut, "default-transition", move, http.StatusOK)
	if bytes.Contains(saved, []byte(`"workflowId"`)) {
		t.Fatal("unbound workflow returned a workflowId")
	}

	assertMatch := func(ruleID string, got []string, want ...string) {
		t.Helper()
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%s matched %v, want %v", ruleID, got, want)
		}
	}
	verifyPreviewOn := func(filterDate, ruleID string, want ...string) {
		t.Helper()
		var result automationmodel.AutomationCollectionPreview
		must(t, json.Unmarshal(request(http.MethodGet, ruleID+"/collection-preview", nil, http.StatusOK), &result))
		if result.FilterDate != filterDate || result.NextScheduledFor == nil || result.Truncated {
			t.Fatalf("unexpected relative preview boundary: %+v", result)
		}
		var ids []string
		for _, sample := range result.Samples {
			ids = append(ids, sample.RecordID)
		}
		assertMatch(ruleID, ids, want...)
	}
	verifyPreview := func(ruleID string, want ...string) {
		t.Helper()
		verifyPreviewOn(day, ruleID, want...)
	}
	verifyPreview("status-window", minimum.ID, maximum.ID)
	verifyPreview("active-and-present", running.ID)
	verifyPreview("completion-window", completed.ID, lastNanosecond.ID)
	verifyPreview("planned-start-window", running.ID, runningOther.ID, waiting.ID)
	verifyPreview("graph-presence", running.ID, waiting.ID)
	verifyPreview("node-overdue", running.ID)
	verifyPreview("node-start-window", running.ID, waiting.ID)
	verifyPreview("exclude-waived", fresh.ID)
	// Without a relative date condition there is no filter date.
	verifyPreviewOn("", "default-transition", task.ID)

	next := func(at time.Time) bool {
		t.Helper()
		advanced, err := world.Automation.RunNextAutomationCollection(ctx, at)
		must(t, err)
		return advanced
	}
	firstSlot := base.Add(8 * time.Hour)
	if !next(firstSlot) || !next(firstSlot) {
		t.Fatal("expected to open the first batch and consume its first 50 positions")
	}
	// Reordering the conjunction and the status set must preserve the running batch.
	status["statusIds"] = []string{"open", "closed"}
	reordered := newRule("issue", "08:00", launch, category, status)
	reordered["expectedRevision"] = statusRule.Revision
	put("status-window", reordered)
	for i := range 32 {
		if !next(firstSlot.AddDate(0, 0, 2)) {
			break
		}
		if i == 31 {
			t.Fatal("late batch processing did not drain")
		}
	}
	verifyRuns := func(ruleID string, scheduled time.Time, want ...string) {
		t.Helper()
		var page automationmodel.AutomationRunPage
		must(t, json.Unmarshal(request(http.MethodGet, ruleID+"/runs", nil, http.StatusOK), &page))
		var ids []string
		for _, run := range page.Items {
			if run.RuleRevision != 1 || run.Status != "succeeded" || run.ScheduledFor == nil || !run.ScheduledFor.Equal(scheduled) || run.CollectionBatchID == "" {
				t.Fatalf("unexpected rule revision, time or provenance: %+v", run)
			}
			ids = append(ids, run.SourceRecordID)
		}
		assertMatch(ruleID, ids, want...)
	}
	verifyRuns("status-window", firstSlot, minimum.ID, maximum.ID)
	verifyRuns("active-and-present", base.Add(9*time.Hour), running.ID)
	verifyRuns("completion-window", base.Add(10*time.Hour), completed.ID, lastNanosecond.ID)
	verifyRuns("planned-start-window", base.Add(11*time.Hour), running.ID, runningOther.ID, waiting.ID)
	verifyRuns("graph-presence", base.Add(12*time.Hour), running.ID, waiting.ID)
	verifyRuns("node-overdue", base.Add(13*time.Hour), running.ID)
	verifyRuns("node-start-window", base.Add(14*time.Hour), running.ID, waiting.ID)
	verifyRuns("exclude-waived", base.Add(15*time.Hour), fresh.ID)
	verifyRuns("default-transition", base.Add(16*time.Hour), task.ID)
}
