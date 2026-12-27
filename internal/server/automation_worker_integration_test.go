package server_test

import (
	"encoding/json"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationWorkerOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "自动化运行测试")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[0].DetailFormID = "automation_detail"
	draft.Forms = append(draft.Forms, configmodel.ProjectForm{ID: "automation_detail", Key: "automation_detail", Name: "详情", TypeID: "bug", Context: "detail",
		Fields: []configmodel.ProjectFormField{{FieldID: "evidence", RequiredWhen: &configmodel.ProjectFormCondition{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)}}},
	})
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "自动化运行", SpaceID: space.ID}, draft)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{"events:read", "work_items:read", "work_items:write"}
	app, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "执行身份", Visibility: "private", Scopes: scopes})
	must(t, err)
	install, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	installationID := install.Installation.ID
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)

	makeBug := func(title, priority string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title,
			Values: map[string]json.RawMessage{"priority": json.RawMessage(priority)}}, "")
		must(t, err)
		return record
	}
	old := makeBug("启用前创建", `"urgent"`)
	trigger := automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"}
	conditions := []automationmodel.AutomationCondition{{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)}}
	setInput := automationmodel.AutomationRuleInput{Name: "写入验证", InstallationID: installationID, Enabled: true, Trigger: trigger,
		Conditions: conditions, Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"verified"`)}}}}
	createInput := automationmodel.AutomationRuleInput{Name: "生成需求", InstallationID: installationID, Enabled: true, Trigger: trigger,
		Conditions: conditions, Actions: []automationmodel.AutomationAction{{Kind: "create_record", TypeID: "requirement", Title: "自动生成的需求"}}}
	clearInput := automationmodel.AutomationRuleInput{Name: "尝试清空必填字段", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.updated", TypeID: "bug", FieldID: "evidence"},
		Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`null`)}}}}
	for id, rule := range map[string]automationmodel.AutomationRuleInput{"set": setInput, "spawn": createInput, "clear": clearInput} {
		_, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, id, rule)
		must(t, err)
	}
	history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, old.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].Type != "work_item.created" {
		t.Fatalf("unexpected initial record history: %+v", history)
	}
	previews := []string{"set", "spawn"}
	for _, ruleID := range previews {
		preview, err := world.Automation.PreviewAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: history.Items[0].ID})
		must(t, err)
		if preview.Status != "would_apply" || preview.SourceRecordID != old.ID {
			t.Fatalf("invalid preview for %s: %+v", ruleID, preview)
		}
	}
	projectRecords, err := world.ProjectRecords(ctx, workItemActorForAPITest(t, admin), project.ID)
	must(t, err)
	if len(projectRecords) != 1 || projectRecords[0].Revision != old.Revision || projectRecords[0].Values["evidence"] != nil {
		t.Fatalf("preview changed live state: %+v", projectRecords)
	}
	var count int
	assertCount := func(query string, expected int) {
		t.Helper()
		must(t, db.QueryRowContext(ctx, query, admin.TenantID, project.ID).Scan(&count))
		if count != expected {
			t.Fatalf("query %q returned %d, expected %d", query, count, expected)
		}
	}
	assertCount(`SELECT count(*) FROM automation_runs WHERE tenant_id=$1 AND project_id=$2`, 0)
	assertCount(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND project_id=$2 AND resource_type='work_item'`, 1)
	assertCount(`SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.created'`, 1)
	advanced, err := world.Automation.RunNextAutomation(ctx)
	must(t, err)
	if advanced {
		t.Fatal("an enabled rule replayed an event from before activation")
	}

	matching := makeBug("匹配自动化", `"urgent"`)
	normal := makeBug("跳过自动化", `"normal"`)
	drainAutomation(t, ctx, world)
	actual, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, matching.ID)
	must(t, err)
	if string(actual.Values["evidence"]) != `"verified"` || actual.Revision != matching.Revision+1 {
		t.Fatalf("set_fields applied incorrectly: %+v", actual)
	}
	setPage, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, "set", automationmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(setPage.Items) != 1 || setPage.Items[0].SourceRecordID != normal.ID || setPage.Items[0].Status != "skipped" || setPage.NextCursor == "" {
		t.Fatalf("latest execution history did not show skipped run: %+v", setPage)
	}
	setPage, err = world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, "set", automationmodel.RecordPageQuery{Cursor: setPage.NextCursor})
	must(t, err)
	if len(setPage.Items) != 1 || setPage.Items[0].ResultRecordID != matching.ID || setPage.Items[0].Status != "succeeded" {
		t.Fatalf("previous page did not show the successful write: %+v", setPage)
	}
	run := setPage.Items[0]
	spawnPage, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, "spawn", automationmodel.RecordPageQuery{})
	must(t, err)
	if len(spawnPage.Items) != 2 || spawnPage.Items[1].Status != "succeeded" || spawnPage.Items[1].ResultRecordID == "" {
		t.Fatalf("create action did not generate a single target: %+v", spawnPage)
	}
	spawned, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, spawnPage.Items[1].ResultRecordID)
	must(t, err)
	if spawned.TypeID != "requirement" || spawned.Title != "自动生成的需求" {
		t.Fatalf("incorrect generated work item: %+v", spawned)
	}
	_, err = world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, "spawn", automationmodel.RecordPageQuery{Cursor: run.ID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	assertCount(`SELECT count(*) FROM automation_runs WHERE tenant_id=$1 AND project_id=$2 AND rule_id='clear'`, 0)
	history, err = world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, matching.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(history.Items, func(entry workitemmodel.RecordHistoryEntry) bool {
		return entry.Type == "work_item.updated" && entry.Actor.Kind == "application" && entry.Actor.AutomationRunID == run.ID && entry.Actor.InstallationID == installationID
	}) {
		t.Fatalf("record history lost execution provenance: %+v", history)
	}
	assertCount(`SELECT count(*) FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE a.tenant_id=$1 AND a.project_id=$2 AND a.actor_automation_run_id IS NOT NULL
		AND o.payload #>> '{actor,automationRunId}' = a.actor_automation_run_id
		AND o.customer_payload #>> '{actor,automationRunId}' IS NULL`, 2)

	actual, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, matching.ID, workitemtx.UpdateRecordTxInput{
		Revision: actual.Revision, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"manual"`)},
	})
	must(t, err)
	drainAutomation(t, ctx, world)
	failed, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, "clear", automationmodel.RecordPageQuery{})
	must(t, err)
	if len(failed.Items) != 1 || failed.Items[0].Status != "failed" || failed.Items[0].ReasonCode != "detail_form_required_field" || failed.Items[0].ResultRecordID != "" {
		t.Fatalf("domain failure did not yield a terminal receipt: %+v", failed)
	}
	still, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, matching.ID)
	must(t, err)
	if still.Revision != actual.Revision || string(still.Values["evidence"]) != `"manual"` {
		t.Fatalf("failed command changed record state: %+v", still)
	}
	queued := makeBug("恢复前排队的自动化", `"urgent"`)
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, queued.ID, lifecycleFixtureRevision(t, world, admin, project.ID, queued.ID)))
	recovered, err := world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, queued.ID, recycleFixtureRevision(t, world, admin, project.ID, queued.ID))
	must(t, err)
	drainAutomation(t, ctx, world)
	still, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, queued.ID)
	must(t, err)
	if still.WorkItemRevision != recovered.Revision || still.Values["evidence"] != nil {
		t.Fatalf("an event from before recovery modified the work item: %+v", still)
	}
	for _, ruleID := range previews {
		runs, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, ruleID, automationmodel.RecordPageQuery{Limit: 1})
		must(t, err)
		if len(runs.Items) != 1 || runs.Items[0].SourceRecordID != queued.ID || runs.Items[0].Status != "skipped" ||
			runs.Items[0].ReasonCode != "work_item_recovered_since_event" || runs.Items[0].ResultRecordID != "" {
			t.Fatalf("%s replayed an event from a previous lifecycle: %+v", ruleID, runs.Items)
		}
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID))
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	revoked := makeBug("旧授权代次", `"urgent"`)
	drainAutomation(t, ctx, world)
	still, err = world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, revoked.ID)
	must(t, err)
	if still.Revision != revoked.Revision || still.Values["evidence"] != nil {
		t.Fatalf("a new grant revived an old automation authorization: %+v", still)
	}
	paused, err := world.Automation.PauseAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "set", run.RuleRevision)
	must(t, err)
	oldRule, err := world.Automation.GetAutomationRuleRevision(ctx, automationActorForAPITest(t, admin), project.ID, run.RuleID, run.RuleRevision)
	must(t, err)
	if paused.Enabled || !oldRule.Enabled || oldRule.Revision != run.RuleRevision || len(oldRule.Actions) != 1 || oldRule.Actions[0].Kind != "set_fields" {
		t.Fatalf("a receipt could not resolve its original rule: paused=%+v old=%+v", paused, oldRule)
	}
	assertCount(`SELECT count(*) FROM automation_runs WHERE tenant_id=$1 AND project_id=$2`, 7)
}
