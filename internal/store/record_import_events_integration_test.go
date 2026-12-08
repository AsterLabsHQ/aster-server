package store_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/importexportfixture"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestRecordImportWorkItemCreatedOriginAndSummaryEventOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	importer := importExportServiceForTest(db, repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "导入事件与订阅空间")
	must(t, err)

	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types = append(draft.Types, store.ProjectWorkItemType{
		ID:         "secret_bug",
		Key:        "secret_bug",
		Name:       "私密事项",
		Visibility: "participants",
	})
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name:    "导入事件项目",
		SpaceID: space.ID,
	}, release.Revision)
	must(t, err)

	scopes := []string{store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage, store.ApplicationScopeWorkItemsRead}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{
		Name:       "导入事件订阅应用",
		Visibility: "private",
		Scopes:     scopes,
	})
	must(t, err)
	installed, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{
		ApplicationID: app.ID,
		Scopes:        scopes,
	})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installed.Installation.ID, project.ID, "viewer")
	must(t, err)
	appActor := issueEventTestPrincipal(t, repo, installed, nil)

	sub, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(appActor), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: installed.Installation.ID,
		ProjectID:      project.ID,
		EventTypes:     []string{"work_item.created", "work_item.import_completed"},
	})
	must(t, err)

	// 1. Public type import: 2 valid rows + 1 invalid row (missing title) -> partially_succeeded.
	csvBody := strings.Join([]string{
		"__title,priority",
		"名称,优先级",
		"导入条目A,urgent",
		"导入条目B,normal",
		",normal",
	}, "\n") + "\n"
	sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportfixture.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportfixture.RecordImportFormatCSV,
		FileName:   "events.csv",
		Content:    strings.NewReader(csvBody),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID, importexportfixture.ApplyRecordImportInput{
		PreviewHash:    preview.PreviewHash,
		IdempotencyKey: "apply-events-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 10)

	// 2. Manual CreateRecord must NOT carry origin or importId.
	manual, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "bug",
		Title:  "手工创建条目",
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
	}, "")
	must(t, err)

	// 3. Private type import: audit summary + notification created, customer_visible must be false.
	privCSV := "__title\n名称\n私密导入条目\n"
	privSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportfixture.CreateRecordImportInput{
		TypeID:     "secret_bug",
		FileFormat: importexportfixture.RecordImportFormatCSV,
		FileName:   "private.csv",
		Content:    strings.NewReader(privCSV),
	})
	must(t, err)
	privPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, privSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, privSess.ID, importexportfixture.ApplyRecordImportInput{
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
		t.Fatalf("manual CreateRecord should not carry origin/importId, got origin=%q importId=%q", manualOrigin, manualImportID)
	}

	var summaryDetails []byte
	must(t, db.QueryRowContext(ctx, `SELECT details FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND resource_type='record_import'
			AND resource_id=$3 AND event_type='work_item.import_completed'`,
		admin.TenantID, project.ID, sess.ID).Scan(&summaryDetails))
	var summary map[string]any
	must(t, json.Unmarshal(summaryDetails, &summary))
	if summary["importId"] != sess.ID || summary["typeId"] != "bug" || summary["status"] != importexportfixture.RecordImportStatusPartiallySucceeded ||
		summary["totalRows"] != float64(3) || summary["createdRows"] != float64(2) ||
		summary["failedRows"] != float64(1) || summary["skippedRows"] != float64(0) {
		t.Fatalf("unexpected import summary audit details: %+v", summary)
	}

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
	feed, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(appActor), sub.ID, openplatformfixture.EventFeedQuery{})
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
				ImportID    string `json:"importId"`
				TypeID      string `json:"typeId"`
				Status      string `json:"status"`
				TotalRows   int    `json:"totalRows"`
				CreatedRows int    `json:"createdRows"`
				FailedRows  int    `json:"failedRows"`
				SkippedRows int    `json:"skippedRows"`
			}
			raw, err := json.Marshal(ev.Data)
			must(t, err)
			must(t, json.Unmarshal(raw, &got))
			if got.ImportID != sess.ID || got.TypeID != "bug" || got.Status != importexportfixture.RecordImportStatusPartiallySucceeded ||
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
}

func TestRecordImportAutomationIncludeImportedOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.NewTestAutomationStore(db)
	importer := importExportServiceForTest(db, repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "导入自动化触发空间")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name:    "导入自动化项目",
		SpaceID: space.ID,
	}, release.Revision)
	must(t, err)

	scopes := []string{store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{
		Name:       "自动化执行应用",
		Visibility: "private",
		Scopes:     scopes,
	})
	must(t, err)
	installed, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{
		ApplicationID: app.ID,
		Scopes:        scopes,
	})
	must(t, err)
	installationID := installed.Installation.ID
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installationID, project.ID, "editor")
	must(t, err)

	// Reject includeImported on non-work_item.created trigger.
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "bad-include-imported", store.AutomationRuleInput{
		Name:           "非法的包含导入配置",
		InstallationID: installationID,
		Enabled:        true,
		Trigger: store.AutomationTrigger{
			EventType:       "work_item.updated",
			TypeID:          "bug",
			IncludeImported: true,
		},
		Action: store.AutomationAction{
			Kind:   "set_fields",
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"nope"`)},
		},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")

	// Rule 1: default (includeImported=false) sets evidence="from-default".
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "rule-default", store.AutomationRuleInput{
		Name:           "默认忽略导入",
		InstallationID: installationID,
		Enabled:        true,
		Trigger: store.AutomationTrigger{
			EventType: "work_item.created",
			TypeID:    "bug",
		},
		Action: store.AutomationAction{
			Kind:   "set_fields",
			Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"from-default"`)},
		},
	})
	must(t, err)

	// Rule 2: includeImported=true spawns a requirement.
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "rule-imported", store.AutomationRuleInput{
		Name:           "显式包含导入",
		InstallationID: installationID,
		Enabled:        true,
		Trigger: store.AutomationTrigger{
			EventType:       "work_item.created",
			TypeID:          "bug",
			IncludeImported: true,
		},
		Action: store.AutomationAction{
			Kind:   "create_record",
			TypeID: "requirement",
			Title:  "导入自动生成的需求",
		},
	})
	must(t, err)

	// Import 2 bugs.
	csvBody := "__title,priority\n名称,优先级\n导入自动化1,urgent\n导入自动化2,normal\n"
	sess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportfixture.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportfixture.RecordImportFormatCSV,
		FileName:   "auto.csv",
		Content:    strings.NewReader(csvBody),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, sess.ID, importexportfixture.ApplyRecordImportInput{
		PreviewHash:    preview.PreviewHash,
		IdempotencyKey: "apply-auto-1",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 10)

	for range 20 {
		worked, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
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
	prevDefault, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "rule-default", automationkit.AutomationPreviewInput{EventID: importedEventID})
	must(t, err)
	if prevDefault.Status != "skipped" || prevDefault.ReasonCode != "trigger_mismatch" {
		t.Fatalf("expected rule-default preview on imported event to be trigger_mismatch, got %+v", prevDefault)
	}
	prevImported, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "rule-imported", automationkit.AutomationPreviewInput{EventID: importedEventID})
	must(t, err)
	if prevImported.Status != "would_apply" {
		t.Fatalf("expected rule-imported preview on imported event to be would_apply, got %+v", prevImported)
	}

	// Now create 1 manual work item: BOTH rule-default and rule-imported must fire.
	_, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "bug",
		Title:  "手工触发自动化",
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
	}, "")
	must(t, err)
	for range 20 {
		worked, err := store.AutomationServiceForTest(repo).RunNextAutomation(ctx)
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
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	importer := importExportServiceForTest(db, repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	assignee := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "导入通知空间")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name:    "导入通知项目",
		SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, assignee.MemberID, "editor")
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
	partialSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportfixture.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportfixture.RecordImportFormatCSV,
		FileName:   "partial-notify.csv",
		Content:    strings.NewReader(csvPartial),
	})
	must(t, err)
	partialPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, partialSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, partialSess.ID, importexportfixture.ApplyRecordImportInput{
		PreviewHash:    partialPreview.PreviewHash,
		IdempotencyKey: "apply-notify-partial",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 10)

	assigneeInbox, err := notifications.MemberNotifications(ctx, openPlatformSubject(assignee), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if len(assigneeInbox.Items) != 0 || assigneeInbox.UnreadCount != 0 {
		t.Fatalf("expected zero per-assignee notifications during import, got %+v", assigneeInbox)
	}

	adminInbox, err := notifications.MemberNotifications(ctx, openPlatformSubject(admin), notificationfixture.MemberNotificationQuery{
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
		notice.Status != importexportfixture.RecordImportStatusPartiallySucceeded ||
		notice.EventType != "work_item.import_completed" ||
		notice.ProjectID != project.ID || notice.Actionable || notice.TriggerActor != nil {
		t.Fatalf("unexpected notification header: %+v", notice)
	}
	if notice.Content == nil || notice.Content.Title != "工作项批量导入部分成功" ||
		notice.Content.ErrorReportURL != wantErrURL ||
		len(notice.Content.Paragraphs) != 1 || notice.Content.Paragraphs[0] != "partial-notify.csv" ||
		len(notice.Content.Fields) != 4 ||
		notice.Content.Fields[0].Value != "3" || notice.Content.Fields[1].Value != "2" ||
		notice.Content.Fields[2].Value != "1" || notice.Content.Fields[3].Value != "0" {
		t.Fatalf("unexpected partial notification content: %+v", notice.Content)
	}

	// Mark read works and clears unread count.
	marked, err := notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(admin), notice.ID)
	must(t, err)
	if marked.ReadAt == nil {
		t.Fatalf("expected ReadAt to be populated after MarkMemberNotificationRead")
	}
	unread, err := notifications.CountUnreadMemberNotifications(ctx, openPlatformSubject(admin), project.ID, "record_import_completed")
	must(t, err)
	if unread != 0 {
		t.Fatalf("expected 0 unread record_import_completed notifications, got %d", unread)
	}

	// 2. Clean 100% succeeded import initiated by assignee -> notification omits ErrorReportURL;
	//    removing assignee from project hides their notification.
	csvOK := "__title,priority\n名称,优先级\n全部成功1,urgent\n全部成功2,normal\n"
	okSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, assignee), project.ID, importexportfixture.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportfixture.RecordImportFormatCSV,
		FileName:   "ok-notify.csv",
		Content:    strings.NewReader(csvOK),
	})
	must(t, err)
	okPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, assignee), project.ID, okSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, assignee), project.ID, okSess.ID, importexportfixture.ApplyRecordImportInput{
		PreviewHash:    okPreview.PreviewHash,
		IdempotencyKey: "apply-notify-ok",
	})
	must(t, err)
	drainRecordImports(t, ctx, importer, 10)

	assigneeInbox, err = notifications.MemberNotifications(ctx, openPlatformSubject(assignee), notificationfixture.MemberNotificationQuery{
		Kind: "record_import_completed",
	})
	must(t, err)
	if len(assigneeInbox.Items) != 1 || assigneeInbox.Items[0].Status != importexportfixture.RecordImportStatusSucceeded ||
		assigneeInbox.Items[0].Content == nil || assigneeInbox.Items[0].Content.Title != "工作项批量导入完成" ||
		assigneeInbox.Items[0].Content.ErrorReportURL != "" {
		t.Fatalf("expected clean succeeded notification without errorReportUrl, got %+v", assigneeInbox)
	}

	// 3. Canceled queued import emits work_item.import_completed + canceled notification.
	cancelSess, err := importer.CreateRecordImport(ctx, importExportActorForTest(t, admin), project.ID, importexportfixture.CreateRecordImportInput{
		TypeID:     "bug",
		FileFormat: importexportfixture.RecordImportFormatCSV,
		FileName:   "cancel-notify.csv",
		Content:    strings.NewReader(csvOK),
	})
	must(t, err)
	cancelPreview, err := importer.PreviewRecordImport(ctx, importExportActorForTest(t, admin), project.ID, cancelSess.ID)
	must(t, err)
	_, err = importer.ApplyRecordImport(ctx, importExportActorForTest(t, admin), project.ID, cancelSess.ID, importexportfixture.ApplyRecordImportInput{
		PreviewHash:    cancelPreview.PreviewHash,
		IdempotencyKey: "apply-notify-cancel",
	})
	must(t, err)
	canceled, err := importer.CancelRecordImport(ctx, importExportActorForTest(t, admin), project.ID, cancelSess.ID)
	must(t, err)
	if canceled.Status != importexportfixture.RecordImportStatusCanceled || canceled.SkippedRows != 2 {
		t.Fatalf("unexpected canceled session: %+v", canceled)
	}
	adminInbox, err = notifications.MemberNotifications(ctx, openPlatformSubject(admin), notificationfixture.MemberNotificationQuery{
		UnreadOnly: true,
		Kind:       "record_import_completed",
	})
	must(t, err)
	if len(adminInbox.Items) != 1 || adminInbox.Items[0].ImportID != cancelSess.ID ||
		adminInbox.Items[0].Status != importexportfixture.RecordImportStatusCanceled ||
		adminInbox.Items[0].Content == nil || adminInbox.Items[0].Content.Title != "工作项批量导入已取消" ||
		adminInbox.Items[0].Content.ErrorReportURL == "" {
		t.Fatalf("expected canceled notification with errorReportUrl, got %+v", adminInbox)
	}

	// Clear assignee's active assignments, then remove assignee from project -> revokes visibility of their import notification.
	ws, err := readWorkItemWorkspace(repo, ctx, admin, project.ID)
	must(t, err)
	for _, rec := range ws.Records {
		if len(rec.AssigneeIDs) > 0 {
			_, err = updateRecordForTest(repo, ctx, admin, project.ID, rec.ID, store.UpdateRecordInput{
				Revision:    rec.Revision,
				AssigneeIDs: []string{},
			})
			must(t, err)
		}
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, assignee.MemberID))
	assigneeInbox, err = notifications.MemberNotifications(ctx, openPlatformSubject(assignee), notificationfixture.MemberNotificationQuery{
		Kind: "record_import_completed",
	})
	must(t, err)
	if len(assigneeInbox.Items) != 0 || assigneeInbox.UnreadCount != 0 {
		t.Fatalf("removed project member should not see import completion notification: %+v", assigneeInbox)
	}
}

func TestRecordImportBaselineSQLFunctionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)

	// Verify 0001_baseline.sql double-load idempotency via store.Migrate.
	must(t, store.Migrate(ctx, db))

	// Verify all SQL functions in the migrated schema type-check under check_function_bodies = on.
	tx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `SET LOCAL check_function_bodies = on`)
	must(t, err)

	rows, err := tx.QueryContext(ctx, `SELECT p.proname, pg_get_functiondef(p.oid)
		FROM pg_proc p
		JOIN pg_namespace n ON n.oid = p.pronamespace
		JOIN pg_language l ON l.oid = p.prolang
		WHERE n.nspname = current_schema() AND l.lanname = 'sql'
		ORDER BY p.proname`)
	must(t, err)
	type fnDef struct{ name, sql string }
	var defs []fnDef
	for rows.Next() {
		var d fnDef
		must(t, rows.Scan(&d.name, &d.sql))
		defs = append(defs, d)
	}
	must(t, rows.Err())
	must(t, rows.Close())
	if len(defs) == 0 {
		t.Fatalf("expected baseline SQL functions in schema")
	}
	foundImportFn := false
	for _, d := range defs {
		if d.name == "project_customer_record_import_event" {
			foundImportFn = true
		}
		if _, err := tx.ExecContext(ctx, d.sql); err != nil {
			t.Fatalf("SQL function %s failed check_function_bodies=on: %v", d.name, err)
		}
	}
	if !foundImportFn {
		t.Fatalf("missing project_customer_record_import_event function in baseline")
	}
}
