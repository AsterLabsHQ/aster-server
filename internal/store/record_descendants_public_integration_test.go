package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestDescendantsMetricSnapshotProofsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "后代汇总快照"})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, descendantsRollupDefinition())
	must(t, err)
	create := func(kind, title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return item
	}
	link := func(relation string, parent, child store.Record) {
		t.Helper()
		storeReplacementTestLink(t, repo, admin, project.ID, relation, parent.ID, child.ID)
	}
	selected := create("portfolio", "通过公式筛选")
	publicGate := create("gate", "公开中间项")
	link("through-gate", selected, publicGate)
	link("through-work", publicGate, create("work", "公开孙项"))
	hiddenGate := create("private-gate", "隐藏中间项")
	link("private-branch", selected, hiddenGate)
	hiddenPathLeaf := create("work", "隐藏路径中的公开孙项")
	link("private-leaves", hiddenGate, hiddenPathLeaf)
	excluded := create("portfolio", "未通过公式筛选")
	excludedContributor := create("gate", "未入图表的公式证据")
	link("through-gate", excluded, excludedContributor)

	// A private saved view can use reader-specific criteria. The snapshot must
	// recompute them over the project-public graph, regardless of its author.
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "按后代数量筛选", TypeID: "portfolio", Visibility: "private", Mode: "metrics",
		Filter: &store.RecordQueryFilter{FieldID: "desc-count", Operator: "eq", Value: json.RawMessage(`2`)},
	})
	must(t, err)
	chart, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, store.MetricChartInput{
		Name: "公开后代统计", UpdateMode: "snapshot", Display: store.MetricChartDisplay{Type: "table"},
		Query: store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
	})
	must(t, err)
	ref := store.MetricChartRef{Kind: "project_view", ProjectID: project.ID, ViewID: view.ID, ChartID: chart.ID}
	refresh := func() store.MetricChartSnapshot {
		t.Helper()
		item, err := viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(admin), store.MetricChartSnapshotRefreshInput{Chart: ref, ChartRevision: chart.Revision})
		must(t, err)
		if !item.Available || item.Result == nil || len(item.Result.Buckets) != 1 || item.Result.Buckets[0].RowCount != 1 {
			t.Fatalf("public snapshot selected the wrong roots: %+v", item)
		}
		return item
	}
	assertAvailable := func(id string, expected bool) {
		t.Helper()
		item, err := metricChartSnapshot(repo, ctx, admin, id)
		must(t, err)
		if item.Available != expected || (item.Result != nil) != expected {
			t.Fatalf("availability = %t, result = %+v, want %t", item.Available, item.Result, expected)
		}
	}
	remove := func(item store.Record) {
		t.Helper()
		must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, item.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, item.ID)))
	}
	initial := refresh()
	remove(hiddenPathLeaf)
	assertAvailable(initial.ID, true)
	remove(excludedContributor)
	assertAvailable(initial.ID, false)
	second := refresh()
	remove(publicGate)
	assertAvailable(second.ID, false)
}

func TestNotificationChannelPublicDescendantsFormulasOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, channels := store.NewTestNotificationChannelStore(t, db, bytes.Repeat([]byte{3}, 32), "https://workspace.example.test/projects/{projectId}/items/{workItemId}", func(context.Context, string) error { return nil })
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "公共后代汇总通知")
	must(t, err)
	channel, err := channels.CreateSpaceNotificationChannel(ctx, openPlatformSubject(admin), admin.RequestID, space.ID, notificationfixture.CreateNotificationChannelInput{
		Name: "后代统计", Kind: "webhook", EndpointURL: "https://receiver.example.test/hook",
	})
	must(t, err)
	definition := descendantsRollupDefinition()
	for _, field := range []store.ProjectField{
		{ID: "desc-sum", Key: "desc-sum", Name: "公开后代金额", Kind: "formula",
			Formula: &store.FormulaDefinition{ResultKind: "number", Expression: store.FormulaExpression{Op: "rollup", RollupID: "visible-amount"}}},
		{ID: "legacy-formula", Key: "legacy-formula", Name: "已有公式", Kind: "formula",
			Formula: &store.FormulaDefinition{ResultKind: "number", Expression: store.FormulaExpression{Op: "literal", Kind: "number", Value: json.RawMessage(`864`)}}},
	} {
		definition.Fields = append(definition.Fields, field)
		definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: field.ID})
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "公共后代汇总通知", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	installation := installStatusAutomationApp(t, repo, admin, project)
	template := &store.NotificationTemplate{
		Title:      "{{workItem.title}}",
		Paragraphs: []string{"后代 {{field.desc-count}}"},
		Fields: []store.NotificationTemplateField{
			{Label: "金额", FieldID: "desc-sum"}, {Label: "已有公式", FieldID: "legacy-formula"},
		},
	}
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "notify-descendants", store.AutomationRuleInput{
		Name: "外发后代汇总", Enabled: true, InstallationID: installation.Installation.ID,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "portfolio"},
		Action:  store.AutomationAction{Kind: "send_channel_message", ChannelID: channel.Channel.ID, NotificationTemplate: template},
	})
	must(t, err)
	create := func(kind, title, amount string) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: kind, Title: title}
		if amount != "" {
			input.Values = map[string]json.RawMessage{"amount": json.RawMessage(amount)}
		}
		item, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return item
	}
	link := func(relation string, parent, child store.Record) {
		t.Helper()
		storeReplacementTestLink(t, repo, admin, project.ID, relation, parent.ID, child.ID)
	}
	queue := func(title string) {
		t.Helper()
		root := create("portfolio", title, "")
		gate := create("gate", "公开中间项", "2")
		link("through-gate", root, gate)
		link("through-work", gate, create("work", "公开孙项", "3"))
		hidden := create("private-gate", "隐藏中间项", "100")
		link("private-branch", root, hidden)
		link("private-leaves", hidden, create("work", "隐藏路径中的公开孙项", "1000"))
		drainAutomation(t, ctx, repo)
	}
	checkDelivery := func(title, sum string) {
		t.Helper()
		var deliveries []notificationfixture.NotificationContent
		processed, err := channels.RunNextNotificationChannelDelivery(ctx, channelContentSender(func(item notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
			deliveries = append(deliveries, item)
			return openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusNoContent}
		}))
		must(t, err)
		want := []notificationfixture.NotificationContentField{{Label: "金额", Value: sum}, {Label: "已有公式", Value: "***"}}
		if !processed || len(deliveries) != 1 || deliveries[0].Title != title ||
			!slices.Equal(deliveries[0].Paragraphs, []string{"后代 2"}) || !slices.Equal(deliveries[0].Fields, want) {
			t.Fatalf("channel delivered the wrong public formula results: %+v", deliveries)
		}
	}
	queue("公开金额")
	checkDelivery("公开金额", "5")
	queue("撤权后金额")
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=ARRAY['finance']
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'work','amount')`, admin.TenantID, project.ID)
	must(t, err)
	checkDelivery("撤权后金额", "***")
}
