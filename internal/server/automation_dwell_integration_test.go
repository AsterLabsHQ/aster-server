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
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationDwellOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "停留触发空间")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Workflows[0].NodeFlow.Nodes[1].ReturnToNodeIDs = []string{"intake"}
	definition.Types[1].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "evidence"}}
	definition.Workflows[1].Transitions = append(definition.Workflows[1].Transitions,
		configmodel.ProjectWorkflowTransition{From: "reviewing", To: "open"})
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "停留自动化验收", SpaceID: space.ID}, definition)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := automationmodel.ExecutorScopes()
	credential := installAutomationApp(t, world, admin, project, "停留时长执行者", "editor", scopes)

	server := memberTestHandler(t, world, admin, api.Config{})
	request := func(method, route string, input any, status int) []byte {
		t.Helper()
		var body []byte
		if input != nil {
			var err error
			body, err = json.Marshal(input)
			must(t, err)
		}
		req := httptest.NewRequest(method, "/open/v1/projects/"+project.ID+"/automation-rules/"+route, bytes.NewReader(body))
		if input != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("%s %s: status %d, want %d: %s", method, route, response.Code, status, response.Body)
		}
		return response.Body.Bytes()
	}
	rule := func(name string, trigger automationmodel.AutomationTrigger) automationmodel.AutomationRuleInput {
		return automationmodel.AutomationRuleInput{
			Name: name, Enabled: true, InstallationID: credential.Installation.ID, Trigger: trigger,
			Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage("\"已达停留时长\"")}}},
		}
	}
	const duration = 2 * time.Minute
	statusTrigger := automationmodel.AutomationTrigger{
		EventType: "work_item.dwell_elapsed", TypeID: "issue", StatusID: "reviewing",
		Dwell: &automationmodel.AutomationDwell{Source: "status", DurationMinutes: 2},
	}
	nodeTrigger := automationmodel.AutomationTrigger{
		EventType: "work_item.dwell_elapsed", TypeID: "delivery", WorkflowID: "delivery-flow",
		Dwell: &automationmodel.AutomationDwell{Source: "node", DurationMinutes: 2},
	}
	invalid := statusTrigger
	invalid.StatusID = "closed"
	request(http.MethodPut, "invalid-terminal", rule("完成状态", invalid), http.StatusBadRequest)
	request(http.MethodPut, "node-dwell", rule("交付节点停留", nodeTrigger), http.StatusOK)

	create := func(kind, title string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}
		if kind == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {admin.MemberID}, "qa": {admin.MemberID}}
		}
		result, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, "")
		must(t, err)
		return result
	}
	get := func(id string) workitemmodel.Record {
		t.Helper()
		item, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, id)
		must(t, err)
		return item
	}
	move := func(record workitemmodel.Record, status string) workitemmodel.Record {
		t.Helper()
		changed, err := world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &status})
		must(t, err)
		return changed
	}
	preview := func(ruleID, recordID, nodeID string) automationmodel.AutomationPreview {
		t.Helper()
		params := map[string]string{"recordId": recordID}
		if nodeID != "" {
			params["nodeId"] = nodeID
		}
		var out automationmodel.AutomationPreview
		must(t, json.Unmarshal(request(http.MethodPost, ruleID+":preview", params, http.StatusOK), &out))
		return out
	}
	next := func(at time.Time, expected bool) {
		t.Helper()
		didRun, err := world.Automation.RunNextDwellAutomation(ctx, at)
		must(t, err)
		if didRun != expected {
			t.Fatalf("worker at %s reported %t, want %t", at, didRun, expected)
		}
	}
	runs := func(ruleID string) []automationmodel.AutomationRun {
		t.Helper()
		var out automationmodel.AutomationRunPage
		must(t, json.Unmarshal(request(http.MethodGet, ruleID+"/runs", nil, http.StatusOK), &out))
		return out.Items
	}
	assertPreview := func(out automationmodel.AutomationPreview) time.Time {
		t.Helper()
		if out.Status != "would_apply" || out.SourceEnteredAt == nil || out.ScheduledFor == nil ||
			!out.SourceEnteredAt.Add(duration).Equal(*out.ScheduledFor) || out.EventID != "" {
			t.Fatalf("invalid dwell preview: %+v", out)
		}
		return *out.SourceEnteredAt
	}

	old := move(create("issue", "规则启用前已达到阈值"), "reviewing")
	// Backdate this fixture so elapsed time crosses the threshold before the rule is installed.
	_, err = db.ExecContext(ctx, `UPDATE records SET created_at = created_at - INTERVAL '10 minutes',
		status_entered_at = status_entered_at - INTERVAL '10 minutes'
		WHERE (tenant_id, project_id, id) = ($1,$2,$3)`, admin.TenantID, project.ID, old.ID)
	must(t, err)
	request(http.MethodPut, "status-dwell", rule("验证状态停留", statusTrigger), http.StatusOK)
	preActivation := preview("status-dwell", old.ID, "")
	if preActivation.Status != "skipped" || preActivation.ReasonCode != "dwell_elapsed_before_activation" ||
		preActivation.SourceEnteredAt == nil || preActivation.ScheduledFor == nil ||
		!preActivation.SourceEnteredAt.Add(duration).Equal(*preActivation.ScheduledFor) {
		t.Fatalf("preview did not explain why an earlier threshold is ignored: %+v", preActivation)
	}
	next(time.Now(), false)

	record := create("issue", "普通编辑不重置状态停留")
	request(http.MethodPost, "status-dwell:preview", map[string]string{"recordId": record.ID, "nodeId": "intake"}, http.StatusBadRequest)
	record = move(record, "reviewing")
	first := preview("status-dwell", record.ID, "")
	firstAt := assertPreview(first)
	if first.SourceStatusID != "reviewing" || first.SourceNodeID != "" {
		t.Fatalf("status preview exposed incorrect source metadata: %+v", first)
	}
	editedTitle := "关闭截止前改名"
	record, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Title: &editedTitle})
	must(t, err)
	if unchanged := assertPreview(preview("status-dwell", record.ID, "")); !unchanged.Equal(firstAt) {
		t.Fatal("editing an unrelated field restarted the status clock")
	}
	next(firstAt.Add(duration-time.Microsecond), false)
	record, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, lifecycleFixtureRevision(t, world, admin, project.ID, record.ID), true)
	must(t, err)
	next(firstAt.Add(duration), false)
	record, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, lifecycleFixtureRevision(t, world, admin, project.ID, record.ID), false)
	must(t, err)
	if unchanged := assertPreview(preview("status-dwell", record.ID, "")); !unchanged.Equal(firstAt) {
		t.Fatal("restoring the work item restarted the status clock")
	}
	next(firstAt.Add(duration), true)
	next(firstAt.Add(duration), false)
	if get(record.ID).Values["evidence"] == nil {
		t.Fatal("first status dwell did not apply its action")
	}
	record = move(get(record.ID), "open")
	record = move(record, "reviewing")
	secondAt := assertPreview(preview("status-dwell", record.ID, ""))
	if !secondAt.After(firstAt) {
		t.Fatal("reentering an earlier status reused its first clock")
	}
	next(secondAt.Add(duration), true)
	next(secondAt.Add(duration), false)
	statusRuns := runs("status-dwell")
	if len(statusRuns) != 2 || statusRuns[0].SourceEnteredAt == nil || !statusRuns[0].SourceEnteredAt.Equal(secondAt) ||
		statusRuns[0].SourceStatusID != "reviewing" || statusRuns[0].SourceNodeAttempt != 0 {
		t.Fatalf("status episodes did not get independently scoped receipts: %+v", statusRuns)
	}
	finished := move(move(create("issue", "先离开状态"), "reviewing"), "closed")
	if out := preview("status-dwell", finished.ID, ""); out.ScheduledFor != nil {
		t.Fatalf("an exited status retained an eligibility clock: %+v", out)
	}
	next(time.Now().Add(duration+time.Second), false)

	nodeRecord := create("delivery", "节点退回产生新一轮停留")
	act := func(node string, attempt int, action, target string) {
		t.Helper()
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, nodeRecord.ID)
		must(t, err)
		input := workitemmodel.RecordNodeActionInput{Revision: requireNodeState(t, flow, node, "active").ActionRevision, Attempt: attempt, Action: action, TargetNodeID: target}
		if action == "return" {
			input.Reason = "需要重新核查"
		}
		_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, nodeRecord.ID, node, input)
		must(t, err)
	}
	if out := preview("node-dwell", nodeRecord.ID, "review"); out.ScheduledFor != nil {
		t.Fatalf("inactive node started a dwell clock: %+v", out)
	}
	firstNode := preview("node-dwell", nodeRecord.ID, "")
	firstNodeAt := assertPreview(firstNode)
	if firstNode.SourceNodeID != "intake" || firstNode.SourceNodeAttempt != 1 || firstNode.SourceStatusID != "" {
		t.Fatalf("node preview exposed incorrect source metadata: %+v", firstNode)
	}
	next(firstNodeAt.Add(duration), true)
	act("intake", 1, "confirm", "")
	review := preview("node-dwell", nodeRecord.ID, "")
	assertPreview(review)
	if review.SourceNodeID != "review" {
		t.Fatalf("preview did not choose the current active node: %+v", review)
	}
	act("review", 1, "return", "intake")
	reopened := preview("node-dwell", nodeRecord.ID, "intake")
	reopenedAt := assertPreview(reopened)
	if reopened.SourceNodeAttempt != 2 || !reopenedAt.After(firstNodeAt) {
		t.Fatalf("return reused an invalidated episode: %+v", reopened)
	}
	next(reopenedAt.Add(duration), true)
	next(reopenedAt.Add(duration), false)
	nodeRuns := runs("node-dwell")
	if len(nodeRuns) != 2 || nodeRuns[0].SourceNodeID != "intake" || nodeRuns[0].SourceNodeAttempt != 2 ||
		nodeRuns[0].SourceEnteredAt == nil || !nodeRuns[0].SourceEnteredAt.Equal(reopenedAt) {
		t.Fatalf("inactive or invalidated node attempt ran: %+v", nodeRuns)
	}
	act("intake", 2, "confirm", "")
	act("review", 2, "confirm", "")
	next(time.Now().Add(duration+time.Second), false)

	currentDraft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	nextDraft := currentDraft.Configuration
	nextDraft.Workflows[1].Name = "缺陷流程新版"
	nextDraft.Workflows[1].Statuses[0].Name += "（新版）"
	adopted, err := publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, admin), project.ID, nextDraft)
	must(t, err)
	if !assertPreview(preview("status-dwell", record.ID, "")).Equal(secondAt) {
		t.Fatal("adopting a release restarted an in-flight record's clock")
	}
	migration := workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: adopted.Revision,
		Records:                []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, world, admin, project.ID, record.ID)}},
	}
	proposed, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, migration)
	must(t, err)
	_, err = world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, migration, proposed.PreviewHash)
	must(t, err)
	migratedAt := assertPreview(preview("status-dwell", record.ID, ""))
	if !migratedAt.After(secondAt) {
		t.Fatal("migrating to a new pinned flow left the old status entry clock active")
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	next(migratedAt.Add(duration), false)
	if len(runs("status-dwell")) != 2 {
		t.Fatal("regrant revived dwell under an older installation authorization")
	}
	var published int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.dwell_elapsed'",
		admin.TenantID, project.ID).Scan(&published))
	if published != 0 {
		t.Fatal("an internal scheduled source appeared as a customer event")
	}
}

func TestAutomationDwellSkipsTerminatedAndFrozenOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "终止停留空间")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Types[1].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "evidence"}}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "终止停留自动化", SpaceID: space.ID,
	}, definition)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	credential := installAutomationApp(t, world, admin, project, "停留终止执行者", "editor", automationmodel.ExecutorScopes())

	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "term-dwell", automationmodel.AutomationRuleInput{
		Name: "终止跳过停留", Enabled: true, InstallationID: credential.Installation.ID,
		Trigger: automationmodel.AutomationTrigger{
			EventType: "work_item.dwell_elapsed", TypeID: "issue", StatusID: "reviewing",
			Dwell: &automationmodel.AutomationDwell{Source: "status", DurationMinutes: 2},
		},
		Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"停留触发"`)}}},
	})
	must(t, err)

	adminAct := workItemActorForAPITest(t, admin)
	rec, err := world.WorkItems.CreateWorkItem(ctx, adminAct, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "终止后跳过停留"}, "")
	must(t, err)
	reviewing := "reviewing"
	rec, err = world.WorkItems.UpdateRecord(ctx, adminAct, project.ID, rec.ID, workitemtx.UpdateRecordTxInput{Revision: rec.Revision, Status: &reviewing})
	must(t, err)
	_, err = world.WorkItems.TerminateRecord(ctx, adminAct, project.ID, rec.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, rec.ID),
	})
	must(t, err)

	afterDwell := time.Now().UTC().Add(5 * time.Minute)
	worked, err := world.Automation.RunNextDwellAutomation(ctx, afterDwell)
	must(t, err)
	if worked {
		t.Fatal("dwell automation ran on a terminated work item")
	}

	_, err = world.WorkItems.FreezeRecord(ctx, adminAct, project.ID, rec.ID, workitemmodel.FreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, rec.ID),
	})
	must(t, err)
	_, err = world.WorkItems.ResumeRecord(ctx, adminAct, project.ID, rec.ID, workitemmodel.ResumeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, rec.ID),
	})
	must(t, err)
	worked, err = world.Automation.RunNextDwellAutomation(ctx, afterDwell)
	must(t, err)
	if worked {
		t.Fatal("dwell automation ran on a frozen work item")
	}
	_, err = world.WorkItems.UnfreezeRecord(ctx, adminAct, project.ID, rec.ID, workitemmodel.UnfreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, rec.ID),
	})
	must(t, err)
	worked, err = world.Automation.RunNextDwellAutomation(ctx, afterDwell)
	must(t, err)
	if !worked {
		t.Fatal("dwell automation did not run after resuming the work item")
	}
	worked, err = world.Automation.RunNextDwellAutomation(ctx, afterDwell)
	must(t, err)
	if worked {
		t.Fatal("dwell automation triggered more than once after resume")
	}
	after, err := world.WorkItems.Record(ctx, adminAct, project.ID, rec.ID)
	must(t, err)
	if string(after.Values["evidence"]) != `"停留触发"` {
		t.Fatalf("resumed dwell action did not update evidence: %s", after.Values["evidence"])
	}
}
