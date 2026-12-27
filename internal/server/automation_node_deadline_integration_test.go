package server_test

import (
	"bytes"
	"encoding/json"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"net/http/httptest"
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
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestNodeDeadlineAutomationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "节点期限自动化")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Workflows[0].NodeFlow.Nodes[1].ReturnToNodeIDs = []string{"intake"}
	definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: "sealed", Key: "sealed", Name: "仅参与者可见", Kind: "boolean"})
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "sealed"})
	definition.Types[0].VisibilityRules = []configmodel.WorkItemVisibilityRule{{
		ID: "participants-for-sealed", Name: "封存时仅参与者可见", Match: "all", Participants: true,
		Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "sealed", Operator: "equals", Value: json.RawMessage("true")}},
	}}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "节点排期自动化", SpaceID: space.ID}, definition)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := automationmodel.ExecutorScopes()
	app, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "节点排期执行者", Scopes: scopes})
	must(t, err)
	installed, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	installationID := installed.Installation.ID
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)

	server := memberTestHandler(t, world, admin, api.Config{})
	request := func(method, route string, body any, expected int) []byte {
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
		if response.Code != expected {
			t.Fatalf("%s %s: status %d, want %d: %s", method, route, response.Code, expected, response.Body)
		}
		return response.Body.Bytes()
	}
	rule := func(source string, nodes ...string) automationmodel.AutomationRuleInput {
		return automationmodel.AutomationRuleInput{
			Name: "节点排期标记", Enabled: true, InstallationID: installationID,
			Trigger: automationmodel.AutomationTrigger{
				EventType: "work_item.date_reached", TypeID: "delivery", WorkflowID: "delivery-flow", NodeIDs: nodes,
				Deadline: &automationmodel.AutomationDeadline{Source: source, LocalTime: "08:00", TimeZone: "Asia/Shanghai"},
			},
			Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage("\"节点达到计划日期\"")}}},
		}
	}
	putRule := func(id, source string, nodes ...string) automationmodel.AutomationRule {
		t.Helper()
		var result automationmodel.AutomationRule
		must(t, json.Unmarshal(request(http.MethodPut, id, rule(source, nodes...), http.StatusOK), &result))
		return result
	}
	noWorkflow := rule("node_planned_start")
	noWorkflow.Trigger.WorkflowID = ""
	request(http.MethodPut, "invalid", noWorkflow, http.StatusBadRequest)
	request(http.MethodPut, "invalid", rule("node_planned_due", "missing-node"), http.StatusBadRequest)
	startRule := putRule("start-all", "node_planned_start")
	dueRule := putRule("due-review", "node_planned_due", "review")

	newRecord := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
			Title: title, TypeID: "delivery",
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "qa": {admin.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	setPlan := func(recordID string, revision int64, nodes ...planningmodel.RecordPlanNodeSchedule) planningmodel.RecordPlanSettings {
		t.Helper()
		settings, err := world.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, recordID, planningmodel.UpdateRecordPlanInput{
			RecordRevision: automationPlanRootRevision(t, world, admin, project.ID, recordID), SettingsRevision: automationPlanSettingsRevision(t, world, admin, project.ID, recordID), RecordPlanSettings: planningmodel.RecordPlanSettings{Revision: revision, NodeSchedules: nodes},
		})
		must(t, err)
		return settings
	}
	nodePlan := func(id string, start, due time.Time) planningmodel.RecordPlanNodeSchedule {
		return planningmodel.RecordPlanNodeSchedule{NodeID: id, Schedule: planningmodel.Schedule{StartDate: start.Format(time.DateOnly), DueDate: due.Format(time.DateOnly)}}
	}
	act := func(recordID, nodeID string, attempt int, action, target string) workitemmodel.RecordNodeFlow {
		t.Helper()
		current, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, recordID)
		must(t, err)
		input := workitemmodel.RecordNodeActionInput{Revision: requireNodeState(t, current, nodeID, "active").ActionRevision, Attempt: attempt, Action: action, TargetNodeID: target}
		if action == "return" {
			input.Reason = "重新核对排期"
		}
		result, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, recordID, nodeID, input)
		must(t, err)
		return result
	}
	drain := func(at time.Time, want int) {
		t.Helper()
		for i := range want + 1 {
			advanced, err := world.Automation.RunNextDeadlineAutomation(ctx, at)
			must(t, err)
			if advanced != (i < want) {
				t.Fatalf("at %s after %d of %d expected occurrences: advanced=%t", at, i, want, advanced)
			}
		}
	}
	preview := func(ruleID, recordID, nodeID string) automationmodel.AutomationPreview {
		t.Helper()
		input := map[string]string{"recordId": recordID}
		if nodeID != "" {
			input["nodeId"] = nodeID
		}
		var result automationmodel.AutomationPreview
		must(t, json.Unmarshal(request(http.MethodPost, ruleID+":preview", input, http.StatusOK), &result))
		return result
	}
	runs := func(ruleID string) []automationmodel.AutomationRun {
		t.Helper()
		var page automationmodel.AutomationRunPage
		must(t, json.Unmarshal(request(http.MethodGet, ruleID+"/runs", nil, http.StatusOK), &page))
		return page.Items
	}

	day := time.Now().UTC().AddDate(0, 0, 3).Truncate(24 * time.Hour)
	due := day.AddDate(0, 0, 1)
	record := newRecord("同一天的两个节点计划")
	plan := setPlan(record.ID, 0, nodePlan("intake", day, due), nodePlan("review", day, due))
	archived := newRecord("归档后的节点没有定时执行")
	setPlan(archived.ID, 0, nodePlan("intake", day, due))
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, world, admin, project.ID, archived.ID), true)
	must(t, err)
	finishedNode := newRecord("流程继续时已完成的节点")
	setPlan(finishedNode.ID, 0, nodePlan("intake", day, due))
	act(finishedNode.ID, "intake", 1, "confirm", "")
	finishedFlow := newRecord("已完成的整条流程")
	setPlan(finishedFlow.ID, 0, nodePlan("intake", day, due), nodePlan("review", day, due))
	act(finishedFlow.ID, "intake", 1, "confirm", "")
	act(finishedFlow.ID, "review", 1, "confirm", "")
	for _, finished := range []workitemmodel.Record{finishedNode, finishedFlow} {
		if got := preview(startRule.ID, finished.ID, "intake"); got.ScheduledFor != nil {
			t.Fatalf("terminal node still had an eligible date: %+v", got)
		}
	}
	protected := newRecord("暂时受工作项行权限保护")
	setSealed := func(recordID, value string) {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, recordID)
		must(t, err)
		_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, recordID, workitemtx.UpdateRecordTxInput{
			Revision: current.Revision, Values: map[string]json.RawMessage{"sealed": json.RawMessage(value)},
		})
		must(t, err)
	}
	setSealed(protected.ID, "true")
	protectedPlan := setPlan(protected.ID, 0, nodePlan("intake", day, day))
	request(http.MethodPost, startRule.ID+":preview", map[string]string{"recordId": protected.ID}, http.StatusNotFound)

	for _, expected := range []struct{ selector, node string }{{"", "intake"}, {"review", "review"}} {
		got := preview(startRule.ID, record.ID, expected.selector)
		if got.Status != "would_apply" || got.SourceNodeID != expected.node || got.SourceNodeAttempt != 1 ||
			got.ScheduledFor == nil || !got.ScheduledFor.Equal(day) {
			t.Fatalf("unexpected first-attempt plan preview: %+v", got)
		}
	}
	drain(day.Add(-time.Second), 0)
	drain(day, 2)
	firstRuns := runs(startRule.ID)
	if len(firstRuns) != 2 || firstRuns[0].SourceNodeID != "review" || firstRuns[1].SourceNodeID != "intake" {
		t.Fatalf("same-day nodes did not receive distinct ordered receipts: %+v", firstRuns)
	}
	for _, run := range firstRuns {
		if run.SourceRecordID != record.ID || run.SourceNodeAttempt != 1 || run.EventID != "" || run.Status != "succeeded" {
			t.Fatalf("invalid execution provenance: %+v", run)
		}
	}
	setSealed(protected.ID, "false")
	drain(day, 1)
	protectedRuns := runs(startRule.ID)
	if len(protectedRuns) != 3 || protectedRuns[0].SourceRecordID != protected.ID || protectedRuns[0].Status != "succeeded" {
		t.Fatalf("restricted date was consumed before the application could read its record: %+v", protectedRuns)
	}
	setPlan(protected.ID, protectedPlan.Revision)
	act(record.ID, "intake", 1, "confirm", "")
	drain(day, 0)

	replanned := due.AddDate(0, 0, 1)
	setPlan(record.ID, plan.Revision, nodePlan("review", day, replanned))
	got := preview(dueRule.ID, record.ID, "")
	if got.ScheduledFor == nil || !got.ScheduledFor.Equal(replanned) || got.SourceNodeID != "review" {
		t.Fatalf("preview did not follow latest scoped plan: %+v", got)
	}
	if got := preview(dueRule.ID, record.ID, "intake"); got.ScheduledFor != nil || got.SourceNodeID != "" {
		t.Fatalf("preview selected a node outside the rule: %+v", got)
	}
	drain(due, 0)
	drain(replanned, 1)
	dueRuns := runs(dueRule.ID)
	if len(dueRuns) != 1 || dueRuns[0].SourceNodeID != "review" {
		t.Fatalf("specific node selector did not scope the due rule: %+v", dueRuns)
	}
	act(record.ID, "review", 1, "confirm", "")
	for _, active := range []automationmodel.AutomationRule{startRule, dueRule} {
		_, err = world.Automation.PauseAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, active.ID, active.Revision)
		must(t, err)
	}

	reopened := newRecord("节点退回后重新排期")
	yesterday := day.AddDate(0, 0, -4)
	reopenedPlan := setPlan(reopened.ID, 0, nodePlan("intake", yesterday, yesterday), nodePlan("review", yesterday, yesterday))
	act(reopened.ID, "intake", 1, "confirm", "")
	flow := act(reopened.ID, "review", 1, "return", "intake")
	if workflowBatchAttempt(t, flow, "intake", 2).InvalidatedAt != nil {
		t.Fatal("reopened node did not get a current second attempt")
	}
	reopenRule := putRule("reopened-date", "node_planned_start")
	// Model a long-running rule without waiting for a historic wall-clock date.
	_, err = db.ExecContext(ctx, "UPDATE automation_rule_revisions SET created_at=$4 WHERE tenant_id=$1 AND project_id=$2 AND rule_id=$3",
		admin.TenantID, project.ID, reopenRule.ID, yesterday.Add(-time.Hour))
	must(t, err)
	if got := preview(reopenRule.ID, reopened.ID, "intake"); got.ScheduledFor != nil {
		t.Fatalf("old plan date was offered for a reopened node: %+v", got)
	}
	drain(day, 0)
	setPlan(reopened.ID, reopenedPlan.Revision, nodePlan("intake", day, day), nodePlan("review", day, day))
	if got := preview(reopenRule.ID, reopened.ID, "review"); got.SourceNodeAttempt != 2 ||
		got.ScheduledFor == nil || !got.ScheduledFor.Equal(day) {
		t.Fatalf("prospective reopened node lost its planned date: %+v", got)
	}
	advanced, err := world.Automation.RunNextDeadlineAutomation(ctx, day)
	must(t, err)
	if !advanced {
		t.Fatal("reopened intake did not execute")
	}
	act(reopened.ID, "intake", 2, "confirm", "")
	// Simulate a worker that catches up after the prospective review activated.
	openedLater := day.Add(time.Hour)
	_, err = db.ExecContext(ctx, "UPDATE record_node_attempts SET snapshot=jsonb_set(snapshot,'{openedAt}',to_jsonb($4::text)) "+
		"WHERE tenant_id=$1 AND project_id=$2 AND record_id=$3 AND node_id='review' AND attempt=2",
		admin.TenantID, project.ID, reopened.ID, openedLater.Format(time.RFC3339))
	must(t, err)
	drain(openedLater, 1)
	for _, run := range runs(reopenRule.ID) {
		if run.SourceRecordID != reopened.ID || run.SourceNodeAttempt != 2 {
			t.Fatalf("reopened attempt lost independent deduplication identity: %+v", run)
		}
	}
	drain(openedLater, 0)

	pinned := newRecord("变更流程前保存节点排期")
	setPlan(pinned.ID, 0, nodePlan("intake", due, due), nodePlan("review", replanned, replanned))
	oldReview := putRule("pinned-review", "node_planned_due", "review")
	currentDraft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	nextDraft := currentDraft.Configuration
	nextDraft.Workflows[0].NodeFlow.Nodes[1].ID = "quality-review"
	nextDraft.Workflows[0].NodeFlow.Edges[0].To = "quality-review"
	adopted, err := publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, nextDraft)
	must(t, err)
	if got := preview(reopenRule.ID, pinned.ID, "intake"); got.ScheduledFor == nil || !got.ScheduledFor.Equal(due) {
		t.Fatalf("adoption prematurely removed the pinned plan: %+v", got)
	}
	if got := preview(oldReview.ID, pinned.ID, "review"); got.Status != "would_apply" ||
		got.ScheduledFor == nil || !got.ScheduledFor.Equal(replanned) {
		t.Fatalf("removing a node in the adopted definition invalidated an eligible pinned plan: %+v", got)
	}
	_, err = world.Automation.PauseAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, oldReview.ID, oldReview.Revision)
	must(t, err)
	migration := workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: adopted.Revision,
		Records:                []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: pinned.ID, ExpectedRevision: currentWorkItemRevision(t, world, admin, project.ID, pinned.ID)}},
	}
	migrating, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, migration)
	must(t, err)
	_, err = world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, migration, migrating.PreviewHash)
	must(t, err)
	if got := preview(reopenRule.ID, pinned.ID, "intake"); got.ScheduledFor != nil {
		t.Fatalf("obsolete plan became visible after changing the workflow pin: %+v", got)
	}
	drain(due, 0)
	setPlan(pinned.ID, 1, nodePlan("intake", due, due))
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID))
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	drain(due, 0)
	if len(runs(reopenRule.ID)) != 2 {
		t.Fatal("revoked grant produced another node receipt")
	}
}
