package server_test

import (
	"bytes"
	"context"
	"database/sql"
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
	"github.com/AsterLabsHQ/aster-server/test/testworld/automationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

// Seed an invalid historical date through the same projection writer used by
// validated updates, using SQL only to bypass the current input validator.
func seedMalformedAutomationLaunchDate(t *testing.T, ctx context.Context, db *sql.DB, tenantID, projectID, recordID, value string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `UPDATE records SET attributes=jsonb_set(attributes,'{launch}',to_jsonb($4::text))
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, tenantID, projectID, recordID, value)
	must(t, err)
	must(t, automationfixture.RefreshRecordDatesTx(ctx, tx, tenantID, projectID, recordID))
	must(t, tx.Commit())
}

func TestDeadlineAutomationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "期限自动化")
	must(t, err)
	config := projectfixture.SampleDefinition()
	config.Fields = append(config.Fields,
		configmodel.ProjectField{ID: "launch", Key: "launch", Name: "计划上线", Kind: "date"},
		configmodel.ProjectField{ID: "private_date", Key: "private_date", Name: "内部日期", Kind: "date"},
	)
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "launch"},
		configmodel.ProjectFieldBinding{FieldID: "private_date", ReadRoleIDs: []string{"qa"}},
	)
	preset := automationmodel.AutomationTemplate{
		ID: "launch-overdue", Name: "上线日期逾期标记", ConditionMatch: "all",
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.date_reached", TypeID: "bug", FieldID: "launch",
			Deadline: &automationmodel.AutomationDeadline{Source: "date_field", OffsetDays: 1, LocalTime: "16:00", TimeZone: "UTC"}},
		Conditions: []automationmodel.AutomationCondition{{FieldID: "priority", Operator: "eq", Value: json.RawMessage("\"urgent\"")}},
		Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{
			"evidence": json.RawMessage("\"已逾期\""),
		}}},
	}
	template, err := world.Definition.CreateTemplate(ctx, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{
		Name: "期限自动化模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	presets := []automationmodel.AutomationTemplate{preset}
	draft, err := world.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &config, AutomationTemplates: &presets,
	})
	must(t, err)
	release, err := world.Definition.PublishTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	parts := []string{"automationTemplates"}
	create := configmodel.CreateProjectInput{Name: "期限自动化验证", SpaceID: space.ID, TemplateID: template.ID,
		TemplateRevision: release.Revision, TemplateParts: &parts}
	creation, err := world.Definition.PreviewProjectCreation(ctx, definitionActorForAPITest(t, admin), create)
	must(t, err)
	if !creation.CanCreate || creation.Summary.AutomationTemplates != 1 {
		t.Fatalf("project preview lost its portable deadline rule: %+v", creation)
	}
	create.PreviewHash = creation.PreviewHash
	project, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), create)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := automationmodel.ExecutorScopes()
	app, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "期限执行身份", Scopes: scopes})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	installationID := credential.Installation.ID
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)

	server := memberTestHandler(t, world, admin, api.Config{})
	request := func(method, route string, input any, expected int) []byte {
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
		if response.Code != expected {
			t.Fatalf("%s %s: status %d, want %d: %s", method, route, response.Code, expected, response.Body)
		}
		return response.Body.Bytes()
	}
	date := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour)
	deadline := date.AddDate(0, 0, -1).Add(time.Hour + 30*time.Minute)
	nextDate := date.AddDate(0, 0, 1)
	customDeadline := nextDate.Add(16 * time.Hour)
	newRecord := func(title, plannedDate, customDate, priority string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title, Values: map[string]json.RawMessage{
			"priority": json.RawMessage(priority),
		}}
		if plannedDate != "" {
			input.Schedule = &workitemmodel.Schedule{DueDate: plannedDate}
		}
		if customDate != "" {
			raw, err := json.Marshal(customDate)
			must(t, err)
			input.Values["launch"] = raw
		}
		result, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, "")
		must(t, err)
		return result
	}
	active := newRecord("既有工作项的未来截止日", date.Format(time.DateOnly), "", "\"urgent\"")
	normal := newRecord("不满足规则条件", date.Format(time.DateOnly), "", "\"normal\"")
	historical := newRecord("启用前已到期", date.AddDate(0, 0, -14).Format(time.DateOnly), "", "\"urgent\"")
	archived := newRecord("已归档工作项", date.Format(time.DateOnly), "", "\"urgent\"")
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, world, admin, project.ID, archived.ID), true)
	must(t, err)
	deleted := newRecord("已删除工作项", date.Format(time.DateOnly), date.Format(time.DateOnly), "\"urgent\"")
	assertDateProjection := func(want int) {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM automation_record_date_values
			WHERE (tenant_id,project_id,record_id,field_id)=($1,$2,$3,'launch')`, admin.TenantID, project.ID, deleted.ID).Scan(&count))
		if count != want {
			t.Fatalf("deleted work item date projection count = %d, want %d", count, want)
		}
	}
	markDeleted := func() {
		t.Helper()
		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, deleted.ID, lifecycleFixtureRevision(t, world, admin, project.ID, deleted.ID)))
	}
	assertDateProjection(1)
	markDeleted()
	assertDateProjection(0)
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, deleted.ID, recycleFixtureRevision(t, world, admin, project.ID, deleted.ID))
	must(t, err)
	assertDateProjection(1)
	markDeleted()

	ruleInput := automationmodel.AutomationRuleInput{
		Name: "截止日前标记", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.date_reached", TypeID: "bug",
			Deadline: &automationmodel.AutomationDeadline{Source: "planned_due_date", OffsetDays: -1, LocalTime: "09:30", TimeZone: "Asia/Shanghai"}},
		Conditions: []automationmodel.AutomationCondition{{FieldID: "priority", Operator: "eq", Value: json.RawMessage("\"urgent\"")}},
		Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{
			"evidence": json.RawMessage("\"已到临期\""),
		}}},
	}
	var rule automationmodel.AutomationRule
	must(t, json.Unmarshal(request(http.MethodPut, "planned", ruleInput, http.StatusOK), &rule))
	if !rule.Enabled || rule.Trigger.Deadline == nil || *rule.Trigger.Deadline != *ruleInput.Trigger.Deadline {
		t.Fatalf("deadline configuration did not round trip: %+v", rule)
	}
	var eventCursorCount int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM automation_rule_progress WHERE tenant_id=$1 AND project_id=$2 AND rule_id=$3",
		admin.TenantID, project.ID, rule.ID).Scan(&eventCursorCount))
	if eventCursorCount != 0 {
		t.Fatal("deadline rule registered an event consumption cursor")
	}
	for _, field := range []string{"private_date", "priority"} {
		invalid := ruleInput
		invalid.Trigger.FieldID = field
		invalid.Trigger.Deadline = &automationmodel.AutomationDeadline{Source: "date_field", LocalTime: "09:30", TimeZone: "UTC"}
		_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "invalid", invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	}
	var preview automationmodel.AutomationPreview
	previewBody := request(http.MethodPost, "planned:preview", map[string]string{"recordId": active.ID}, http.StatusOK)
	must(t, json.Unmarshal(previewBody, &preview))
	if preview.Status != "would_apply" || preview.SourceRecordID != active.ID || preview.EventID != "" ||
		preview.ScheduledFor == nil || !preview.ScheduledFor.Equal(deadline) || bytes.Contains(previewBody, []byte("\"eventId\"")) {
		t.Fatalf("unexpected deadline preview: %s", previewBody)
	}
	request(http.MethodPost, "planned:preview", map[string]string{"recordId": active.ID, "eventId": "another-origin"}, http.StatusBadRequest)
	request(http.MethodPost, "planned:preview", map[string]string{"eventId": "another-origin"}, http.StatusBadRequest)
	deferred := newRecord("处理前已改期", date.Format(time.DateOnly), "", "\"urgent\"")
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, deferred.ID, workitemtx.UpdateRecordTxInput{
		Revision: deferred.Revision, Schedule: &workitemmodel.Schedule{DueDate: date.AddDate(0, 0, 12).Format(time.DateOnly)},
	})
	must(t, err)

	get := func(id string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, id)
		must(t, err)
		return record
	}
	if record := get(active.ID); record.Revision != active.Revision || record.Values["evidence"] != nil {
		t.Fatalf("preview changed source work item: %+v", record)
	}
	next := func(now time.Time) bool {
		t.Helper()
		advanced, err := world.Automation.RunNextDeadlineAutomation(ctx, now)
		must(t, err)
		return advanced
	}
	if next(deadline.Add(-time.Second)) {
		t.Fatal("rule picked a record before its deadline or replayed a pre-activation deadline")
	}
	setWorkerProjectRecycled(t, ctx, db, admin, project.ID, true)
	if next(deadline) {
		t.Fatal("scheduled automation consumed work from a recycled project")
	}
	setWorkerProjectRecycled(t, ctx, db, admin, project.ID, false)
	setWorkerSpaceRecycled(t, ctx, db, admin, space.ID, true)
	if next(deadline) {
		t.Fatal("scheduled automation consumed work in a recycled space")
	}
	setWorkerSpaceRecycled(t, ctx, db, admin, space.ID, false)
	workerErrors := make(chan error, 4)
	for range cap(workerErrors) {
		go func() {
			_, err := world.Automation.RunNextDeadlineAutomation(ctx, deadline)
			workerErrors <- err
		}()
	}
	for range cap(workerErrors) {
		must(t, <-workerErrors)
	}
	for range 2 {
		next(deadline)
	}
	var deletedRuns int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM automation_runs
		WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3)`, admin.TenantID, project.ID, deleted.ID).Scan(&deletedRuns))
	if deletedRuns != 0 {
		t.Fatalf("deadline automation processed a deleted work item: %d runs", deletedRuns)
	}
	if next(deadline) || get(active.ID).Revision != active.Revision+1 || get(normal.ID).Values["evidence"] != nil ||
		get(historical.ID).Values["evidence"] != nil || get(deferred.ID).Values["evidence"] != nil {
		t.Fatal("a deadline replayed or an ineligible record changed")
	}
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	got := map[string]automationmodel.AutomationRun{}
	for _, run := range runs.Items {
		got[run.SourceRecordID] = run
		if run.EventID != "" || run.ScheduledFor == nil || !run.ScheduledFor.Equal(deadline) {
			t.Fatalf("deadline receipt has incorrect origin: %+v", run)
		}
	}
	if len(runs.Items) != 2 || got[active.ID].Status != "succeeded" || got[normal.ID].ReasonCode != "conditions_not_met" {
		t.Fatalf("incorrect deadline receipts: %+v", runs)
	}
	history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, active.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(history.Items) != 2 || history.Items[0].Actor.AutomationRunID != got[active.ID].ID {
		t.Fatalf("deadline action lost its installation provenance: %+v", history)
	}

	current := get(active.ID)
	current, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, active.ID, workitemtx.UpdateRecordTxInput{
		Revision: current.Revision, Schedule: &workitemmodel.Schedule{DueDate: nextDate.Format(time.DateOnly)},
	})
	must(t, err)
	if next(deadline) || !next(deadline.AddDate(0, 0, 1)) || next(deadline.AddDate(0, 0, 1)) {
		t.Fatal("a rescheduled occurrence did not follow the latest source date")
	}
	latest, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, automationmodel.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(latest.Items) != 1 || latest.Items[0].ScheduledFor == nil ||
		!latest.Items[0].ScheduledFor.Equal(deadline.AddDate(0, 0, 1)) || latest.NextCursor == "" {
		t.Fatalf("unexpected deadline receipt first page: %+v", latest)
	}
	previous, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, automationmodel.RecordPageQuery{Cursor: latest.NextCursor})
	must(t, err)
	if len(previous.Items) != 2 || previous.Items[0].ID == latest.Items[0].ID {
		t.Fatalf("unexpected deadline receipt continuation: %+v", previous)
	}
	var nativeOccurrenceCount int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM automation_deadline_occurrences WHERE tenant_id=$1 AND project_id=$2 AND record_id=$3",
		admin.TenantID, project.ID, active.ID).Scan(&nativeOccurrenceCount))
	if nativeOccurrenceCount != 2 {
		t.Fatalf("deadline occurrences lost their native record reference: %d", nativeOccurrenceCount)
	}
	current = get(active.ID)
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, active.ID, workitemtx.UpdateRecordTxInput{
		Revision: current.Revision, Schedule: &workitemmodel.Schedule{DueDate: date.Format(time.DateOnly)},
	})
	must(t, err)
	if next(deadline.AddDate(0, 0, 1)) {
		t.Fatal("revisiting an already processed source date re-ran the action")
	}
	_, err = world.Automation.PauseAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, rule.Revision)
	must(t, err)
	newRecord("暂停后不会执行", nextDate.Format(time.DateOnly), "", "\"urgent\"")

	projectConfig, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	custom, err := world.Automation.ActivateProjectAutomationTemplate(ctx, automationActorForAPITest(t, admin), project.ID, preset.ID, automationmodel.ActivateProjectAutomationTemplateInput{
		ExpectedConfigRevision: projectConfig.Revision, InstallationID: installationID,
	})
	must(t, err)
	if !custom.Enabled || custom.Trigger.FieldID != preset.Trigger.FieldID || custom.Trigger.Deadline == nil ||
		*custom.Trigger.Deadline != *preset.Trigger.Deadline {
		t.Fatalf("activation dropped the template deadline: %+v", custom)
	}
	customRecord := newRecord("自定义日期逾期", "", date.Format(time.DateOnly), "\"urgent\"")
	projectedDate := func(id, want string) {
		t.Helper()
		var actual string
		must(t, db.QueryRowContext(ctx, "SELECT COALESCE((SELECT value_date::text FROM automation_record_date_values "+
			"WHERE tenant_id=$1 AND project_id=$2 AND record_id=$3 AND field_id='launch'),'')",
			admin.TenantID, project.ID, id).Scan(&actual))
		if actual != want {
			t.Fatalf("date projection for %s: got %q, want %q", id, actual, want)
		}
	}
	projectedDate(customRecord.ID, date.Format(time.DateOnly))
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_automation_date_write
		CHECK (event_type <> 'work_item.updated') NOT VALID`)
	must(t, err)
	otherDate, err := json.Marshal(date.AddDate(0, 0, 4).Format(time.DateOnly))
	must(t, err)
	if _, err := world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, customRecord.ID, workitemtx.UpdateRecordTxInput{
		Revision: customRecord.Revision, Values: map[string]json.RawMessage{"launch": otherDate},
	}); err == nil {
		t.Fatal("date write succeeded after its audit event was rejected")
	}
	projectedDate(customRecord.ID, date.Format(time.DateOnly))
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_automation_date_write`)
	must(t, err)
	cleared := newRecord("删除了日期", "", date.Format(time.DateOnly), "\"urgent\"")
	cleared, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, cleared.ID, lifecycleFixtureRevision(t, world, admin, project.ID, cleared.ID), true)
	must(t, err)
	projectedDate(cleared.ID, "")
	cleared, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, cleared.ID, lifecycleFixtureRevision(t, world, admin, project.ID, cleared.ID), false)
	must(t, err)
	projectedDate(cleared.ID, date.Format(time.DateOnly))
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, cleared.ID, workitemtx.UpdateRecordTxInput{
		Revision: cleared.Revision, Values: map[string]json.RawMessage{"launch": json.RawMessage("null")},
	})
	must(t, err)
	projectedDate(cleared.ID, "")
	seedMalformedAutomationLaunchDate(t, ctx, db, admin.TenantID, project.ID, normal.ID, "2026-02-30")
	projectedDate(normal.ID, "")
	preview = automationmodel.AutomationPreview{}
	must(t, json.Unmarshal(request(http.MethodPost, custom.ID+":preview", map[string]string{"recordId": normal.ID}, http.StatusOK), &preview))
	if preview.ScheduledFor != nil || preview.ReasonCode != "deadline_not_set" {
		t.Fatalf("unset date was treated as scheduled: %+v", preview)
	}
	setDateVisibility := func(restricted bool) {
		t.Helper()
		_, err := db.ExecContext(ctx, "UPDATE field_defs SET read_role_ids=CASE WHEN $3 THEN ARRAY['qa'] ELSE ARRAY[]::text[] END "+
			"WHERE tenant_id=$1 AND project_id=$2 AND type_id='bug' AND id='launch'", admin.TenantID, project.ID, restricted)
		must(t, err)
	}
	setDateVisibility(true)
	preview = automationmodel.AutomationPreview{}
	must(t, json.Unmarshal(request(http.MethodPost, custom.ID+":preview", map[string]string{"recordId": customRecord.ID}, http.StatusOK), &preview))
	if preview.ScheduledFor != nil || next(customDeadline) {
		t.Fatal("a reclassified date field remained eligible for preview or execution")
	}
	setDateVisibility(false)
	if next(customDeadline.Add(-time.Second)) || !next(customDeadline) || next(customDeadline) {
		t.Fatal("the custom date did not produce exactly one occurrence at its offset")
	}
	body := request(http.MethodGet, custom.ID+"/runs?limit=1", nil, http.StatusOK)
	var page automationmodel.AutomationRunPage
	must(t, json.Unmarshal(body, &page))
	if len(page.Items) != 1 || page.Items[0].SourceRecordID != customRecord.ID ||
		page.Items[0].ScheduledFor == nil || !page.Items[0].ScheduledFor.Equal(customDeadline) ||
		bytes.Contains(body, []byte("\"eventId\"")) {
		t.Fatalf("OpenAPI deadline receipt did not round-trip: %s", body)
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID))
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	revoked := newRecord("旧授权不能执行", "", nextDate.Format(time.DateOnly), "\"urgent\"")
	next(customDeadline.AddDate(0, 0, 1))
	if next(customDeadline.AddDate(0, 0, 1)) || get(revoked.ID).Values["evidence"] != nil {
		t.Fatal("the previous authorization generation repeated or applied a deadline")
	}
	var fakeEvents int
	must(t, db.QueryRowContext(ctx, "SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.date_reached'",
		admin.TenantID, project.ID).Scan(&fakeEvents))
	if fakeEvents != 0 {
		t.Fatalf("deadline leaked as a fabricated event: %d", fakeEvents)
	}
}

func TestDeadlineAutomationSkipsTerminatedAndFrozenAndRefusesActionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "终止冻结自动化")
	must(t, err)
	config := projectfixture.SampleDefinition()
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, admin),
		configmodel.CreateProjectInput{Name: "终止冻结自动化项目", SpaceID: space.ID}, config)
	must(t, err)
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := automationmodel.ExecutorScopes()
	app, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "自动执行身份", Scopes: scopes})
	must(t, err)
	credential, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	installationID := credential.Installation.ID
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)

	date := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour)
	deadline := date.AddDate(0, 0, -1).Add(10 * time.Hour)
	newBug := func(title string) workitemmodel.Record {
		t.Helper()
		rec, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:   "bug",
			Title:    title,
			Values:   map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
			Schedule: &workitemmodel.Schedule{DueDate: date.Format(time.DateOnly)},
		}, "")
		must(t, err)
		return rec
	}

	openRec := newBug("正常截止")
	termRec := newBug("已终止截止")
	frozenRec := newBug("已冻结截止")
	_, err = world.WorkItems.TerminateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, termRec.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, termRec.ID),
	})
	must(t, err)
	_, err = world.WorkItems.FreezeRecord(ctx, workItemActorForAPITest(t, admin), project.ID, frozenRec.ID, workitemmodel.FreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, frozenRec.ID),
	})
	must(t, err)

	rule, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "deadline-skip", automationmodel.AutomationRuleInput{
		Name: "临期标记", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.date_reached", TypeID: "bug",
			Deadline: &automationmodel.AutomationDeadline{Source: "planned_due_date", OffsetDays: -1, LocalTime: "10:00", TimeZone: "UTC"}},
		Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"临期"`)}}},
	})
	must(t, err)

	for {
		worked, err := world.Automation.RunNextDeadlineAutomation(ctx, deadline)
		must(t, err)
		if !worked {
			break
		}
	}
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, rule.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	if len(runs.Items) != 1 || runs.Items[0].SourceRecordID != openRec.ID || runs.Items[0].Status != "succeeded" {
		t.Fatalf("expected deadline automation to run only for open item, got %+v", runs.Items)
	}

	// Event-triggered automation mutating a frozen or terminated item records refusal and does not retry endlessly.
	eventRule, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "on-create", automationmodel.AutomationRuleInput{
		Name: "创建自动写字段", InstallationID: installationID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"自动写入"`)}}},
	})
	must(t, err)

	frozenTarget := newBug("创建后立即冻结")
	_, err = world.WorkItems.FreezeRecord(ctx, workItemActorForAPITest(t, admin), project.ID, frozenTarget.ID, workitemmodel.FreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, frozenTarget.ID),
	})
	must(t, err)
	termTarget := newBug("创建后立即终止")
	_, err = world.WorkItems.TerminateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, termTarget.ID, workitemmodel.TerminateRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, termTarget.ID),
	})
	must(t, err)

	for i := 0; i < 20; i++ {
		worked, err := world.Automation.RunNextAutomation(ctx)
		must(t, err)
		if !worked {
			break
		}
		if i == 19 {
			t.Fatal("automation worker looped instead of settling refused runs")
		}
	}
	eventRuns, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, admin), project.ID, eventRule.ID, automationmodel.RecordPageQuery{})
	must(t, err)
	byRecord := map[string]automationmodel.AutomationRun{}
	for _, run := range eventRuns.Items {
		byRecord[run.SourceRecordID] = run
	}
	if byRecord[frozenTarget.ID].Status != "failed" || byRecord[frozenTarget.ID].ReasonCode != "record_frozen" {
		t.Fatalf("expected frozen target run failed with record_frozen, got %+v", byRecord[frozenTarget.ID])
	}
	if byRecord[termTarget.ID].Status != "failed" || byRecord[termTarget.ID].ReasonCode != "record_terminated" {
		t.Fatalf("expected terminated target run failed with record_terminated, got %+v", byRecord[termTarget.ID])
	}
}
