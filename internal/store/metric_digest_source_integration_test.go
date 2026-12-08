package store_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestMetricDigestChannelChecksEveryPanoramaAndSpaceBoardSourceOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo, channels := store.NewTestNotificationChannelStore(t, openProjectModelTestDB(t, ctx), bytes.Repeat([]byte{8}, 32), "https://ones.example/#/projects/{projectId}/records/{workItemId}", func(context.Context, string) error { return nil })
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	publisher := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	home, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "多来源摘要空间"})
	must(t, err)
	source, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{SpaceID: home.SpaceID, Name: "度量来源"})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), home.SpaceID, publisher.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), home.ID, publisher.MemberID, "admin")
	must(t, err)
	for _, project := range []store.Project{home, source} {
		_, err = publishProjectDefinition(ctx, repo, admin, project.ID, sampleProjectDefinition())
		must(t, err)
		_, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "公开事项"}, "")
		must(t, err)
	}
	credential := installStatusAutomationApp(t, repo, admin, home)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, source.ID, "viewer")
	must(t, err)
	input := store.MetricChartInput{Name: "事项数量", Display: store.MetricChartDisplay{Type: "indicator"},
		Query: store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}}
	panorama, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{Name: "全景日报", SpaceID: home.SpaceID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: home.ID, TypeID: "bug"}, {ProjectID: source.ID, TypeID: "bug"}},
	})
	must(t, err)
	snapshotInput := input
	snapshotInput.UpdateMode = "snapshot"
	panoramaChart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), panorama.ID, snapshotInput)
	must(t, err)
	panoramaRef := store.MetricChartRef{Kind: "panorama_view", ViewID: panorama.ID, ChartID: panoramaChart.ID}
	capture, err := viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(admin), store.MetricChartSnapshotRefreshInput{Chart: panoramaRef, ChartRevision: panoramaChart.Revision})
	must(t, err)

	spaceBoard, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{SpaceID: home.SpaceID}, store.MetricBoardInput{Name: "空间日报"})
	must(t, err)
	spaceChart, err := viewsServiceForTest(repo).CreateMetricBoardChart(ctx, viewsActorForTest(admin), spaceBoard.ID, store.MetricBoardChartInput{
		MetricChartInput: input, Source: store.MetricBoardChartSource{Kind: "project", ProjectID: source.ID},
	})
	must(t, err)
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), home.ID, store.ViewInput{Name: "本项目日报", Mode: "metrics", TypeID: "bug", Visibility: "shared"})
	must(t, err)
	projectChart, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), home.ID, view.ID, input)
	must(t, err)
	channel, err := channels.CreateSpaceNotificationChannel(ctx, openPlatformSubject(admin), admin.RequestID, home.SpaceID, notificationfixture.CreateNotificationChannelInput{
		Name: "日报频道", Kind: "feishu_bot", EndpointURL: "https://bot.example/hooks/digest",
	})
	must(t, err)
	_, err = createRecordForTest(repo, ctx, admin, source.ID, store.CreateRecordInput{TypeID: "bug", Title: "快照之后新增"}, "")
	must(t, err)
	const ruleID = "multi-source-metric-digest"
	ruleInput := store.AutomationRuleInput{
		Name: "多来源日报", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "automation.recurring_scheduled", Schedule: &store.AutomationSchedule{
			Frequency: "day", Every: 1, StartDate: time.Now().UTC().AddDate(0, 0, 1).Format(time.DateOnly), LocalTime: "09:00", TimeZone: "UTC",
		}},
		Action: store.AutomationAction{Kind: "send_metric_digest", ChannelID: channel.Channel.ID, Charts: []store.MetricChartRef{
			panoramaRef,
			{Kind: "metric_board", BoardID: spaceBoard.ID, ChartID: spaceChart.ID},
			{Kind: "project_view", ProjectID: home.ID, ViewID: view.ID, ChartID: projectChart.ID},
		}},
	}
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(publisher), home.ID, ruleID, ruleInput)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), source.ID, publisher.MemberID, "viewer")
	must(t, err)
	rule, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(publisher), home.ID, ruleID, ruleInput)
	must(t, err)
	preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), home.ID, rule.ID, automationkit.AutomationPreviewInput{})
	must(t, err)
	if preview.ScheduledFor == nil {
		t.Fatalf("preview did not schedule digest: %+v", preview)
	}

	deliver := func(when time.Time, crossProjectAllowed bool) {
		t.Helper()
		advanced, err := store.AutomationServiceForTest(repo).RunNextMetricDigestAutomation(ctx, when)
		must(t, err)
		if !advanced {
			t.Fatal("expected a due digest")
		}
		advanced, err = channels.RunNextNotificationChannelDelivery(ctx, deliveryChannelTestSender(
			func(_ context.Context, _, _ string, _ []byte, _ string, content notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
				if content.MetricDigest == nil || len(content.MetricDigest.Charts) != 3 {
					t.Fatalf("incomplete digest: %+v", content)
				}
				for i, section := range content.MetricDigest.Charts {
					if i < 2 && !crossProjectAllowed {
						if section.Available || section.Chart != nil || section.URL != "" || section.Snapshot != nil || len(section.Rows) != 0 {
							t.Fatalf("revoked cross-project section exposed data: %+v", section)
						}
						continue
					}
					want := "2"
					if i == 2 {
						want = "1"
					}
					if !section.Available || len(section.Rows) != 1 || len(section.Rows[0]) != 2 ||
						section.Rows[0][0] == nil || *section.Rows[0][0] != want {
						t.Fatalf("unexpected aggregate for chart %d: %+v", i, section)
					}
					if i == 0 && (section.Snapshot == nil || section.Snapshot.ID != capture.ID) {
						t.Fatalf("panorama digest ignored its configured snapshot: %+v", section)
					}
				}
				return openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusOK}
			}))
		must(t, err)
		if !advanced {
			t.Fatal("expected the due channel delivery")
		}
	}

	deliver(*preview.ScheduledFor, true)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), source.ID, publisher.MemberID))
	deliver(preview.ScheduledFor.AddDate(0, 0, 1), false)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), source.ID, publisher.MemberID, "viewer")
	must(t, err)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, source.ID))
	deliver(preview.ScheduledFor.AddDate(0, 0, 2), false)
}
