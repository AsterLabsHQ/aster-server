package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func metricDigestTestChannels(t *testing.T, db *sql.DB, keyByte byte, url string, pipeline workitemtx.RecordPipeline) *notificationfixture.Service {
	t.Helper()
	cfg, err := notificationfixture.NewChannelConfig(bytes.Repeat([]byte{keyByte}, 32), url)
	must(t, err)
	cfg = cfg.WithEndpointValidator(func(context.Context, string) error { return nil })
	return projectproviders.NewNotificationService(platformdb.NewTxManager(db), cfg, planning.LoadRegionalHolidayLookupTx, pipeline)
}

func metricDigestProjectInOwnSpace(ctx context.Context, definitions *definition.Service, actor definitionbiz.Actor, input configmodel.CreateProjectInput) (definitionmodel.Project, error) {
	space, err := definitions.CreateSpace(ctx, actor, input.Name)
	if err != nil {
		return definitionmodel.Project{}, err
	}
	input.SpaceID = space.ID
	return definitions.CreateProject(ctx, actor, input)
}

func installMetricDigestExecutor(t *testing.T, service *openplatformfixture.Service, admin testworld.Actor, project definitionmodel.Project) openplatformfixture.ApplicationInstallationCredential {
	t.Helper()
	ctx := t.Context()
	subject := identityTestSubject(t, admin)
	scopes := automationmodel.ExecutorScopes()
	app, err := service.CreateApplication(ctx, subject, admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "定时度量执行身份", Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := service.InstallApplication(ctx, subject, admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = service.PutApplicationProjectGrant(ctx, subject, admin.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	return credential
}

func metricDigestAutomationActor(t *testing.T, actor testworld.Actor) automationmodel.Actor {
	t.Helper()
	return automationmodel.Actor{TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID}
}

func metricDigestSubject(t *testing.T, actor testworld.Actor) authz.Subject {
	t.Helper()
	return identityTestSubject(t, actor)
}

func TestMetricDigestInboxAndChannelUseCurrentAudienceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	must(t, schema.SeedDemo(ctx, db))
	definitions := newDefinitionTestService(db, newIdentityTestService(db))
	workItems := newWorkItemTestService(db)
	views := newViewsTestService(db)
	automations := datafixture.NewAutomationService(db)
	openPlatform := openplatformfixture.New(db)
	channels := metricDigestTestChannels(t, db, 7, "https://ones.example/#/projects/{projectId}/work/{workItemId}", workItems.Pipeline())
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	adminDef := definitionActorForAPITest(t, admin)
	adminWork := workItemActorForAPITest(t, admin)
	adminViews := viewsActorForAPITest(t, admin)
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	project, err := metricDigestProjectInOwnSpace(ctx, definitions, adminDef, configmodel.CreateProjectInput{Name: "定时摘要通知验收"})
	must(t, err)
	_, err = definitions.SetProjectMember(ctx, adminDef, project.ID, reader.MemberID, "viewer")
	must(t, err)
	_, err = publishAPITestDefinition(ctx, definitions, adminDef, project.ID, configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "work", Key: "work", Name: "事项",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "sealed"}},
			VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "participation", Name: "参与者可见", Match: "all", Participants: true,
				Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "sealed", Operator: "equals", Value: json.RawMessage("true")}}}},
		}},
		Fields: []configmodel.ProjectField{{ID: "sealed", Key: "sealed", Name: "保密", Kind: "boolean"}},
	})
	must(t, err)
	for _, sealed := range []string{"false", "true"} {
		_, err := workItems.CreateWorkItem(ctx, adminWork, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "work", Title: "事项",
			Values: map[string]json.RawMessage{"sealed": json.RawMessage(sealed)}}, "")
		must(t, err)
	}

	const privateName = "不公开的图表名"
	newChart := func(visibility, name string) viewsmodel.MetricChartRef {
		t.Helper()
		view, err := views.CreateView(ctx, adminViews, project.ID, viewsmodel.ViewInput{Name: name, TypeID: "work", Visibility: visibility, Mode: "metrics"})
		must(t, err)
		chart, err := views.CreateProjectViewMetricChart(ctx, adminViews, project.ID, view.ID, viewsmodel.MetricChartInput{
			Name: name, Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
			Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		})
		must(t, err)
		return viewsmodel.MetricChartRef{Kind: "project_view", ChartID: chart.ID, ProjectID: project.ID, ViewID: view.ID}
	}
	refs := []viewsmodel.MetricChartRef{newChart("shared", "事项统计"), newChart("private", privateName)}
	installation := installMetricDigestExecutor(t, openPlatform, admin, project)
	const endpoint = "https://bot.example/hooks/digest"
	channel, err := channels.CreateSpaceNotificationChannel(ctx, metricDigestSubject(t, admin), admin.RequestID, project.SpaceID, notificationfixture.CreateNotificationChannelInput{
		Name: "例会群", Kind: "feishu_bot", EndpointURL: endpoint,
	})
	must(t, err)
	nextDate := time.Now().UTC().AddDate(0, 0, 1).Format(time.DateOnly)
	const membersRule, channelRule = "members-digest", "channel-digest"
	input := automationmodel.AutomationRuleInput{
		Name: "例会统计", InstallationID: installation.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "automation.recurring_scheduled", Schedule: &automationmodel.AutomationSchedule{
			Frequency: "day", Every: 1, StartDate: nextDate, LocalTime: "09:00", TimeZone: "Asia/Shanghai",
		}},
		Actions: []automationmodel.AutomationAction{{Kind: "send_metric_digest", Charts: refs, MemberIDs: []string{admin.MemberID, reader.MemberID}}},
	}
	_, err = automations.PutAutomationRule(ctx, metricDigestAutomationActor(t, admin), project.ID, membersRule, input)
	must(t, err)
	input.Actions[0].MemberIDs, input.Actions[0].ChannelID = nil, channel.Channel.ID
	_, err = automations.PutAutomationRule(ctx, metricDigestAutomationActor(t, admin), project.ID, channelRule, input)
	must(t, err)
	preview, err := automations.PreviewAutomationRule(ctx, metricDigestAutomationActor(t, admin), project.ID, membersRule, automationmodel.AutomationPreviewInput{})
	must(t, err)
	if preview.ScheduledFor == nil || preview.Status != "would_apply" {
		t.Fatalf("unexpected digest preview: %+v", preview)
	}
	runBoth := func(now time.Time) {
		t.Helper()
		for range 2 {
			advanced, err := automations.RunNextMetricDigestAutomation(ctx, now)
			must(t, err)
			if !advanced {
				t.Fatal("scheduler did not create both due digests")
			}
		}
		advanced, err := automations.RunNextMetricDigestAutomation(ctx, now)
		must(t, err)
		if advanced {
			t.Fatal("scheduler enqueued a duplicate occurrence")
		}
	}
	runBoth(*preview.ScheduledFor)

	inbox := func(actor testworld.Actor) notificationfixture.MemberNotification {
		t.Helper()
		page, err := channels.MemberNotifications(ctx, metricDigestSubject(t, actor), notificationfixture.MemberNotificationQuery{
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
	_, err = channels.MemberMetricDigest(ctx, metricDigestSubject(t, reader), adminNotice.ID)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "member_notification_not_found")
	adminContent, err := channels.MemberMetricDigest(ctx, metricDigestSubject(t, admin), adminNotice.ID)
	must(t, err)
	readerContent, err := channels.MemberMetricDigest(ctx, metricDigestSubject(t, reader), readerNotice.ID)
	must(t, err)
	assertMetricDigestNotification(t, adminContent, privateName, 2, true)
	assertMetricDigestNotification(t, readerContent, privateName, 1, false)
	marked, err := channels.MarkMemberNotificationRead(ctx, metricDigestSubject(t, reader), readerNotice.ID, readerNotice.MergeCount)
	must(t, err)
	if marked.ReadAt == nil || marked.Content == nil || marked.Content.MetricDigest != nil {
		t.Fatalf("mark-read did not use the summary permission path: %+v", marked)
	}
	count, err := channels.CountUnreadMemberNotifications(ctx, metricDigestSubject(t, reader), project.ID, "metric_digest")
	must(t, err)
	if count != 0 {
		t.Fatalf("count still reports read digest: %d", count)
	}

	advanced, err := channels.RunNextNotificationChannelDelivery(ctx, notificationfixture.SenderFunc(
		func(_ context.Context, kind, target string, _ []byte, _ string, content notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
			if kind != "feishu_bot" || target != endpoint {
				t.Fatalf("wrong channel transport: %s %s", kind, target)
			}
			body, err := json.Marshal(content)
			must(t, err)
			var delivered notificationfixture.NotificationContent
			must(t, json.Unmarshal(body, &delivered))
			assertMetricDigestNotification(t, delivered, privateName, 1, false)
			return openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusOK}
		}))
	must(t, err)
	if !advanced {
		t.Fatal("worker did not deliver the due metric digest")
	}
	must(t, definitions.RemoveProjectMember(ctx, adminDef, project.ID, reader.MemberID))
	_, err = channels.MemberMetricDigest(ctx, metricDigestSubject(t, reader), readerNotice.ID)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "member_notification_not_found")
	_, err = channels.MarkMemberNotificationRead(ctx, metricDigestSubject(t, reader), readerNotice.ID, readerNotice.MergeCount)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "member_notification_not_found")
	runBoth(preview.ScheduledFor.AddDate(0, 0, 1))
	snapshotPage, err := channels.MemberNotifications(ctx, metricDigestSubject(t, admin), notificationfixture.MemberNotificationQuery{ProjectID: project.ID, UnreadOnly: true})
	must(t, err)
	count, err = channels.MarkMemberNotificationsRead(ctx, metricDigestSubject(t, admin), project.ID, notificationReadSnapshots(snapshotPage.Items...))
	must(t, err)
	if count != 2 {
		t.Fatalf("project mark-all should settle two separate digest receipts, marked %d", count)
	}
	must(t, openPlatform.RemoveApplicationProjectGrant(ctx, metricDigestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID))
	advanced, err = channels.RunNextNotificationChannelDelivery(ctx, notificationfixture.SenderFunc(
		func(context.Context, string, string, []byte, string, notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
			t.Fatal("revoked channel authority reached the network sender")
			return openplatformfixture.WebhookDeliveryResult{}
		}))
	must(t, err)
	runs, err := automations.ListAutomationRuns(ctx, metricDigestAutomationActor(t, admin), project.ID, channelRule, automationmodel.RecordPageQuery{})
	must(t, err)
	if !advanced || len(runs.Items) != 2 || runs.Items[0].ChannelDelivery == nil ||
		runs.Items[0].ChannelDelivery.Status != "canceled" || runs.Items[0].ChannelDelivery.FailureReason != "authorization_revoked" ||
		runs.Items[1].ChannelDelivery == nil || runs.Items[1].ChannelDelivery.Status != "delivered" {
		t.Fatalf("delivery receipts did not preserve settled and canceled occurrences: %+v", runs.Items)
	}
}

func assertMetricDigestNotification(t *testing.T, content notificationfixture.NotificationContent, privateName string, publicCount int, seesPrivate bool) {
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

func TestMetricDigestChannelChecksEveryPanoramaAndSpaceBoardSourceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	must(t, schema.SeedDemo(ctx, db))
	definitions := newDefinitionTestService(db, newIdentityTestService(db))
	workItems := newWorkItemTestService(db)
	views := newViewsTestService(db)
	automations := datafixture.NewAutomationService(db)
	openPlatform := openplatformfixture.New(db)
	channels := metricDigestTestChannels(t, db, 8, "https://ones.example/#/projects/{projectId}/records/{workItemId}", workItems.Pipeline())
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	adminDef := definitionActorForAPITest(t, admin)
	adminWork := workItemActorForAPITest(t, admin)
	adminViews := viewsActorForAPITest(t, admin)
	publisher := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	home, err := metricDigestProjectInOwnSpace(ctx, definitions, adminDef, configmodel.CreateProjectInput{Name: "多来源摘要空间"})
	must(t, err)
	source, err := definitions.CreateProject(ctx, adminDef, configmodel.CreateProjectInput{SpaceID: home.SpaceID, Name: "度量来源"})
	must(t, err)
	_, err = definitions.SetSpaceMember(ctx, adminDef, home.SpaceID, publisher.MemberID, "member")
	must(t, err)
	_, err = definitions.SetProjectMember(ctx, adminDef, home.ID, publisher.MemberID, "admin")
	must(t, err)
	for _, project := range []definitionmodel.Project{home, source} {
		_, err = publishAPITestDefinition(ctx, definitions, adminDef, project.ID, configmodel.ProjectDefinition{Types: []configmodel.ProjectWorkItemType{{ID: "bug", Key: "bug", Name: "Bugs"}}})
		must(t, err)
		_, err = workItems.CreateWorkItem(ctx, adminWork, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "公开事项"}, "")
		must(t, err)
	}
	credential := installMetricDigestExecutor(t, openPlatform, admin, home)
	_, err = openPlatform.PutApplicationProjectGrant(ctx, metricDigestSubject(t, admin), admin.RequestID, credential.Installation.ID, source.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	input := viewsmodel.MetricChartInput{Name: "事项数量", Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
		Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}}
	panorama, err := views.CreatePanoramaView(ctx, adminViews, viewsmodel.PanoramaViewInput{Name: "全景日报", SpaceID: home.SpaceID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: home.ID, TypeID: "bug"}, {ProjectID: source.ID, TypeID: "bug"}},
	})
	must(t, err)
	snapshotInput := input
	snapshotInput.UpdateMode = "snapshot"
	panoramaChart, err := views.CreatePanoramaMetricChart(ctx, adminViews, panorama.ID, snapshotInput)
	must(t, err)
	panoramaRef := viewsmodel.MetricChartRef{Kind: "panorama_view", ViewID: panorama.ID, ChartID: panoramaChart.ID}
	capture, err := views.RefreshMetricChartSnapshot(ctx, adminViews, viewsmodel.MetricChartSnapshotRefreshInput{Chart: panoramaRef, ChartRevision: panoramaChart.Revision})
	must(t, err)

	spaceBoard, err := views.CreateMetricBoard(ctx, adminViews, viewsmodel.MetricBoardScope{SpaceID: home.SpaceID}, viewsmodel.MetricBoardInput{Name: "空间日报"})
	must(t, err)
	spaceChart, err := views.CreateMetricBoardChart(ctx, adminViews, spaceBoard.ID, viewsmodel.MetricBoardChartInput{
		MetricChartInput: input, Source: viewsmodel.MetricBoardChartSource{Kind: "project", ProjectID: source.ID},
	})
	must(t, err)
	view, err := views.CreateView(ctx, adminViews, home.ID, viewsmodel.ViewInput{Name: "本项目日报", Mode: "metrics", TypeID: "bug", Visibility: "shared"})
	must(t, err)
	projectChart, err := views.CreateProjectViewMetricChart(ctx, adminViews, home.ID, view.ID, input)
	must(t, err)
	channel, err := channels.CreateSpaceNotificationChannel(ctx, metricDigestSubject(t, admin), admin.RequestID, home.SpaceID, notificationfixture.CreateNotificationChannelInput{
		Name: "日报频道", Kind: "feishu_bot", EndpointURL: "https://bot.example/hooks/digest",
	})
	must(t, err)
	_, err = workItems.CreateWorkItem(ctx, adminWork, source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "快照之后新增"}, "")
	must(t, err)
	const ruleID = "multi-source-metric-digest"
	ruleInput := automationmodel.AutomationRuleInput{
		Name: "多来源日报", InstallationID: credential.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "automation.recurring_scheduled", Schedule: &automationmodel.AutomationSchedule{
			Frequency: "day", Every: 1, StartDate: time.Now().UTC().AddDate(0, 0, 1).Format(time.DateOnly), LocalTime: "09:00", TimeZone: "UTC",
		}},
		Actions: []automationmodel.AutomationAction{{Kind: "send_metric_digest", ChannelID: channel.Channel.ID, Charts: []viewsmodel.MetricChartRef{
			panoramaRef,
			{Kind: "metric_board", BoardID: spaceBoard.ID, ChartID: spaceChart.ID},
			{Kind: "project_view", ProjectID: home.ID, ViewID: view.ID, ChartID: projectChart.ID},
		}}},
	}
	_, err = automations.PutAutomationRule(ctx, metricDigestAutomationActor(t, publisher), home.ID, ruleID, ruleInput)
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_unavailable")
	_, err = definitions.SetProjectMember(ctx, adminDef, source.ID, publisher.MemberID, "viewer")
	must(t, err)
	rule, err := automations.PutAutomationRule(ctx, metricDigestAutomationActor(t, publisher), home.ID, ruleID, ruleInput)
	must(t, err)
	preview, err := automations.PreviewAutomationRule(ctx, metricDigestAutomationActor(t, admin), home.ID, rule.ID, automationmodel.AutomationPreviewInput{})
	must(t, err)
	if preview.ScheduledFor == nil {
		t.Fatalf("preview did not schedule digest: %+v", preview)
	}

	deliver := func(when time.Time, crossProjectAllowed bool) {
		t.Helper()
		advanced, err := automations.RunNextMetricDigestAutomation(ctx, when)
		must(t, err)
		if !advanced {
			t.Fatal("expected a due digest")
		}
		advanced, err = channels.RunNextNotificationChannelDelivery(ctx, notificationfixture.SenderFunc(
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
	must(t, definitions.RemoveProjectMember(ctx, adminDef, source.ID, publisher.MemberID))
	deliver(preview.ScheduledFor.AddDate(0, 0, 1), false)
	_, err = definitions.SetProjectMember(ctx, adminDef, source.ID, publisher.MemberID, "viewer")
	must(t, err)
	must(t, openPlatform.RemoveApplicationProjectGrant(ctx, metricDigestSubject(t, admin), admin.RequestID, credential.Installation.ID, source.ID))
	deliver(preview.ScheduledFor.AddDate(0, 0, 2), false)
}
