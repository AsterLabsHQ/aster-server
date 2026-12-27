package importexport_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func assertTerminalImport(t *testing.T, db *sql.DB, tenant, project, id string) {
	t.Helper()
	var matches bool
	must(t, db.QueryRowContext(t.Context(), `SELECT count(*)=1 AND bool_and(
        s.finished_at IS NOT NULL AND o.customer_visible AND o.customer_payload IS NOT NULL
        AND o.customer_payload->>'event_id'=a.id AND o.customer_payload->>'type'=a.event_type
        AND o.customer_payload->>'tenant_id'=s.tenant_id AND o.customer_payload->>'project_id'=s.project_id
        AND o.customer_payload->'resource'=jsonb_build_object('type','record_import','id',s.id)
        AND o.customer_payload->'data'=a.details AND o.payload->'data'=a.details
        AND a.details=jsonb_build_object('importId',s.id,'mode',s.mode,'typeId',s.type_id,'status',s.status,
            'totalRows',s.total_rows,'createdRows',s.created_rows,'updatedRows',s.updated_rows,
            'unchangedRows',s.unchanged_rows,'failedRows',s.failed_rows,'skippedRows',s.skipped_rows))
        FROM record_import_sessions s JOIN audit_events a
          ON (a.tenant_id,a.project_id,a.resource_id)=(s.tenant_id,s.project_id,s.id::text)
        JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
        WHERE (s.tenant_id,s.project_id,s.id)=($1,$2,$3) AND a.resource_type='record_import'
          AND a.event_type='work_item.import_completed'`, tenant, project, id).Scan(&matches))
	if !matches {
		t.Fatal("expected one complete published summary matching the terminal session")
	}
}

func TestRecordImportWorkItemCreatedOriginAndSummaryEventOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入事件与订阅空间")
	must(t, err)

	draft := projectfixture.SampleDefinition()
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{
		ID:         "secret_bug",
		Key:        "secret_bug",
		Name:       "私密事项",
		Visibility: "participants",
	})
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name:       "导入事件项目",
		SpaceID:    space.ID,
		TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)

	scopes := []string{"events:read", openplatformfixture.ApplicationScopeEventsManage, "work_items:read"}
	app, err := repo.OpenPlatform.CreateApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{
		Name:       "导入事件订阅应用",
		Visibility: "private",
		Scopes:     scopes,
	})
	must(t, err)
	installed, err := repo.OpenPlatform.InstallApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{
		ApplicationID: app.ID,
		Scopes:        scopes,
	})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, installed.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	appActor := issueEventTestPrincipal(t, repo, installed, nil)

	sub, err := repo.OpenPlatform.CreateEventSubscription(ctx, eventActor(appActor), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: installed.Installation.ID,
		ProjectID:      project.ID,
		EventTypes:     []string{"work_item.created", "work_item.import_completed"},
	})
	must(t, err)

	hook, err := repo.OpenPlatform.CreateEventSubscription(ctx, eventActor(appActor), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: installed.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{"work_item.import_completed"}, EndpointURL: "https://events.example.test/imports",
		SigningSeed: bytes.Repeat([]byte{1}, 32),
	})
	must(t, err)
	challenge, err := repo.OpenPlatform.PrepareWebhookVerification(ctx, eventActor(appActor), hook.ID)
	must(t, err)
	_, err = repo.OpenPlatform.ActivateVerifiedWebhook(ctx, eventActor(appActor), challenge)
	must(t, err)

	// 1. Public type import: 2 valid rows + 1 invalid row (missing title) -> partially_succeeded.
	csvBody := strings.Join([]string{
		"__title,priority",
		"名称,优先级",
		"导入条目A,urgent",
		"导入条目B,normal",
		",normal",
	}, "\n") + "\n"
	sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportbiz.RecordImportFormatCSV,
		FileName:   "events.csv",
		Content:    strings.NewReader(csvBody),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    preview.PreviewHash,
		IdempotencyKey: "apply-events-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 10)

	// 2. Manual CreateWorkItem must NOT carry origin or importId.
	manual, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug",
		Title:  "手工创建条目",
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
	}, "")
	must(t, err)

	// 3. Private type import: audit summary + notification created, customer_visible must be false.
	privCSV := "__title\n名称\n私密导入条目\n"
	privSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "secret_bug",
		FileFormat: importexportbiz.RecordImportFormatCSV,
		FileName:   "private.csv",
		Content:    strings.NewReader(privCSV),
	})
	must(t, err)
	privPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, privSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, privSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    privPreview.PreviewHash,
		IdempotencyKey: "apply-private-events-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 10)

	// Verify audit_events: 2 imported work_item.created with origin="import"&importId,
	// 1 manual work_item.created without origin/importId, and 1 summary record_import event.
	var importedAuditCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.created'
			AND details->>'origin'='import' AND details->>'importId'=$3`,
		admin.TenantID, project.ID, sess.ID).Scan(&importedAuditCount))
	if importedAuditCount != 2 {
		t.Fatalf("expected 2 imported work_item.created audit events, got %d", importedAuditCount)
	}

	var manualOrigin, manualImportID string
	must(t, db.QueryRowContext(ctx, `SELECT COALESCE(details->>'origin',''), COALESCE(details->>'importId','')
		FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.created' AND resource_id=$3`,
		admin.TenantID, project.ID, manual.ID).Scan(&manualOrigin, &manualImportID))
	if manualOrigin != "" || manualImportID != "" {
		t.Fatalf("manual CreateWorkItem should not carry origin/importId, got origin=%q importId=%q", manualOrigin, manualImportID)
	}

	var summaryDetails []byte
	must(t, db.QueryRowContext(ctx, `SELECT details FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND resource_type='record_import'
			AND resource_id=$3 AND event_type='work_item.import_completed'`,
		admin.TenantID, project.ID, sess.ID).Scan(&summaryDetails))
	var summary map[string]any
	must(t, json.Unmarshal(summaryDetails, &summary))
	if len(summary) != 10 || summary["mode"] != "create" || summary["updatedRows"] != float64(0) || summary["unchangedRows"] != float64(0) ||
		summary["importId"] != sess.ID || summary["typeId"] != "bug" || summary["status"] != importexport.RecordImportStatusPartiallySucceeded ||
		summary["totalRows"] != float64(3) || summary["createdRows"] != float64(2) ||
		summary["failedRows"] != float64(1) || summary["skippedRows"] != float64(0) {
		t.Fatalf("unexpected import summary audit details: %+v", summary)
	}

	assertTerminalImport(t, db, admin.TenantID, project.ID, sess.ID)

	// Verify private import still wrote audit_events, but outbox customer_visible is false.
	var privCustomerVisible bool
	must(t, db.QueryRowContext(ctx, `SELECT o.customer_visible
		FROM audit_events a JOIN event_outbox o ON o.event_id = a.id
		WHERE a.tenant_id=$1 AND a.project_id=$2 AND a.resource_type='record_import'
			AND a.resource_id=$3 AND a.event_type='work_item.import_completed'`,
		admin.TenantID, project.ID, privSess.ID).Scan(&privCustomerVisible))
	if privCustomerVisible {
		t.Fatalf("expected private-type work_item.import_completed to be non-customer-visible")
	}

	// Verify customer subscription feed contains:
	// - 2 imported work_item.created with origin="import" and importId=sess.ID
	// - 1 manual work_item.created without origin/importId
	// - 1 work_item.import_completed for sess.ID (and NONE for privSess.ID)
	feed, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, eventActor(appActor), sub.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	var seenImportedCreated, seenManualCreated, seenImportCompleted int
	for _, ev := range feed.Items {
		switch ev.Type {
		case "work_item.created":
			if ev.Resource.ID == manual.ID {
				if _, hasOrigin := ev.Data["origin"]; hasOrigin {
					t.Fatalf("manual event leaked origin: %+v", ev)
				}
				if _, hasImport := ev.Data["importId"]; hasImport {
					t.Fatalf("manual event leaked importId: %+v", ev)
				}
				seenManualCreated++
			} else {
				var origin, impID string
				must(t, json.Unmarshal(ev.Data["origin"], &origin))
				must(t, json.Unmarshal(ev.Data["importId"], &impID))
				if origin != "import" || impID != sess.ID {
					t.Fatalf("unexpected imported work_item.created payload: %+v", ev.Data)
				}
				seenImportedCreated++
			}
		case "work_item.import_completed":
			if ev.Resource.Type != "record_import" || ev.Resource.ID != sess.ID || ev.Resource.Revision != 0 {
				t.Fatalf("unexpected import_completed resource: %+v", ev.Resource)
			}
			var got struct {
				Mode                       string
				UpdatedRows, UnchangedRows int
				ImportID                   string `json:"importId"`
				TypeID                     string `json:"typeId"`
				Status                     string `json:"status"`
				TotalRows                  int    `json:"totalRows"`
				CreatedRows                int    `json:"createdRows"`
				FailedRows                 int    `json:"failedRows"`
				SkippedRows                int    `json:"skippedRows"`
			}
			raw, err := json.Marshal(ev.Data)
			must(t, err)
			must(t, json.Unmarshal(raw, &got))
			if len(ev.Data) != 10 || got.Mode != "create" || got.UpdatedRows != 0 || got.UnchangedRows != 0 ||
				got.ImportID != sess.ID || got.TypeID != "bug" || got.Status != importexport.RecordImportStatusPartiallySucceeded ||
				got.TotalRows != 3 || got.CreatedRows != 2 || got.FailedRows != 1 || got.SkippedRows != 0 {
				t.Fatalf("unexpected import_completed event data: %+v", got)
			}
			seenImportCompleted++
		}
	}
	if seenImportedCreated != 2 || seenManualCreated != 1 || seenImportCompleted != 1 {
		t.Fatalf("unexpected feed counts: importedCreated=%d manualCreated=%d importCompleted=%d (total items=%d)",
			seenImportedCreated, seenManualCreated, seenImportCompleted, len(feed.Items))
	}

	failed, err := repo.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if failed == nil || failed.SubscriptionID != hook.ID || failed.Event.Resource.ID != sess.ID {
		t.Fatal("missing public import delivery")
	}
	must(t, repo.OpenPlatform.FinishWebhookDelivery(ctx, *failed, openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusGone}))

	// A delayed import can finish shortly before its session expires.
	_, err = db.ExecContext(ctx, `UPDATE record_import_sessions
        SET created_at=now()-interval '8 days', expires_at=now()-interval '1 second'
        WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, sess.ID)
	must(t, err)
	cleaned, err := importer.CleanupExpiredRecordImports(ctx)
	must(t, err)
	if cleaned != 1 {
		t.Fatalf("cleaned %d sessions, want 1", cleaned)
	}
	checkSummary := func(want bool) {
		t.Helper()
		page, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, eventActor(appActor), sub.ID, openplatformfixture.EventFeedQuery{})
		must(t, err)
		found := false
		for _, item := range page.Items {
			if item.Type == "work_item.import_completed" {
				if item.Resource.ID != sess.ID || string(item.Data["createdRows"]) != "2" {
					t.Fatal("summary no longer matches the completed public import")
				}
				found = true
			}
		}
		if found != want {
			t.Fatalf("import summary visible = %t, want %t", found, want)
		}
	}
	checkSummary(true)
	_, err = repo.OpenPlatform.ReplayWebhookDelivery(ctx, eventActor(appActor), hook.ID, failed.ID)
	must(t, err)
	replay, err := repo.OpenPlatform.LeaseWebhookDelivery(ctx)
	must(t, err)
	if replay == nil || replay.ID != failed.ID || replay.Event.ID != failed.Event.ID ||
		replay.Event.Resource.ID != sess.ID || string(replay.Event.Data["createdRows"]) != "2" {
		t.Fatal("cleanup changed the replayed import summary")
	}
	must(t, repo.OpenPlatform.FinishWebhookDelivery(ctx, *replay, openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusNoContent}))

	// The manual creation follows the summary. A cursor immediately before
	// the summary must expire instead of silently advancing to that creation.
	prior, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, eventActor(appActor), sub.ID, openplatformfixture.EventFeedQuery{Limit: 2})
	must(t, err)
	if len(prior.Items) != 2 || !prior.HasMore || len(feed.Items) != 4 || feed.Items[2].Resource.ID != sess.ID || feed.Items[3].Resource.ID != manual.ID {
		t.Fatal("expected two imported creations, the summary, then a fresh creation")
	}
	_, err = db.ExecContext(ctx, `UPDATE event_outbox SET occurred_at=now()-interval '8 days'
        WHERE tenant_id=$1 AND project_id=$2 AND event_id=$3`, admin.TenantID, project.ID, failed.Event.ID)
	must(t, err)
	_, err = repo.OpenPlatform.EventSubscriptionEvents(ctx, eventActor(appActor), sub.ID, openplatformfixture.EventFeedQuery{Cursor: prior.NextCursor})
	assertImportErrorCode(t, err, http.StatusGone, "event_cursor_expired")
	_, err = db.ExecContext(ctx, `UPDATE entity_types SET visibility='participants'
		WHERE (tenant_id,project_id,id)=($1,$2,'bug')`, admin.TenantID, project.ID)
	must(t, err)
	checkSummary(false)
}

func TestRecordImportAutomationIncludeImportedOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入自动化触发空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name:       "导入自动化项目",
		SpaceID:    space.ID,
		TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)

	scopes := []string{"events:read", "work_items:read", "work_items:write"}
	app, err := repo.OpenPlatform.CreateApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{
		Name:       "自动化执行应用",
		Visibility: "private",
		Scopes:     scopes,
	})
	must(t, err)
	installed, err := repo.OpenPlatform.InstallApplication(ctx, testSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{
		ApplicationID: app.ID,
		Scopes:        scopes,
	})
	must(t, err)
	installationID := installed.Installation.ID
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, installationID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)

	// Reject includeImported on non-work_item.created trigger.
	_, err = repo.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "bad-include-imported", automationmodel.AutomationRuleInput{
		Name:           "非法的包含导入配置",
		InstallationID: installationID,
		Enabled:        true,
		Trigger: automationmodel.AutomationTrigger{
			EventType:       "work_item.updated",
			TypeID:          "bug",
			IncludeImported: true,
		},
		Actions: []automationmodel.AutomationAction{{
			Kind:   "set_fields",
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"nope"`)},
		}},
	})
	assertImportErrorCode(t, err, http.StatusBadRequest, "invalid_automation_definition")

	// Rule 1: default (includeImported=false) sets evidence="from-default".
	_, err = repo.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "rule-default", automationmodel.AutomationRuleInput{
		Name:           "默认忽略导入",
		InstallationID: installationID,
		Enabled:        true,
		Trigger: automationmodel.AutomationTrigger{
			EventType: "work_item.created",
			TypeID:    "bug",
		},
		Actions: []automationmodel.AutomationAction{{
			Kind:   "set_fields",
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"from-default"`)},
		}},
	})
	must(t, err)

	// Rule 2: includeImported=true spawns a requirement.
	_, err = repo.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, "rule-imported", automationmodel.AutomationRuleInput{
		Name:           "显式包含导入",
		InstallationID: installationID,
		Enabled:        true,
		Trigger: automationmodel.AutomationTrigger{
			EventType:       "work_item.created",
			TypeID:          "bug",
			IncludeImported: true,
		},
		Actions: []automationmodel.AutomationAction{{
			Kind:   "create_record",
			TypeID: "requirement",
			Title:  "导入自动生成的需求",
		}},
	})
	must(t, err)

	// Import 2 bugs.
	csvBody := "__title,priority\n名称,优先级\n导入自动化1,urgent\n导入自动化2,normal\n"
	sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportbiz.RecordImportFormatCSV,
		FileName:   "auto.csv",
		Content:    strings.NewReader(csvBody),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    preview.PreviewHash,
		IdempotencyKey: "apply-auto-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 10)

	for range 20 {
		worked, err := repo.Automation.RunNextAutomation(ctx)
		must(t, err)
		if !worked {
			break
		}
	}

	assertRunCount := func(ruleID string, want int) {
		t.Helper()
		var got int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM automation_runs
			WHERE tenant_id=$1 AND project_id=$2 AND rule_id=$3 AND status='succeeded'`,
			admin.TenantID, project.ID, ruleID).Scan(&got))
		if got != want {
			t.Fatalf("rule %s expected %d succeeded runs, got %d", ruleID, want, got)
		}
	}
	assertRunCount("rule-default", 0)
	assertRunCount("rule-imported", 2)

	// PreviewAutomationRule on an imported event respects includeImported too.
	var importedEventID string
	must(t, db.QueryRowContext(ctx, `SELECT id FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.created' AND details->>'importId'=$3
		ORDER BY occurred_at ASC LIMIT 1`,
		admin.TenantID, project.ID, sess.ID).Scan(&importedEventID))
	prevDefault, err := repo.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, "rule-default", automationmodel.AutomationPreviewInput{EventID: importedEventID})
	must(t, err)
	if prevDefault.Status != "skipped" || prevDefault.ReasonCode != "trigger_mismatch" {
		t.Fatalf("expected rule-default preview on imported event to be trigger_mismatch, got %+v", prevDefault)
	}
	prevImported, err := repo.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, "rule-imported", automationmodel.AutomationPreviewInput{EventID: importedEventID})
	must(t, err)
	if prevImported.Status != "would_apply" {
		t.Fatalf("expected rule-imported preview on imported event to be would_apply, got %+v", prevImported)
	}

	// Now create 1 manual work item: BOTH rule-default and rule-imported must fire.
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug",
		Title:  "手工触发自动化",
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
	}, "")
	must(t, err)
	for range 20 {
		worked, err := repo.Automation.RunNextAutomation(ctx)
		must(t, err)
		if !worked {
			break
		}
	}
	assertRunCount("rule-default", 1)
	assertRunCount("rule-imported", 3)
}

func TestRecordImportCompletionNotificationAndNoPerAssigneeSpamOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	notifications := repo.Notifications
	importer := repo.ImportExport
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "导入通知空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForTest(admin), space.ID, draft)
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name:       "导入通知项目",
		SpaceID:    space.ID,
		TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, assignee.MemberID, "editor")
	must(t, err)

	// 1. Partially succeeded import assigning rows to assignee:
	//    - assignee gets ZERO inbox notifications
	//    - initiator (admin) gets ONE record_import_completed notification with errorReportUrl
	csvPartial := strings.Join([]string{
		"__title,priority,__assignees",
		"名称,优先级,负责人",
		"通知测试A,urgent," + assignee.MemberID,
		"通知测试B,normal," + assignee.MemberID,
		",normal," + assignee.MemberID,
	}, "\n") + "\n"
	partialSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportbiz.RecordImportFormatCSV,
		FileName:   "partial-notify.csv",
		Content:    strings.NewReader(csvPartial),
	})
	must(t, err)
	partialPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, partialSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, partialSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    partialPreview.PreviewHash,
		IdempotencyKey: "apply-notify-partial",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 10)

	assigneeInbox, err := notifications.MemberNotifications(ctx, testSubject(assignee), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if len(assigneeInbox.Items) != 0 || assigneeInbox.UnreadCount != 0 {
		t.Fatalf("expected zero per-assignee notifications during import, got %+v", assigneeInbox)
	}

	adminInbox, err := notifications.MemberNotifications(ctx, testSubject(admin), notificationfixture.MemberNotificationQuery{
		ProjectID: project.ID,
		Kind:      "record_import_completed",
	})
	must(t, err)
	if len(adminInbox.Items) != 1 || adminInbox.UnreadCount != 1 {
		t.Fatalf("expected 1 record_import_completed notification for initiator, got %+v", adminInbox)
	}
	notice := adminInbox.Items[0]
	wantErrURL := "/open/v1/projects/" + project.ID + "/record-imports/" + partialSess.ID + "/errors"
	if notice.Kind != "record_import_completed" || notice.ImportID != partialSess.ID ||
		notice.Status != importexport.RecordImportStatusPartiallySucceeded ||
		notice.EventType != "work_item.import_completed" ||
		notice.ProjectID != project.ID || notice.Actionable || notice.TriggerActor != nil {
		t.Fatalf("unexpected notification header: %+v", notice)
	}
	if notice.Content == nil || notice.Content.Title != "工作项批量导入部分成功" ||
		notice.Content.ErrorReportURL != wantErrURL ||
		len(notice.Content.Paragraphs) != 1 || notice.Content.Paragraphs[0] != "partial-notify.csv" ||
		len(notice.Content.Fields) != 4 ||
		notice.Content.Fields[0].Value != "3" || notice.Content.Fields[1].Value != "2" ||
		notice.Content.Fields[2].Value != "1" || notice.Content.Fields[3].Value != "0" || notice.Content.ImportResult == nil ||
		*notice.Content.ImportResult != (notificationbiz.NotificationImportResult{FileName: "partial-notify.csv", TotalRows: 3, CreatedRows: 2, FailedRows: 1}) {
		t.Fatalf("unexpected partial notification content: %+v", notice.Content)
	}

	// Mark read works and clears unread count.
	marked, err := notifications.MarkMemberNotificationRead(ctx, testSubject(admin), notice.ID, notice.MergeCount)
	must(t, err)
	if marked.ReadAt == nil {
		t.Fatalf("expected ReadAt to be populated after MarkMemberNotificationRead")
	}
	unread, err := notifications.CountUnreadMemberNotifications(ctx, testSubject(admin), project.ID, "record_import_completed")
	must(t, err)
	if unread != 0 {
		t.Fatalf("expected 0 unread record_import_completed notifications, got %d", unread)
	}

	// 2. Clean 100% succeeded import initiated by assignee -> notification omits ErrorReportURL;
	//    removing assignee from project hides their notification.
	csvOK := "__title,priority\n名称,优先级\n全部成功1,urgent\n全部成功2,normal\n"
	okSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, assignee), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportbiz.RecordImportFormatCSV,
		FileName:   "ok-notify.csv",
		Content:    strings.NewReader(csvOK),
	})
	must(t, err)
	okPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, assignee), project.ID, okSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, assignee), project.ID, okSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    okPreview.PreviewHash,
		IdempotencyKey: "apply-notify-ok",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 10)
	assertTerminalImport(t, db, admin.TenantID, project.ID, okSess.ID)

	assigneeInbox, err = notifications.MemberNotifications(ctx, testSubject(assignee), notificationfixture.MemberNotificationQuery{
		Kind: "record_import_completed",
	})
	must(t, err)
	if len(assigneeInbox.Items) != 1 || assigneeInbox.Items[0].Status != importexport.RecordImportStatusSucceeded ||
		assigneeInbox.Items[0].Content == nil || assigneeInbox.Items[0].Content.Title != "工作项批量导入完成" ||
		assigneeInbox.Items[0].Content.ErrorReportURL != "" {
		t.Fatalf("expected clean succeeded notification without errorReportUrl, got %+v", assigneeInbox)
	}

	// 3. Canceled queued import emits work_item.import_completed + canceled notification.
	cancelSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportbiz.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportbiz.RecordImportFormatCSV,
		FileName:   "cancel-notify.csv",
		Content:    strings.NewReader(csvOK),
	})
	must(t, err)
	cancelPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, cancelSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, cancelSess.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash:    cancelPreview.PreviewHash,
		IdempotencyKey: "apply-notify-cancel",
	})
	must(t, err)
	canceled, err := importer.CancelRecordImport(ctx, importExportActorForTest(t, admin), project.ID, cancelSess.ID)
	must(t, err)
	assertTerminalImport(t, db, admin.TenantID, project.ID, cancelSess.ID)
	if canceled.Status != importexport.RecordImportStatusCanceled || canceled.SkippedRows != 2 {
		t.Fatalf("unexpected canceled session: %+v", canceled)
	}
	adminInbox, err = notifications.MemberNotifications(ctx, testSubject(admin), notificationfixture.MemberNotificationQuery{
		UnreadOnly: true,
		Kind:       "record_import_completed",
	})
	must(t, err)
	if len(adminInbox.Items) != 1 || adminInbox.Items[0].ImportID != cancelSess.ID ||
		adminInbox.Items[0].Status != importexport.RecordImportStatusCanceled ||
		adminInbox.Items[0].Content == nil || adminInbox.Items[0].Content.Title != "工作项批量导入已取消" ||
		adminInbox.Items[0].Content.ErrorReportURL == "" {
		t.Fatalf("expected canceled notification with errorReportUrl, got %+v", adminInbox)
	}

	// Clear assignee's active assignments, then remove assignee from project -> revokes visibility of their import notification.
	records, err := repo.ProjectRecords(ctx, workItemActor(admin), project.ID)
	must(t, err)
	for _, rec := range records {
		if len(rec.AssigneeIDs) > 0 {
			_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, rec.ID, workitemtx.UpdateRecordTxInput{
				Revision:    rec.Revision,
				AssigneeIDs: []string{},
			})
			must(t, err)
		}
	}
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, assignee.MemberID))
	assigneeInbox, err = notifications.MemberNotifications(ctx, testSubject(assignee), notificationfixture.MemberNotificationQuery{
		Kind: "record_import_completed",
	})
	must(t, err)
	if len(assigneeInbox.Items) != 0 || assigneeInbox.UnreadCount != 0 {
		t.Fatalf("removed project member should not see import completion notification: %+v", assigneeInbox)
	}
}
