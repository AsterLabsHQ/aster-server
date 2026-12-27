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
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecurringDeadlineAutomationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "循环期限自动化")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: "allow_run", Key: "allow_run", Name: "允许处理", Kind: "boolean"},
		configmodel.ProjectField{ID: "stop", Key: "stop", Name: "停止循环", Kind: "boolean"},
		configmodel.ProjectField{ID: "secret_stop", Key: "secret_stop", Name: "内部停止标记", Kind: "boolean"},
	)
	definition.Types[1].RoleIDs = []string{"qa"}
	definition.Types[1].FieldBindings = []configmodel.ProjectFieldBinding{
		{FieldID: "evidence"}, {FieldID: "allow_run"}, {FieldID: "stop"}, {FieldID: "secret_stop", ReadRoleIDs: []string{"qa"}},
	}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "日期循环验收", SpaceID: space.ID}, definition)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := automationmodel.ExecutorScopes()
	installed := installAutomationApp(t, world, admin, project, "循环日期执行者", "editor", scopes)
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
	day := time.Now().UTC().AddDate(0, 0, 5).Truncate(24 * time.Hour)
	create := func(title string, sourceDate time.Time) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "issue", Title: title, Schedule: &workitemmodel.Schedule{DueDate: sourceDate.Format(time.DateOnly)},
		}, "")
		must(t, err)
		return record
	}
	active := create("启用规则前创建的工作项", day)
	old := create("启用前已错过首期的工作项", day.AddDate(0, 0, -30))
	deadline := &automationmodel.AutomationDeadline{Source: "planned_due_date", OffsetDays: -2, LocalTime: "08:00", TimeZone: "UTC",
		Recurrence: &automationmodel.AutomationDeadlineRecurrence{EveryDays: 2,
			StopWhen: []automationmodel.AutomationCondition{{FieldID: "stop", Operator: "eq", Value: json.RawMessage("true")}}}}
	input := automationmodel.AutomationRuleInput{Name: "临期循环", InstallationID: installed.Installation.ID, Enabled: true,
		Trigger:    automationmodel.AutomationTrigger{EventType: "work_item.date_reached", TypeID: "issue", Deadline: deadline},
		Conditions: []automationmodel.AutomationCondition{{FieldID: "allow_run", Operator: "eq", Value: json.RawMessage("true")}},
		Actions:    []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"已处理日期循环"`)}}},
	}
	invalid := input
	invalidTrigger := *deadline
	invalidTrigger.Recurrence = &automationmodel.AutomationDeadlineRecurrence{EveryDays: 2,
		StopWhen: []automationmodel.AutomationCondition{{FieldID: "secret_stop", Operator: "eq", Value: json.RawMessage("true")}}}
	invalid.Trigger.Deadline = &invalidTrigger
	request(http.MethodPut, "private-stop", invalid, http.StatusBadRequest)
	const ruleID = "recurring-deadline"
	put := func() automationmodel.AutomationRule {
		t.Helper()
		var rule automationmodel.AutomationRule
		must(t, json.Unmarshal(request(http.MethodPut, ruleID, input, http.StatusOK), &rule))
		input.ExpectedRevision = rule.Revision
		return rule
	}
	rule := put()
	if recurrence := rule.Trigger.Deadline.Recurrence; recurrence == nil || recurrence.EveryDays != 2 || len(recurrence.StopWhen) != 1 {
		t.Fatalf("rule lost recurrence configuration: %+v", rule.Trigger)
	}
	preview := func(id string) automationmodel.AutomationPreview {
		t.Helper()
		var result automationmodel.AutomationPreview
		must(t, json.Unmarshal(request(http.MethodPost, ruleID+":preview", automationmodel.AutomationPreviewInput{RecordID: id}, http.StatusOK), &result))
		return result
	}
	runs := func() []automationmodel.AutomationRun {
		t.Helper()
		var result automationmodel.AutomationRunPage
		must(t, json.Unmarshal(request(http.MethodGet, ruleID+"/runs", nil, http.StatusOK), &result))
		return result.Items
	}
	drain := func(at time.Time) {
		t.Helper()
		for range 8 {
			advanced, err := world.Automation.RunNextRecurringDeadlineAutomation(ctx, at)
			must(t, err)
			if !advanced {
				return
			}
		}
		t.Fatalf("recurrence queue kept selecting candidates at %v", at)
	}
	assertRun := func(count int, at time.Time, phase, status, reason string) automationmodel.AutomationRun {
		t.Helper()
		items := runs()
		if len(items) != count {
			t.Fatalf("got %d recurring receipts, want %d: %+v", len(items), count, items)
		}
		latest := items[0]
		if latest.SourceRecordID != active.ID || latest.EventID != "" || latest.ScheduledFor == nil ||
			!latest.ScheduledFor.Equal(at) || latest.OccurrenceDate != at.Format(time.DateOnly) || latest.DatePhase != phase ||
			latest.Status != status || latest.ReasonCode != reason {
			t.Fatalf("wrong recurring receipt at %v: %+v", at, latest)
		}
		return latest
	}
	get := func() workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, active.ID)
		must(t, err)
		return record
	}
	setBoolean := func(field string, value bool) {
		t.Helper()
		encoded, err := json.Marshal(value)
		must(t, err)
		_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, active.ID, workitemtx.UpdateRecordTxInput{
			Revision: get().Revision, Values: map[string]json.RawMessage{field: encoded},
		})
		must(t, err)
	}
	early := day.AddDate(0, 0, -2).Add(8 * time.Hour)
	result := preview(active.ID)
	if result.Status != "skipped" || result.ReasonCode != "conditions_not_met" || result.ScheduledFor == nil ||
		!result.ScheduledFor.Equal(early) || result.OccurrenceDate != early.Format(time.DateOnly) || result.DatePhase != "early" {
		t.Fatalf("preview did not resolve the first occurrence: %+v", result)
	}
	if result := preview(old.ID); result.Status == "would_apply" || result.ScheduledFor != nil {
		t.Fatalf("rule offered a backfill for a deadline whose first slot predated activation: %+v", result)
	}
	drain(early.Add(-time.Microsecond))
	if items := runs(); len(items) != 0 {
		t.Fatalf("due work ran prematurely: %+v", items)
	}
	workers := make(chan error, 4)
	for range cap(workers) {
		go func() {
			_, err := world.Automation.RunNextRecurringDeadlineAutomation(ctx, early)
			workers <- err
		}()
	}
	for range cap(workers) {
		must(t, <-workers)
	}
	drain(early)
	assertRun(1, early, "early", "skipped", "conditions_not_met")
	setBoolean("allow_run", true)
	deadline.LocalTime = "13:00"
	rule = put()
	drain(early.Add(5 * time.Hour))
	assertRun(1, early, "early", "skipped", "conditions_not_met")

	paused, err := world.Automation.PauseAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, rule.Revision)
	must(t, err)
	input.ExpectedRevision = paused.Revision
	due := day.Add(13 * time.Hour)
	drain(due)
	assertRun(1, early, "early", "skipped", "conditions_not_met")
	rule = put()
	if result := preview(active.ID); result.ScheduledFor == nil || !result.ScheduledFor.Equal(due) || result.DatePhase != "due" {
		t.Fatalf("resume did not retain the next unconsumed date with the changed clock: %+v", result)
	}
	drain(due)
	if receipt := assertRun(2, due, "due", "succeeded", ""); receipt.RuleRevision != rule.Revision {
		t.Fatalf("receipt lost the actual running revision: %+v", receipt)
	}
	if get().Values["evidence"] == nil {
		t.Fatal("successful recurring occurrence did not apply its action")
	}
	paused, err = world.Automation.PauseAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, rule.Revision)
	must(t, err)
	input.ExpectedRevision = paused.Revision
	rule = put()
	// Observe one scheduled date in the paused period without advancing the database wall clock.
	_, err = db.ExecContext(ctx, `UPDATE automation_rule_revisions SET recurrence_active_since=$5
		WHERE (tenant_id,project_id,rule_id,revision)=($1,$2,$3,$4)`, admin.TenantID, project.ID, rule.ID, rule.Revision, due.AddDate(0, 0, 3))
	must(t, err)
	drain(due.AddDate(0, 0, 2))
	assertRun(2, due, "due", "succeeded", "")
	if result := preview(active.ID); result.ScheduledFor == nil || !result.ScheduledFor.Equal(due.AddDate(0, 0, 4)) {
		t.Fatalf("preview included a slot during the pause: %+v", result)
	}

	later := due.AddDate(0, 0, 8)
	drain(later)
	assertRun(3, later, "late", "succeeded", "")
	setBoolean("stop", true)
	if result := preview(active.ID); result.Status != "skipped" || result.ReasonCode != "recurrence_stopped" {
		t.Fatalf("preview did not explain matching stop conditions: %+v", result)
	}
	drain(later.AddDate(0, 0, 2))
	assertRun(3, later, "late", "succeeded", "")
	setBoolean("stop", false)
	drain(later.AddDate(0, 0, 4))
	assertRun(3, later, "late", "succeeded", "")

	rescheduled := day.AddDate(0, 0, 18)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, active.ID, workitemtx.UpdateRecordTxInput{
		Revision: get().Revision, Schedule: &workitemmodel.Schedule{DueDate: rescheduled.Format(time.DateOnly)},
	})
	must(t, err)
	terminal := create("已完成的工作项不启动循环", rescheduled)
	reviewing, closed := "reviewing", "closed"
	terminal, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, terminal.ID, workitemtx.UpdateRecordTxInput{
		Revision: terminal.Revision, Status: &reviewing, Values: map[string]json.RawMessage{"allow_run": json.RawMessage("true")},
	})
	must(t, err)
	terminal, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, terminal.ID, workitemtx.UpdateRecordTxInput{Revision: terminal.Revision, Status: &closed})
	must(t, err)
	if result := preview(terminal.ID); result.Status != "skipped" || result.ReasonCode != "recurrence_stopped" {
		t.Fatalf("completed work item remained eligible: %+v", result)
	}
	newFirst := rescheduled.AddDate(0, 0, -2).Add(13 * time.Hour)
	drain(newFirst)
	assertRun(4, newFirst, "early", "succeeded", "")
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installed.Installation.ID, project.ID))
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installed.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	drain(newFirst.AddDate(0, 0, 2))
	assertRun(4, newFirst, "early", "succeeded", "")

	activationDay := rescheduled.AddDate(0, 0, 5)
	pending := create("变更未执行首期的钟点", activationDay)
	for _, test := range []struct {
		id, before, after string
		wantFirst         time.Time
	}{
		{"pending-clock-earlier", "13:00", "08:00", activationDay.AddDate(0, 0, 1).Add(8 * time.Hour)},
		{"pending-clock-later", "08:00", "13:00", time.Time{}},
	} {
		pendingDeadline := &automationmodel.AutomationDeadline{Source: "planned_due_date", LocalTime: test.before, TimeZone: "UTC",
			Recurrence: &automationmodel.AutomationDeadlineRecurrence{EveryDays: 1}}
		pendingInput := automationmodel.AutomationRuleInput{Name: test.id, Enabled: true, InstallationID: installed.Installation.ID,
			Trigger: automationmodel.AutomationTrigger{EventType: "work_item.date_reached", TypeID: "issue", Deadline: pendingDeadline}, Actions: input.Actions}
		before, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, test.id, pendingInput)
		must(t, err)
		// Put the activation cutoff between the two clock settings without waiting for the local day.
		_, err = db.ExecContext(ctx, `UPDATE automation_rule_revisions SET recurrence_started_at=$5,recurrence_active_since=$5
			WHERE (tenant_id,project_id,rule_id,revision)=($1,$2,$3,$4)`,
			admin.TenantID, project.ID, test.id, before.Revision, activationDay.Add(10*time.Hour))
		must(t, err)
		pendingDeadline.LocalTime = test.after
		pendingInput.ExpectedRevision = before.Revision
		after, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, test.id, pendingInput)
		must(t, err)
		out, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, test.id, automationmodel.AutomationPreviewInput{RecordID: pending.ID})
		must(t, err)
		if test.wantFirst.IsZero() {
			if out.Status == "would_apply" || out.ScheduledFor != nil {
				t.Fatalf("clock edit revived a source that had missed activation: %+v", out)
			}
			drain(activationDay.AddDate(0, 0, 2))
		} else {
			if out.Status != "would_apply" || out.ScheduledFor == nil || !out.ScheduledFor.Equal(test.wantFirst) {
				t.Fatalf("clock edit lost the first upcoming occurrence: %+v", out)
			}
			drain(activationDay.Add(13 * time.Hour))
			drain(test.wantFirst)
		}
		page, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, test.id, automationmodel.RecordPageQuery{})
		must(t, err)
		if test.wantFirst.IsZero() {
			if len(page.Items) != 0 {
				t.Fatalf("clock edit revived an ineligible series: %+v", page.Items)
			}
		} else if len(page.Items) != 1 || page.Items[0].SourceRecordID != pending.ID || page.Items[0].ScheduledFor == nil ||
			!page.Items[0].ScheduledFor.Equal(test.wantFirst) {
			t.Fatalf("clock edit produced an unexpected set of occurrences: %+v", page.Items)
		}
		_, err = world.Automation.PauseAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, test.id, after.Revision)
		must(t, err)
	}
}

func TestRecurringNodeDeadlineAutomationOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "循环节点排期自动化")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	graph := definition.Workflows[0].NodeFlow
	graph.Nodes[1].ReturnToNodeIDs = []string{"intake"}
	graph.Nodes = append(graph.Nodes, configmodel.ProjectWorkflowNode{ID: "handoff", Name: "交接", Completion: "any", RoleIDs: []string{"qa"}})
	graph.Edges = append(graph.Edges, configmodel.ProjectNodeEdge{From: "intake", To: "handoff"})
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "节点循环日期验收", SpaceID: space.ID}, definition)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := automationmodel.ExecutorScopes()
	installed := installAutomationApp(t, world, admin, project, "节点循环执行者", "editor", scopes)
	location, err := time.LoadLocation("America/New_York")
	must(t, err)
	rule, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "recurring-node", automationmodel.AutomationRuleInput{
		Name: "复核节点日期循环", Enabled: true, InstallationID: installed.Installation.ID,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.date_reached", TypeID: "delivery", WorkflowID: "delivery-flow", NodeIDs: []string{"review"},
			Deadline: &automationmodel.AutomationDeadline{Source: "node_planned_due", LocalTime: "08:00", TimeZone: location.String(),
				Recurrence: &automationmodel.AutomationDeadlineRecurrence{EveryDays: 1}}},
		Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"节点循环已完成"`)}}},
	})
	must(t, err)
	local := time.Now().In(location).AddDate(0, 0, 4)
	first := time.Date(local.Year(), local.Month(), local.Day(), 8, 0, 0, 0, location)
	for range 370 {
		if first.AddDate(0, 0, 1).Sub(first) < 24*time.Hour {
			break
		}
		first = first.AddDate(0, 0, 1)
	}
	second := first.AddDate(0, 0, 1)
	if second.Sub(first) != 23*time.Hour {
		t.Fatalf("test could not locate the next DST advance: %v to %v", first, second)
	}
	create := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "delivery", Title: title, RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "qa": {admin.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	setPlan := func(id string, revision int64, day time.Time) {
		t.Helper()
		_, err := world.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, id, planningmodel.UpdateRecordPlanInput{
			RecordRevision: automationPlanRootRevision(t, world, admin, project.ID, id), SettingsRevision: automationPlanSettingsRevision(t, world, admin, project.ID, id), RecordPlanSettings: planningmodel.RecordPlanSettings{Revision: revision,
				NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{NodeID: "review", Schedule: planningmodel.Schedule{DueDate: day.Format(time.DateOnly)}}}},
		})
		must(t, err)
	}
	act := func(id, node, action string, attempt int) workitemmodel.RecordNodeFlow {
		t.Helper()
		current, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, id)
		must(t, err)
		input := workitemmodel.RecordNodeActionInput{Action: action, Revision: requireNodeState(t, current, node, "active").ActionRevision, Attempt: attempt}
		if action == "return" {
			input.TargetNodeID, input.Reason = "intake", "需要重新开始"
		}
		result, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, id, node, input)
		must(t, err)
		return result
	}
	drain := func(at time.Time) {
		t.Helper()
		for range 5 {
			advanced, err := world.Automation.RunNextRecurringDeadlineAutomation(ctx, at)
			must(t, err)
			if !advanced {
				return
			}
		}
		t.Fatalf("node recurrence queue never drained at %s", at)
	}
	assertLatest := func(count int, recordID string, attempt int, at time.Time, phase string) {
		t.Helper()
		page, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, automationmodel.RecordPageQuery{})
		must(t, err)
		if len(page.Items) != count {
			t.Fatalf("got %d node recurrence receipts, want %d: %+v", len(page.Items), count, page.Items)
		}
		latest := page.Items[0]
		if latest.SourceRecordID != recordID || latest.SourceNodeID != "review" || latest.SourceNodeAttempt != attempt ||
			latest.ScheduledFor == nil || !latest.ScheduledFor.Equal(at) || latest.OccurrenceDate != at.Format(time.DateOnly) ||
			latest.DatePhase != phase || latest.Status != "succeeded" {
			t.Fatalf("unexpected node recurrence receipt: %+v", latest)
		}
	}
	record := create("跨夏令时的节点期限")
	act(record.ID, "intake", "confirm", 1)
	setPlan(record.ID, 0, first)
	drain(first)
	assertLatest(1, record.ID, 1, first, "due")
	drain(second)
	assertLatest(2, record.ID, 1, second, "late")
	flow := act(record.ID, "review", "confirm", 1)
	if workflowBatchAttempt(t, flow, "handoff", 1).State != "active" {
		t.Fatal("test fixture unexpectedly completed the entire workflow")
	}
	drain(second.AddDate(0, 0, 1))
	assertLatest(2, record.ID, 1, second, "late")

	reopened := create("退回并重新排期的节点期限")
	act(reopened.ID, "intake", "confirm", 1)
	original := second.AddDate(0, 0, 4)
	setPlan(reopened.ID, 0, original)
	firstSeenAfterOutage := original.AddDate(0, 0, 9)
	drain(firstSeenAfterOutage)
	assertLatest(3, reopened.ID, 1, firstSeenAfterOutage, "late")
	act(reopened.ID, "review", "return", 1)
	act(reopened.ID, "intake", "confirm", 2)
	rescheduled := firstSeenAfterOutage.AddDate(0, 0, 2)
	setPlan(reopened.ID, 1, rescheduled)
	drain(firstSeenAfterOutage.AddDate(0, 0, 1))
	assertLatest(3, reopened.ID, 1, firstSeenAfterOutage, "late")
	drain(rescheduled)
	assertLatest(4, reopened.ID, 2, rescheduled, "due")
}
