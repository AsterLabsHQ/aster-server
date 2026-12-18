package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestDescendantsMetricSnapshotProofsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	must(t, schema.SeedDemo(ctx, db))
	definitions := newDefinitionTestService(db, newIdentityTestService(db))
	workItems := newWorkItemTestService(db)
	views := newViewsTestService(db)
	metricQueries := metricsfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	adminDef := definitionActorForAPITest(t, admin)
	adminWork := workItemActorForAPITest(t, admin)
	adminViews := viewsActorForAPITest(t, admin)
	caller := metricsfixture.MemberSubjectCaller(adminViews.Subject)
	project, err := metricDigestProjectInOwnSpace(ctx, definitions, adminDef, configmodel.CreateProjectInput{Name: "后代汇总快照"})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, definitions, adminDef, project.ID, publicMetricDescendantsDefinition())
	must(t, err)
	create := func(kind, title string) workitemmodel.Record {
		t.Helper()
		item, err := workItems.CreateRecord(ctx, adminWork, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return item
	}
	link := func(relation string, parent, child workitemmodel.Record) {
		t.Helper()
		_, err := workItems.CreateLink(ctx, adminWork, project.ID, workitembiz.CreateLinkInput{RelationID: relation, SourceID: parent.ID, TargetID: child.ID})
		must(t, err)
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
	view, err := views.CreateView(ctx, adminViews, project.ID, viewsmodel.ViewInput{
		Name: "按后代数量筛选", TypeID: "portfolio", Visibility: "private", Mode: "metrics",
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "desc-count", Operator: "eq", Value: json.RawMessage(`2`)},
	})
	must(t, err)
	chart, err := views.CreateProjectViewMetricChart(ctx, adminViews, project.ID, view.ID, viewsmodel.MetricChartInput{
		Name: "公开后代统计", UpdateMode: "snapshot", Display: viewsmodel.MetricChartDisplay{Type: "table"},
		Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
	})
	must(t, err)
	ref := viewsmodel.MetricChartRef{Kind: "project_view", ProjectID: project.ID, ViewID: view.ID, ChartID: chart.ID}
	refresh := func() viewsmodel.MetricChartSnapshot {
		t.Helper()
		item, err := views.RefreshMetricChartSnapshot(ctx, adminViews, viewsmodel.MetricChartSnapshotRefreshInput{Chart: ref, ChartRevision: chart.Revision})
		must(t, err)
		if !item.Available || item.Result == nil || len(item.Result.Buckets) != 1 || item.Result.Buckets[0].RowCount != 1 {
			t.Fatalf("public snapshot selected the wrong roots: %+v", item)
		}
		return item
	}
	assertAvailable := func(id string, expected bool) {
		t.Helper()
		item, err := metricQueries.MetricChartSnapshot(ctx, caller, id)
		must(t, err)
		if item.Available != expected || (item.Result != nil) != expected {
			t.Fatalf("availability = %t, result = %+v, want %t", item.Available, item.Result, expected)
		}
	}
	remove := func(item workitemmodel.Record) {
		t.Helper()
		current, err := workItems.Record(ctx, adminWork, project.ID, item.ID)
		must(t, err)
		must(t, workItems.DeleteRecord(ctx, adminWork, project.ID, item.ID, current.WorkItemRevision))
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
	db := pgfixture.Open(t, ctx)
	must(t, schema.SeedDemo(ctx, db))
	definitions := newDefinitionTestService(db, newIdentityTestService(db))
	workItems := newWorkItemTestService(db)
	channels := metricDigestTestChannels(t, db, 3, "https://workspace.example.test/projects/{projectId}/items/{workItemId}", workItems.Pipeline())
	automations := projectproviders.NewAutomationService(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	adminDef := definitionActorForAPITest(t, admin)
	adminWork := workItemActorForAPITest(t, admin)
	space, err := definitions.CreateSpace(ctx, adminDef, "公共后代汇总通知")
	must(t, err)
	channel, err := channels.CreateSpaceNotificationChannel(ctx, identityTestSubject(t, admin), admin.RequestID, space.ID, notificationfixture.CreateNotificationChannelInput{
		Name: "后代统计", Kind: "webhook", EndpointURL: "https://receiver.example.test/hook",
	})
	must(t, err)
	definition := publicMetricDescendantsDefinition()
	for _, field := range []configmodel.ProjectField{
		{ID: "desc-sum", Key: "desc-sum", Name: "公开后代金额", Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "rollup", RollupID: "visible-amount"}}},
		{ID: "legacy-formula", Key: "legacy-formula", Name: "已有公式", Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "literal", Kind: "number", Value: json.RawMessage(`864`)}}},
	} {
		definition.Fields = append(definition.Fields, field)
		definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: field.ID})
	}

	project, err := createDefinedProject(ctx, definitions, adminDef, configmodel.CreateProjectInput{
		Name: "公共后代汇总通知", SpaceID: space.ID,
	}, definition)
	must(t, err)
	installation := installMetricDigestExecutor(t, openplatformfixture.New(db), admin, project)
	template := &notificationmodel.NotificationTemplate{
		Title:      "{{workItem.title}}",
		Paragraphs: []string{"后代 {{field.desc-count}}"},
		Fields: []notificationmodel.NotificationTemplateField{
			{Label: "金额", FieldID: "desc-sum"}, {Label: "已有公式", FieldID: "legacy-formula"},
		},
	}
	_, err = automations.PutAutomationRule(ctx, metricDigestAutomationActor(t, admin), project.ID, "notify-descendants", automationmodel.AutomationRuleInput{
		Name: "外发后代汇总", Enabled: true, InstallationID: installation.Installation.ID,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "portfolio"},
		Action:  automationmodel.AutomationAction{Kind: "send_channel_message", ChannelID: channel.Channel.ID, NotificationTemplate: template},
	})
	must(t, err)
	create := func(kind, title, amount string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}
		if amount != "" {
			input.Values = map[string]json.RawMessage{"amount": json.RawMessage(amount)}
		}
		item, err := workItems.CreateRecord(ctx, adminWork, project.ID, input, "")
		must(t, err)
		return item
	}
	link := func(relation string, parent, child workitemmodel.Record) {
		t.Helper()
		_, err := workItems.CreateLink(ctx, adminWork, project.ID, workitembiz.CreateLinkInput{RelationID: relation, SourceID: parent.ID, TargetID: child.ID})
		must(t, err)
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
		for range 32 {
			advanced, err := automations.RunNextAutomation(ctx)
			must(t, err)
			if !advanced {
				return
			}
		}
		t.Fatal("automation queue did not drain")
	}
	checkDelivery := func(title, sum string) {
		t.Helper()
		var deliveries []notificationfixture.NotificationContent
		processed, err := channels.RunNextNotificationChannelDelivery(ctx, notificationfixture.SenderFunc(func(_ context.Context, _, _ string, _ []byte, _ string, item notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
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

func publicMetricDescendantsDefinition() configmodel.ProjectDefinition {
	relation := func(id, from, to string) configmodel.Relation {
		return configmodel.Relation{ID: id, Name: id, ReverseName: "上级 " + id, SourceTypeID: from, TargetTypeID: to, Hierarchy: true}
	}
	rollup := func(id, operation, fieldID string) configmodel.ProjectRollup {
		return configmodel.ProjectRollup{
			ID: id, Name: id, SourceTypeID: "portfolio", Operation: operation, FieldID: fieldID,
			Path: []configmodel.ProjectRollupHop{{Kind: "descendants", RelationIDs: []string{
				"through-gate", "through-work", "direct-work", "private-branch", "private-leaves",
			}}},
		}
	}
	definition := publicMetricRollupFixture()
	definition.Types[0].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "desc-count"}}
	definition.Types[1].Visibility = ""
	definition.Types[1].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "amount"}}
	definition.Types[2].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "amount"}}
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "private-gate", Key: "private-gate", Name: "内部入口", Visibility: "participants",
		FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "amount"}},
	})
	definition.Fields = append(definition.Fields, configmodel.ProjectField{
		ID: "desc-count", Key: "desc-count", Name: "后代数量", Kind: "formula",
		Formula: &configmodel.FormulaDefinition{ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "rollup", RollupID: "visible-count"}},
	})
	definition.Relations = []configmodel.Relation{
		relation("through-gate", "portfolio", "gate"),
		relation("through-work", "gate", "work"),
		relation("direct-work", "portfolio", "work"),
		relation("private-branch", "portfolio", "private-gate"),
		relation("private-leaves", "private-gate", "work"),
		{ID: "unselected", Name: "普通关联", ReverseName: "关联来源", SourceTypeID: "portfolio", TargetTypeID: "work"},
	}
	definition.Rollups = []configmodel.ProjectRollup{
		rollup("visible-count", "count", ""),
		rollup("visible-amount", "sum", "amount"),
		rollup("visible-status", "status_counts", ""),
	}
	return definition
}

func publicMetricRollupFixture() configmodel.ProjectDefinition {
	viaGate := []configmodel.ProjectRollupHop{{RelationID: "portfolio-gates", Direction: "forward"}, {RelationID: "work-gates", Direction: "reverse"}}
	direct := []configmodel.ProjectRollupHop{{RelationID: "portfolio-work", Direction: "forward"}}
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "portfolio", Key: "portfolio", Name: "组合"},
			{ID: "gate", Key: "gate", Name: "审批入口", Visibility: "participants"},
			{ID: "work", Key: "work", Name: "工作项", RoleIDs: []string{"finance"}, WorkflowIDs: []string{"delivery"}, DefaultWorkflowID: "delivery",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "amount", ReadRoleIDs: []string{"finance"}}}},
			{ID: "task", Key: "task", Name: "子任务", IsTask: true},
			{ID: "other-task", Key: "other-task", Name: "其他子任务", IsTask: true},
		},
		Fields: []configmodel.ProjectField{{ID: "amount", Key: "amount", Name: "金额", Kind: "number"}},
		Roles:  []configmodel.ProjectRoleDefinition{{ID: "finance", Key: "finance", Name: "财务"}},
		Workflows: []configmodel.ProjectWorkflow{{ID: "delivery", Key: "delivery", Name: "交付", InitialStatusID: "waiting",
			Statuses: []configmodel.WorkflowStatus{{ID: "waiting", Name: "未开始", Category: "todo"}, {ID: "doing", Name: "进行中", Category: "in_progress"},
				{ID: "finished", Name: "已完成", Category: "done"}},
			Transitions: []configmodel.ProjectWorkflowTransition{{From: "waiting", To: "doing"}, {From: "waiting", To: "finished"}},
		}},
		Relations: []configmodel.Relation{
			{ID: "portfolio-gates", Name: "组合的入口", ReverseName: "入口的组合", SourceTypeID: "portfolio", TargetTypeID: "gate"},
			{ID: "work-gates", Name: "工作的入口", ReverseName: "入口的工作", SourceTypeID: "work", TargetTypeID: "gate"},
			{ID: "portfolio-work", Name: "组合的工作", ReverseName: "工作的组合", SourceTypeID: "portfolio", TargetTypeID: "work"},
		},
		Rollups: []configmodel.ProjectRollup{
			{ID: "visible-count", Name: "关联工作数", SourceTypeID: "portfolio", Path: viaGate, Operation: "count"},
			{ID: "visible-amount", Name: "关联金额", SourceTypeID: "portfolio", Path: viaGate, Operation: "sum", FieldID: "amount"},
			{ID: "visible-status", Name: "关联状态分类", SourceTypeID: "portfolio", Path: viaGate, Operation: "status_counts"},
			{ID: "direct-count", Name: "直接工作数", SourceTypeID: "portfolio", Path: direct, Operation: "count"},
			{ID: "direct-amount", Name: "直接金额", SourceTypeID: "portfolio", Path: direct, Operation: "sum", FieldID: "amount"},
			{ID: "children-count", Name: "子任务数量", SourceTypeID: "portfolio", Path: []configmodel.ProjectRollupHop{{Kind: "children", TypeID: "task"}}, Operation: "count"},
		},
	}
}
