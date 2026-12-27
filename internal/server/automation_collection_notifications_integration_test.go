package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationCollectionNotificationsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	notifications := world.Notifications
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	original := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	replacement := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "定时集合通知")
	must(t, err)
	definition := projectfixture.BatchWorkflowMigrationDefinition()
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: "eligible", Key: "eligible", Name: "需要提醒", Kind: "boolean"},
		configmodel.ProjectField{ID: "sealed", Key: "sealed", Name: "仅参与者可见", Kind: "boolean"},
	)
	definition.Types[1].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "eligible"}, {FieldID: "sealed"}}
	definition.Types[1].VisibilityRules = []configmodel.WorkItemVisibilityRule{{
		ID: "sealed-no-application", Name: "封存后仅参与人员可见", Match: "all", Participants: true,
		Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "sealed", Operator: "equals", Value: json.RawMessage("true")}},
	}}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{
		Name: "筛选未关闭事项并提醒", SpaceID: space.ID}, definition)
	must(t, err)
	for _, member := range []testworld.Actor{original, replacement} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	credential := installStatusAutomationApp(t, world, owner, project)
	const ruleID = "open-issue-reminder"
	const message = "请查看未关闭的工作项。"
	const noRecipients = "automation_notification_no_recipients"
	day := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour)
	firstSlot := day.Add(8 * time.Hour)
	input := automationmodel.AutomationRuleInput{
		Name: "每日未关闭事项提醒", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{TypeID: "issue", EventType: "automation.collection_scheduled",
			Collection: &automationmodel.AutomationCollectionSchedule{
				Frequency: "day", Every: 1, StartDate: day.Format(time.DateOnly), LocalTime: "08:00", TimeZone: "UTC",
				Filters: []automationmodel.AutomationCollectionFilter{{Kind: "status", Operator: "not_in", WorkflowID: "issue-flow", StatusIDs: []string{"closed"}}},
			}},
		Conditions: []automationmodel.AutomationCondition{{FieldID: "eligible", Operator: "eq", Value: json.RawMessage("true")}},
		Actions: []automationmodel.AutomationAction{{Kind: "send_notification",
			Recipients:           []automationmodel.AutomationNotificationRecipient{{Kind: "record_assignees"}},
			NotificationTemplate: &notificationmodel.NotificationTemplate{Title: message}}},
	}
	server := memberTestHandler(t, world, owner, api.Config{})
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
	var rule automationmodel.AutomationRule
	must(t, json.Unmarshal(request(http.MethodPut, "", input), &rule))
	if len(rule.Actions) != 1 || rule.Actions[0].Kind != "send_notification" || rule.Actions[0].NotificationTemplate == nil || rule.Actions[0].NotificationTemplate.Title != message {
		t.Fatalf("collection authoring did not preserve its action: %+v", rule)
	}

	create := func(title, eligible, sealed string, ids ...string) workitemmodel.Record {
		t.Helper()
		item, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, owner), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "issue", Title: title, AssigneeIDs: ids,
			Values: map[string]json.RawMessage{"eligible": json.RawMessage(eligible), "sealed": json.RawMessage(sealed)},
		}, "")
		must(t, err)
		return item
	}
	closeRecord := func(item workitemmodel.Record) {
		t.Helper()
		for _, status := range []string{"reviewing", "closed"} {
			updated, err := world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID,
				workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &status})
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
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, archived.ID, lifecycleFixtureRevision(t, world, owner, project.ID, archived.ID), true)
	must(t, err)

	var preview automationmodel.AutomationCollectionPreview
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
	inbox := func(actor testworld.Actor) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, identityTestSubject(t, actor), notificationfixture.MemberNotificationQuery{Kind: "automation_work_item"})
		must(t, err)
		return page
	}
	batches := func() []automationmodel.AutomationCollectionBatch {
		t.Helper()
		page, err := world.Automation.ListAutomationCollectionBatches(ctx, automationActorForAPITest(t, owner), project.ID, ruleID, automationmodel.RecordPageQuery{})
		must(t, err)
		return page.Items
	}
	next := func(when time.Time) bool {
		t.Helper()
		advanced, err := world.Automation.RunNextAutomationCollection(ctx, when)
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
	if _, err := world.Automation.RunNextAutomationCollection(ctx, firstSlot); err == nil {
		t.Fatal("batch acknowledged a page whose notice write failed")
	}
	runs, err := world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, owner), project.ID, ruleID, automationmodel.RecordPageQuery{Limit: 100})
	must(t, err)
	if batches()[0].MatchedCount != 0 || len(runs.Items) != 0 || len(inbox(original).Items) != 0 {
		t.Fatalf("failed page wrote cursor, receipts or notifications: %+v", runs.Items)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_test_collection_notice`)
	must(t, err)
	if next(firstSlot) {
		t.Fatal("failed collection page retried before its backoff elapsed")
	}
	_, err = db.ExecContext(ctx, `UPDATE background_job_leases SET available_at = clock_timestamp() - interval '1 second'
		WHERE (queue_kind,tenant_id,scope_id)=('automation_collection',$1,$2) AND attempts=1 AND blocked_at IS NULL`,
		owner.TenantID, project.ID)
	must(t, err)
	if !next(firstSlot) {
		t.Fatal("collection worker failed to retry the first page")
	}
	firstPage := batches()[0]
	if firstPage.Status != "running" || firstPage.MatchedCount != 26 || firstPage.SucceededCount != 1 ||
		firstPage.SkippedCount != 25 || len(inbox(original).Items) != 1 {
		t.Fatalf("raw page advanced past its configured boundary: %+v", firstPage)
	}
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, owner), project.ID, late.ID, workitemtx.UpdateRecordTxInput{
		Revision: late.Revision, AssigneeIDs: []string{replacement.MemberID},
	})
	must(t, err)
	closeRecord(withdrawn)
	workers := make(chan error, 4)
	for range cap(workers) {
		go func() {
			_, err := world.Automation.RunNextAutomationCollection(ctx, firstSlot)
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
	runs, err = world.Automation.ListAutomationRuns(ctx, automationActorForAPITest(t, owner), project.ID, ruleID, automationmodel.RecordPageQuery{Limit: 100})
	must(t, err)
	if len(runs.Items) != done.MatchedCount || !slices.ContainsFunc(runs.Items, func(run automationmodel.AutomationRun) bool {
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
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, credential.Installation.ID, project.ID))
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, owner), owner.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	drain(secondSlot)
	history := batches()
	if len(history) != 2 || history[0].Status != "canceled" || history[0].MatchedCount != 0 || len(inbox(original).Items) != 2 {
		t.Fatalf("revoked installation delivered within the already-open batch: %+v", history)
	}
}
