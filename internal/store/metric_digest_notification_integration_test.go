package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestMetricDigestInboxAndChannelUseCurrentAudienceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, channels := store.NewTestNotificationChannelStore(t, db, bytes.Repeat([]byte{7}, 32), "https://ones.example/#/projects/{projectId}/work/{workItemId}", func(context.Context, string) error { return nil })
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "定时摘要通知验收"})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{{ID: "work", Key: "work", Name: "事项",
			FieldBindings: []store.ProjectFieldBinding{{FieldID: "sealed"}},
			VisibilityRules: []store.WorkItemVisibilityRule{{ID: "participation", Name: "参与者可见", Match: "all", Participants: true,
				Conditions: []store.WorkItemVisibilityCondition{{FieldID: "sealed", Operator: "equals", Value: json.RawMessage("true")}}}},
		}},
		Fields: []store.ProjectField{{ID: "sealed", Key: "sealed", Name: "保密", Kind: "boolean"}},
	})
	must(t, err)
	for _, sealed := range []string{"false", "true"} {
		_, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "work", Title: "事项",
			Values: map[string]json.RawMessage{"sealed": json.RawMessage(sealed)}}, "")
		must(t, err)
	}

	const privateName = "不公开的图表名"
	newChart := func(visibility, name string) store.MetricChartRef {
		t.Helper()
		view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{Name: name, TypeID: "work", Visibility: visibility, Mode: "metrics"})
		must(t, err)
		chart, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, store.MetricChartInput{
			Name: name, Display: store.MetricChartDisplay{Type: "indicator"},
			Query: store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		})
		must(t, err)
		return store.MetricChartRef{Kind: "project_view", ChartID: chart.ID, ProjectID: project.ID, ViewID: view.ID}
	}
	refs := []store.MetricChartRef{newChart("shared", "事项统计"), newChart("private", privateName)}
	installation := installStatusAutomationApp(t, repo, admin, project)
	const endpoint = "https://bot.example/hooks/digest"
	channel, err := channels.CreateSpaceNotificationChannel(ctx, openPlatformSubject(admin), admin.RequestID, project.SpaceID, notificationfixture.CreateNotificationChannelInput{
		Name: "例会群", Kind: "feishu_bot", EndpointURL: endpoint,
	})
	must(t, err)
	nextDate := time.Now().UTC().AddDate(0, 0, 1).Format(time.DateOnly)
	const membersRule, channelRule = "members-digest", "channel-digest"
	input := store.AutomationRuleInput{
		Name: "例会统计", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "automation.recurring_scheduled", Schedule: &store.AutomationSchedule{
			Frequency: "day", Every: 1, StartDate: nextDate, LocalTime: "09:00", TimeZone: "Asia/Shanghai",
		}},
		Action: store.AutomationAction{Kind: "send_metric_digest", Charts: refs, MemberIDs: []string{admin.MemberID, reader.MemberID}},
	}
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, membersRule, input)
	must(t, err)
	input.Action.MemberIDs, input.Action.ChannelID = nil, channel.Channel.ID
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, channelRule, input)
	must(t, err)
	preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, membersRule, automationkit.AutomationPreviewInput{})
	must(t, err)
	if preview.ScheduledFor == nil || preview.Status != "would_apply" {
		t.Fatalf("unexpected digest preview: %+v", preview)
	}
	runBoth := func(now time.Time) {
		t.Helper()
		for range 2 {
			advanced, err := store.AutomationServiceForTest(repo).RunNextMetricDigestAutomation(ctx, now)
			must(t, err)
			if !advanced {
				t.Fatal("scheduler did not create both due digests")
			}
		}
		advanced, err := store.AutomationServiceForTest(repo).RunNextMetricDigestAutomation(ctx, now)
		must(t, err)
		if advanced {
			t.Fatal("scheduler enqueued a duplicate occurrence")
		}
	}
	runBoth(*preview.ScheduledFor)

	inbox := func(actor store.Principal) notificationfixture.MemberNotification {
		t.Helper()
		page, err := channels.MemberNotifications(ctx, openPlatformSubject(actor), notificationfixture.MemberNotificationQuery{
			ProjectID: project.ID, Kind: "metric_digest", UnreadOnly: true,
		})
		must(t, err)
		if len(page.Items) != 1 || page.UnreadCount != 1 {
			t.Fatalf("expected one digest receipt: %+v", page)
		}
		item := page.Items[0]
		if item.ProjectID != project.ID || item.RecordID != "" || item.Actionable || item.MergeCount != 1 ||
			item.TriggerActor != nil || item.SourceRule != nil ||
			item.Content == nil || item.Content.Title != "例会统计" || item.Content.MetricDigest != nil ||
			item.Content.DigestURL != "/open/v1/me/notifications/"+item.ID+"/metric-digest" {
			t.Fatalf("inbox does not expose only the saved title and detail link: %+v", item)
		}
		return item
	}
	adminNotice, readerNotice := inbox(admin), inbox(reader)
	_, err = channels.MemberMetricDigest(ctx, openPlatformSubject(reader), adminNotice.ID)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	adminContent, err := channels.MemberMetricDigest(ctx, openPlatformSubject(admin), adminNotice.ID)
	must(t, err)
	readerContent, err := channels.MemberMetricDigest(ctx, openPlatformSubject(reader), readerNotice.ID)
	must(t, err)
	assertMetricDigestNotification(t, adminContent, privateName, 2, true)
	assertMetricDigestNotification(t, readerContent, privateName, 1, false)
	marked, err := channels.MarkMemberNotificationRead(ctx, openPlatformSubject(reader), readerNotice.ID)
	must(t, err)
	if marked.ReadAt == nil || marked.Content == nil || marked.Content.MetricDigest != nil {
		t.Fatalf("mark-read did not use the summary permission path: %+v", marked)
	}
	count, err := channels.CountUnreadMemberNotifications(ctx, openPlatformSubject(reader), project.ID, "metric_digest")
	must(t, err)
	if count != 0 {
		t.Fatalf("count still reports read digest: %d", count)
	}

	advanced, err := channels.RunNextNotificationChannelDelivery(ctx, deliveryChannelTestSender(
		func(_ context.Context, kind, target string, _ []byte, _ string, content notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
			if kind != "feishu_bot" || target != endpoint {
				t.Fatalf("wrong channel transport: %s %s", kind, target)
			}
			body, err := json.Marshal(content)
			must(t, err)
			var delivered store.NotificationContent
			must(t, json.Unmarshal(body, &delivered))
			assertMetricDigestNotification(t, delivered, privateName, 1, false)
			return openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusOK}
		}))
	must(t, err)
	if !advanced {
		t.Fatal("worker did not deliver the due metric digest")
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, reader.MemberID))
	_, err = channels.MemberMetricDigest(ctx, openPlatformSubject(reader), readerNotice.ID)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	_, err = channels.MarkMemberNotificationRead(ctx, openPlatformSubject(reader), readerNotice.ID)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	runBoth(preview.ScheduledFor.AddDate(0, 0, 1))
	count, err = channels.MarkAllMemberNotificationsRead(ctx, openPlatformSubject(admin), project.ID)
	must(t, err)
	if count != 2 {
		t.Fatalf("project mark-all should settle two separate digest receipts, marked %d", count)
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, project.ID))
	advanced, err = channels.RunNextNotificationChannelDelivery(ctx, deliveryChannelTestSender(
		func(context.Context, string, string, []byte, string, notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
			t.Fatal("revoked channel authority reached the network sender")
			return openplatformfixture.WebhookDeliveryResult{}
		}))
	must(t, err)
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, channelRule, automationkit.RecordPageQuery{})
	must(t, err)
	if !advanced || len(runs.Items) != 2 || runs.Items[0].ChannelDelivery == nil ||
		runs.Items[0].ChannelDelivery.Status != "canceled" || runs.Items[0].ChannelDelivery.FailureReason != "authorization_revoked" ||
		runs.Items[1].ChannelDelivery == nil || runs.Items[1].ChannelDelivery.Status != "delivered" {
		t.Fatalf("delivery receipts did not preserve settled and canceled occurrences: %+v", runs.Items)
	}
}

func assertMetricDigestNotification(t *testing.T, content store.NotificationContent, privateName string, publicCount int, seesPrivate bool) {
	t.Helper()
	digest := content.MetricDigest
	if content.Title != "例会统计" || content.Link != nil || digest == nil || digest.ScheduledFor.IsZero() || len(digest.Charts) != 2 {
		t.Fatalf("invalid digest content: %+v, digest=%+v", content, digest)
	}
	public, private := digest.Charts[0], digest.Charts[1]
	if !public.Available || public.Chart == nil || public.Name != "事项统计" || public.URL == "" ||
		len(public.Rows) != 1 || len(public.Rows[0]) != 2 || public.Rows[0][0] == nil || *public.Rows[0][0] != strconv.Itoa(publicCount) {
		t.Fatalf("summary count does not use current audience: %+v", public)
	}
	if seesPrivate {
		if !private.Available || private.Chart == nil || private.Name != privateName || private.URL == "" {
			t.Fatalf("owner did not see authorized chart: %+v", private)
		}
	} else if private.Available || private.Chart != nil || private.Name != "图表不可用" || private.URL != "" || len(private.Rows) != 0 {
		t.Fatalf("unavailable chart leaked inaccessible metadata: %+v", private)
	}
}
