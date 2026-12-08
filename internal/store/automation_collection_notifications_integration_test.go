package store_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func TestAutomationCollectionNotificationsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	original := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	replacement := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "定时集合通知")
	must(t, err)
	definition := batchWorkflowMigrationConfiguration()
	definition.Fields = append(definition.Fields,
		store.ProjectField{ID: "eligible", Key: "eligible", Name: "需要提醒", Kind: "boolean"},
		store.ProjectField{ID: "sealed", Key: "sealed", Name: "仅参与者可见", Kind: "boolean"},
	)
	definition.Types[1].FieldBindings = []store.ProjectFieldBinding{{FieldID: "eligible"}, {FieldID: "sealed"}}
	definition.Types[1].VisibilityRules = []store.WorkItemVisibilityRule{{
		ID: "sealed-no-application", Name: "封存后仅参与人员可见", Match: "all", Participants: true,
		Conditions: []store.WorkItemVisibilityCondition{{FieldID: "sealed", Operator: "equals", Value: json.RawMessage("true")}},
	}}
	published := publishDefinitionFixture(t, repo, owner, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "筛选未关闭事项并提醒", SpaceID: space.ID}, published.Revision)
	must(t, err)
	for _, member := range []store.Principal{original, replacement} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	credential := installStatusAutomationApp(t, repo, owner, project)
	const ruleID = "open-issue-reminder"
	const message = "请查看未关闭的工作项。"
	const noRecipients = "automation_notification_no_recipients"
	day := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour)
	firstSlot := day.Add(8 * time.Hour)
	input := store.AutomationRuleInput{
		Name: "每日未关闭事项提醒", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{TypeID: "issue", EventType: "automation.collection_scheduled",
			Collection: &store.AutomationCollectionSchedule{
				Frequency: "day", Every: 1, StartDate: day.Format(time.DateOnly), LocalTime: "08:00", TimeZone: "UTC",
				Filters: []store.AutomationCollectionFilter{{Kind: "status", Operator: "not_in", WorkflowID: "issue-flow", StatusIDs: []string{"closed"}}},
			}},
		Conditions: []store.AutomationCondition{{FieldID: "eligible", Equals: json.RawMessage("true")}},
		Action: store.AutomationAction{Kind: "send_notification",
			Recipients:           []store.AutomationNotificationRecipient{{Kind: "record_assignees"}},
			NotificationTemplate: &store.NotificationTemplate{Title: message}},
	}
	server := memberAPI(t, repo, owner)
	path := "/open/v1/projects/" + project.ID + "/automation-rules/" + ruleID
	request := func(method, suffix string, payload any) []byte {
		t.Helper()
		var content []byte
		if payload != nil {
			var err error
			content, err = json.Marshal(payload)
			must(t, err)
		}
		req := httptest.NewRequest(method, path+suffix, bytes.NewReader(content))
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("%s %s returned %d: %s", method, suffix, response.Code, response.Body)
		}
		return response.Body.Bytes()
	}
	var rule store.AutomationRule
	must(t, json.Unmarshal(request(http.MethodPut, "", input), &rule))
	if rule.Action.Kind != "send_notification" || rule.Action.NotificationTemplate == nil || rule.Action.NotificationTemplate.Title != message {
		t.Fatalf("collection authoring did not preserve its action: %+v", rule)
	}

	create := func(title, eligible, sealed string, ids ...string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
			TypeID: "issue", Title: title, AssigneeIDs: ids,
			Values: map[string]json.RawMessage{"eligible": json.RawMessage(eligible), "sealed": json.RawMessage(sealed)},
		}, "")
		must(t, err)
		return item
	}
	closeRecord := func(item store.Record) {
		t.Helper()
		for _, status := range []string{"reviewing", "closed"} {
			updated, err := updateRecordForTest(repo, ctx, owner, project.ID, item.ID,
				store.UpdateRecordInput{Revision: item.Revision, Status: &status})
			must(t, err)
			item = updated
		}
	}
	first := create("第一条提醒", "true", "false", original.MemberID)
	unassigned := create("当前无收件人", "true", "false")
	for i := range 24 {
		create(fmt.Sprintf("缺少经办人的匹配项 %d", i), "true", "false")
	}
	closeRecord(create("已关闭的事项", "true", "false", original.MemberID))
	for i := range 23 {
		create(fmt.Sprintf("条件不符 %d", i), "false", "false", original.MemberID)
	}
	late := create("跨页后改派", "true", "false", original.MemberID)
	sameRecipient := create("同一经办人负责另一事项", "true", "false", original.MemberID)
	withdrawn := create("处理前关闭", "true", "false", original.MemberID)
	create("application-hidden-inbox-source", "true", "true", original.MemberID)
	archived := create("工作项已归档", "true", "false", original.MemberID)
	_, err = setWorkItemArchived(repo, ctx, owner, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, archived.ID), true)
	must(t, err)

	var preview automationkit.AutomationCollectionPreview
	raw := request(http.MethodGet, "/collection-preview", nil)
	must(t, json.Unmarshal(raw, &preview))
	if !preview.Truncated || len(preview.Samples) != 25 || preview.NextScheduledFor == nil || !preview.NextScheduledFor.Equal(firstSlot) {
		t.Fatalf("notification preview changed collection sampling: %+v", preview)
	}
	if actual := preview.Samples[0]; actual.RecordID != first.ID || actual.ActionStatus != "would_apply" || actual.ReasonCode != "" {
		t.Fatalf("expected first sample to have an eligible recipient: %+v", actual)
	}
	if actual := preview.Samples[1]; actual.RecordID != unassigned.ID || actual.ActionStatus != "skipped" || actual.ReasonCode != noRecipients {
		t.Fatalf("expected no-recipient sample to report a skip: %+v", actual)
	}
	for _, field := range []string{"recipientMemberId", "recipientCount", "application-hidden-inbox-source"} {
		if strings.Contains(string(raw), field) {
			t.Fatalf("preview disclosed %q: %s", field, raw)
		}
	}
	inbox := func(actor store.Principal) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, openPlatformSubject(actor), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		return page
	}
	batches := func() []automationkit.AutomationCollectionBatch {
		t.Helper()
		page, err := store.AutomationServiceForTest(repo).ListAutomationCollectionBatches(ctx, store.AutomationActorForTest(owner), project.ID, ruleID, automationkit.RecordPageQuery{})
		must(t, err)
		return page.Items
	}
	next := func(when time.Time) bool {
		t.Helper()
		advanced, err := store.AutomationServiceForTest(repo).RunNextAutomationCollection(ctx, when)
		must(t, err)
		return advanced
	}
	drain := func(when time.Time) {
		t.Helper()
		for range 6 {
			if !next(when) {
				return
			}
		}
		t.Fatal("collection worker did not finish its bounded batch")
	}
	if len(inbox(original).Items) != 0 || len(batches()) != 0 || next(firstSlot.Add(-time.Microsecond)) {
		t.Fatal("collection preview wrote data or ran before its scheduled time")
	}
	if !next(firstSlot) {
		t.Fatal("collection worker failed to open its scheduled batch")
	}
	opened := batches()
	if len(opened) != 1 || opened[0].Status != "running" {
		t.Fatalf("invalid batch opening receipt: %+v", opened)
	}
	create("批次开启后新增的工作项", "true", "false", original.MemberID)
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications ADD CONSTRAINT reject_test_collection_notice CHECK
		(kind <> 'automation_work_item') NOT VALID`)
	must(t, err)
	if _, err := store.AutomationServiceForTest(repo).RunNextAutomationCollection(ctx, firstSlot); err == nil {
		t.Fatal("batch acknowledged a page whose notice write failed")
	}
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(owner), project.ID, ruleID, automationkit.RecordPageQuery{Limit: 100})
	must(t, err)
	if batches()[0].MatchedCount != 0 || len(runs.Items) != 0 || len(inbox(original).Items) != 0 {
		t.Fatalf("failed page wrote cursor, receipts or notifications: %+v", runs.Items)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_test_collection_notice`)
	must(t, err)
	if !next(firstSlot) {
		t.Fatal("collection worker failed to retry the first page")
	}
	firstPage := batches()[0]
	if firstPage.Status != "running" || firstPage.MatchedCount != 26 || firstPage.SucceededCount != 1 ||
		firstPage.SkippedCount != 25 || len(inbox(original).Items) != 1 {
		t.Fatalf("raw page advanced past its configured boundary: %+v", firstPage)
	}
	_, err = updateRecordForTest(repo, ctx, owner, project.ID, late.ID, store.UpdateRecordInput{
		Revision: late.Revision, AssigneeIDs: []string{replacement.MemberID},
	})
	must(t, err)
	closeRecord(withdrawn)
	workers := make(chan error, 4)
	for range cap(workers) {
		go func() {
			_, err := store.AutomationServiceForTest(repo).RunNextAutomationCollection(ctx, firstSlot)
			workers <- err
		}()
	}
	for range cap(workers) {
		must(t, <-workers)
	}
	drain(firstSlot)
	done := batches()[0]
	if done.ID != opened[0].ID || done.Status != "completed" || done.MatchedCount != 28 ||
		done.SucceededCount != 3 || done.SkippedCount != 25 || done.FailedCount != 0 {
		t.Fatalf("batch did not preserve live filters, enrollment or deduplication: %+v", done)
	}
	originalInbox, replacementInbox := inbox(original), inbox(replacement)
	if len(originalInbox.Items) != 2 || len(replacementInbox.Items) != 1 || replacementInbox.Items[0].RecordID != late.ID {
		t.Fatalf("current recipients were duplicated, missed, or taken from an old page: %+v %+v", originalInbox, replacementInbox)
	}
	for _, id := range []string{first.ID, sameRecipient.ID} {
		if !slices.ContainsFunc(originalInbox.Items, func(item notificationfixture.MemberNotification) bool {
			return item.RecordID == id && item.Content != nil && item.Content.Title == message
		}) {
			t.Fatalf("separate work items were not kept separate in the inbox: %+v", originalInbox)
		}
	}
	runs, err = store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(owner), project.ID, ruleID, automationkit.RecordPageQuery{Limit: 100})
	must(t, err)
	if len(runs.Items) != done.MatchedCount || !slices.ContainsFunc(runs.Items, func(run automationkit.AutomationRun) bool {
		return run.SourceRecordID == unassigned.ID && run.Status == "skipped" && run.ReasonCode == noRecipients
	}) {
		t.Fatalf("collection receipt did not agree with preview's skip reason: %+v", runs.Items)
	}
	for _, run := range runs.Items {
		if run.CollectionBatchID != done.ID || run.ResultRecordID != "" || run.EventID != "" {
			t.Fatalf("notification execution mutated a record or lost its batch: %+v", run)
		}
	}

	secondSlot := firstSlot.AddDate(0, 0, 1)
	if !next(secondSlot) {
		t.Fatal("failed to open next occurrence")
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, credential.Installation.ID, project.ID))
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, credential.Installation.ID, project.ID, "editor")
	must(t, err)
	drain(secondSlot)
	history := batches()
	if len(history) != 2 || history[0].Status != "canceled" || history[0].MatchedCount != 0 || len(inbox(original).Items) != 2 {
		t.Fatalf("revoked installation delivered within the already-open batch: %+v", history)
	}
}
