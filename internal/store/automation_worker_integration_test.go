package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func exerciseAutomationWorker(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "自动化运行测试")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].DetailFormID = "automation_detail"
	draft.Forms = append(draft.Forms, store.ProjectForm{ID: "automation_detail", Key: "automation_detail", Name: "详情", TypeID: "bug", Context: "detail",
		Fields: []store.ProjectFormField{{FieldID: "evidence", RequiredWhen: &store.ProjectFormCondition{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)}}},
	})
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "自动化运行", SpaceID: space.ID}, release.Revision)
	must(t, err)
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "执行身份", Visibility: "private", Scopes: scopes})
	must(t, err)
	install, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	installationID := install.Installation.ID
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installationID, project.ID, "editor")
	must(t, err)

	makeBug := func(title, priority string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title,
			Values: map[string]json.RawMessage{"priority": json.RawMessage(priority)}}, "")
		must(t, err)
		return record
	}
	old := makeBug("启用前创建", `"urgent"`)
	trigger := store.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"}
	conditions := []store.AutomationCondition{{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)}}
	setInput := store.AutomationRuleInput{Name: "写入验证", InstallationID: installationID, Enabled: true, Trigger: trigger,
		Conditions: conditions, Action: store.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"verified"`)}}}
	createInput := store.AutomationRuleInput{Name: "生成需求", InstallationID: installationID, Enabled: true, Trigger: trigger,
		Conditions: conditions, Action: store.AutomationAction{Kind: "create_record", TypeID: "requirement", Title: "自动生成的需求"}}
	clearInput := store.AutomationRuleInput{Name: "尝试清空必填字段", InstallationID: installationID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "work_item.updated", TypeID: "bug", FieldID: "evidence"},
		Action:  store.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`null`)}}}
	for id, rule := range map[string]store.AutomationRuleInput{"set": setInput, "spawn": createInput, "clear": clearInput} {
		_, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, id, rule)
		must(t, err)
	}
	history, err := readWorkItemRecordHistory(repo, ctx, admin, project.ID, old.ID, store.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].Type != "work_item.created" {
		t.Fatalf("unexpected initial record history: %+v", history)
	}
	previews := []string{"set", "spawn"}
	for _, ruleID := range previews {
		preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{EventID: history.Items[0].ID})
		must(t, err)
		if preview.Status != "would_apply" || preview.SourceRecordID != old.ID {
			t.Fatalf("invalid preview for %s: %+v", ruleID, preview)
		}
	}
	workspace, err := readWorkItemWorkspace(repo, ctx, admin, project.ID)
	must(t, err)
	if len(workspace.Records) != 1 || workspace.Records[0].Revision != old.Revision || workspace.Records[0].Values["evidence"] != nil {
		t.Fatalf("preview changed live state: %+v", workspace.Records)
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
	advanced, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
	must(t, err)
	if advanced {
		t.Fatal("an enabled rule replayed an event from before activation")
	}

	matching := makeBug("匹配自动化", `"urgent"`)
	normal := makeBug("跳过自动化", `"normal"`)
	drainAutomation(t, ctx, repo)
	actual, err := readWorkItemRecord(repo, ctx, admin, project.ID, matching.ID)
	must(t, err)
	if string(actual.Values["evidence"]) != `"verified"` || actual.Revision != matching.Revision+1 {
		t.Fatalf("set_fields applied incorrectly: %+v", actual)
	}
	setPage, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, "set", automationkit.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(setPage.Items) != 1 || setPage.Items[0].SourceRecordID != normal.ID || setPage.Items[0].Status != "skipped" || setPage.NextCursor == "" {
		t.Fatalf("latest execution history did not show skipped run: %+v", setPage)
	}
	setPage, err = store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, "set", automationkit.RecordPageQuery{Cursor: setPage.NextCursor})
	must(t, err)
	if len(setPage.Items) != 1 || setPage.Items[0].ResultRecordID != matching.ID || setPage.Items[0].Status != "succeeded" {
		t.Fatalf("previous page did not show the successful write: %+v", setPage)
	}
	run := setPage.Items[0]
	spawnPage, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, "spawn", automationkit.RecordPageQuery{})
	must(t, err)
	if len(spawnPage.Items) != 2 || spawnPage.Items[1].Status != "succeeded" || spawnPage.Items[1].ResultRecordID == "" {
		t.Fatalf("create action did not generate a single target: %+v", spawnPage)
	}
	spawned, err := readWorkItemRecord(repo, ctx, admin, project.ID, spawnPage.Items[1].ResultRecordID)
	must(t, err)
	if spawned.TypeID != "requirement" || spawned.Title != "自动生成的需求" {
		t.Fatalf("incorrect generated work item: %+v", spawned)
	}
	_, err = store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, "spawn", automationkit.RecordPageQuery{Cursor: run.ID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	assertCount(`SELECT count(*) FROM automation_runs WHERE tenant_id=$1 AND project_id=$2 AND rule_id='clear'`, 0)
	history, err = readWorkItemRecordHistory(repo, ctx, admin, project.ID, matching.ID, store.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(history.Items, func(entry store.RecordHistoryEntry) bool {
		return entry.Type == "work_item.updated" && entry.Actor.Kind == "application" && entry.Actor.AutomationRunID == run.ID && entry.Actor.InstallationID == installationID
	}) {
		t.Fatalf("record history lost execution provenance: %+v", history)
	}
	assertCount(`SELECT count(*) FROM audit_events a JOIN event_outbox o ON o.event_id=a.id
		WHERE a.tenant_id=$1 AND a.project_id=$2 AND a.actor_automation_run_id IS NOT NULL
		AND o.payload #>> '{actor,automationRunId}' = a.actor_automation_run_id
		AND o.customer_payload #>> '{actor,automationRunId}' IS NULL`, 2)

	actual, err = updateRecordForTest(repo, ctx, admin, project.ID, matching.ID, store.UpdateRecordInput{
		Revision: actual.Revision, Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"manual"`)},
	})
	must(t, err)
	drainAutomation(t, ctx, repo)
	failed, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, "clear", automationkit.RecordPageQuery{})
	must(t, err)
	if len(failed.Items) != 1 || failed.Items[0].Status != "failed" || failed.Items[0].ReasonCode != "detail_form_required_field" || failed.Items[0].ResultRecordID != "" {
		t.Fatalf("domain failure did not yield a terminal receipt: %+v", failed)
	}
	still, err := readWorkItemRecord(repo, ctx, admin, project.ID, matching.ID)
	must(t, err)
	if still.Revision != actual.Revision || string(still.Values["evidence"]) != `"manual"` {
		t.Fatalf("failed command changed record state: %+v", still)
	}
	queued := makeBug("恢复前排队的自动化", `"urgent"`)
	must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, queued.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, queued.ID)))
	recovered, err := restoreWorkItemFromRecycleBin(repo, ctx, admin, project.ID, queued.ID, recycleFixtureRevision(t, repo, admin, project.ID, queued.ID))
	must(t, err)
	drainAutomation(t, ctx, repo)
	still, err = readWorkItemRecord(repo, ctx, admin, project.ID, queued.ID)
	must(t, err)
	if still.WorkItemRevision != recovered.Revision || still.Values["evidence"] != nil {
		t.Fatalf("an event from before recovery modified the work item: %+v", still)
	}
	for _, ruleID := range previews {
		runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.RecordPageQuery{Limit: 1})
		must(t, err)
		if len(runs.Items) != 1 || runs.Items[0].SourceRecordID != queued.ID || runs.Items[0].Status != "skipped" ||
			runs.Items[0].ReasonCode != "work_item_recovered_since_event" || runs.Items[0].ResultRecordID != "" {
			t.Fatalf("%s replayed an event from a previous lifecycle: %+v", ruleID, runs.Items)
		}
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installationID, project.ID))
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installationID, project.ID, "editor")
	must(t, err)
	revoked := makeBug("旧授权代次", `"urgent"`)
	drainAutomation(t, ctx, repo)
	still, err = readWorkItemRecord(repo, ctx, admin, project.ID, revoked.ID)
	must(t, err)
	if still.Revision != revoked.Revision || still.Values["evidence"] != nil {
		t.Fatalf("a new grant revived an old automation authorization: %+v", still)
	}
	paused, err := store.AutomationServiceForTest(repo).PauseAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "set", run.RuleRevision)
	must(t, err)
	oldRule, err := store.AutomationServiceForTest(repo).GetAutomationRuleRevision(ctx, store.AutomationActorForTest(admin), project.ID, run.RuleID, run.RuleRevision)
	must(t, err)
	if paused.Enabled || !oldRule.Enabled || oldRule.Revision != run.RuleRevision || oldRule.Action.Kind != "set_fields" {
		t.Fatalf("a receipt could not resolve its original rule: paused=%+v old=%+v", paused, oldRule)
	}
	assertCount(`SELECT count(*) FROM automation_runs WHERE tenant_id=$1 AND project_id=$2`, 7)
}

func drainAutomation(t *testing.T, ctx context.Context, repo *store.Store) {
	t.Helper()
	const workers = 3
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			for range 32 {
				advanced, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
				if err != nil || !advanced {
					errCh <- err
					return
				}
			}
			errCh <- context.DeadlineExceeded
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		must(t, err)
	}
	advanced, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
	must(t, err)
	if advanced {
		t.Fatal("automation did not drain its pending candidates")
	}
}
