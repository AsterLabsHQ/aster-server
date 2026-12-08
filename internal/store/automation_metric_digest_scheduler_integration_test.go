package store_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
)

func TestAutomationMetricDigestOccurrencesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, _ := store.NewTestNotificationStore(t, db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "度量摘要排程空间")
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{{ID: "work", Key: "work", Name: "工作项"}}})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "度量摘要排程项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "work", Title: "工作项"}, "")
	must(t, err)
	for _, member := range []string{"zhou", "lin"} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member, "viewer")
		must(t, err)
	}
	installed := installLinkTestApplication(t, repo, admin, project, "度量摘要调度执行者", "editor",
		[]string{store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{Name: "摘要视图", Mode: "list", Visibility: "shared"})
	must(t, err)
	chart, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, store.MetricChartInput{
		Name: "计数", Query: store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		Display: store.MetricChartDisplay{Type: "table"},
	})
	must(t, err)
	alternate, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, store.MetricChartInput{
		Name: "另一张计数图", Query: store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		Display: store.MetricChartDisplay{Type: "indicator"},
	})
	must(t, err)
	date := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour)
	firstSlot := date.Add(8 * time.Hour)
	schedule := store.AutomationSchedule{Frequency: "day", Every: 1, StartDate: date.Format(time.DateOnly), LocalTime: "08:00", TimeZone: "UTC"}
	chartRef := store.MetricChartRef{Kind: "project_view", ProjectID: project.ID, ViewID: view.ID, ChartID: chart.ID}
	input := store.AutomationRuleInput{Name: "项目定时度量摘要", InstallationID: installed.Installation.ID, Enabled: true,
		Trigger: store.AutomationTrigger{EventType: "automation.recurring_scheduled", Schedule: &schedule},
		Action:  store.AutomationAction{Kind: "send_metric_digest", Charts: []store.MetricChartRef{chartRef}, MemberIDs: []string{"zhou", "lin"}},
	}
	const ruleID = "project-metric-digest"
	for _, invalid := range []func(*store.AutomationRuleInput){
		func(input *store.AutomationRuleInput) {
			input.Trigger.EventType = "work_item.created"
			input.Trigger.TypeID = "shot"
		},
		func(input *store.AutomationRuleInput) { input.Trigger.TypeID = "shot" },
		func(input *store.AutomationRuleInput) { input.Trigger.NodeID = "design" },
		func(input *store.AutomationRuleInput) {
			input.Conditions = []store.AutomationCondition{{FieldID: "name"}}
		},
		func(input *store.AutomationRuleInput) { input.Action.Kind = "create_record" },
		func(input *store.AutomationRuleInput) { input.Action.Charts = make([]store.MetricChartRef, 11) },
		func(input *store.AutomationRuleInput) {
			input.Action.Charts = []store.MetricChartRef{chartRef, chartRef}
		},
		func(input *store.AutomationRuleInput) { input.Action.ChannelID = chartRef.ChartID },
	} {
		candidate := input
		invalid(&candidate)
		_, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, candidate)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	}
	candidate := input
	candidate.Action.MemberIDs = []string{"not-a-project-member"}
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, candidate)
	requireDomainError(t, err, http.StatusBadRequest, "metric_digest_recipient_unavailable")
	candidate = input
	missingView := chartRef
	missingView.ViewID = "nonexistent-view"
	candidate.Action.Charts = []store.MetricChartRef{missingView}
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, candidate)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")

	rule, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, input)
	must(t, err)
	preview, err := store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{ExpectedRevision: &rule.Revision})
	must(t, err)
	if preview.Status != "would_apply" || preview.ScheduledFor == nil || !preview.ScheduledFor.Equal(firstSlot) ||
		preview.OccurrenceDate != date.Format(time.DateOnly) || preview.SourceRecordID != "" || len(preview.RecipientResolution) != 0 {
		t.Fatalf("recordless preview was not a schedule-only projection: %+v", preview)
	}
	_, err = store.AutomationServiceForTest(repo).PreviewAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.AutomationPreviewInput{EventID: "event"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_preview_selector")
	tick := func(at time.Time) bool {
		t.Helper()
		advanced, err := store.AutomationServiceForTest(repo).RunNextMetricDigestAutomation(ctx, at)
		must(t, err)
		return advanced
	}
	if tick(firstSlot.Add(-time.Microsecond)) {
		t.Fatal("digest ran before its scheduled instant")
	}
	type attempt struct {
		advanced bool
		err      error
	}
	workers := make(chan attempt, 6)
	for range cap(workers) {
		go func() {
			advanced, err := store.AutomationServiceForTest(repo).RunNextMetricDigestAutomation(ctx, firstSlot)
			workers <- attempt{advanced, err}
		}()
	}
	var completed int
	for range cap(workers) {
		result := <-workers
		must(t, result.err)
		if result.advanced {
			completed++
		}
	}
	if completed != 1 {
		t.Fatalf("occurrence was consumed %d times", completed)
	}
	runs := func() []automationkit.AutomationRun {
		t.Helper()
		page, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, automationkit.RecordPageQuery{})
		must(t, err)
		return page.Items
	}
	firstRuns := runs()
	if len(firstRuns) != 1 {
		t.Fatalf("unexpected occurrence count: %+v", firstRuns)
	}
	first := firstRuns[0]
	if first.OriginKind != "metric_digest" || first.SourceRecordID != "" || first.ResultRecordID != "" || first.EventID != "" ||
		first.CollectionBatchID != "" || first.ScheduledFor == nil || !first.ScheduledFor.Equal(firstSlot) ||
		first.OccurrenceDate != date.Format(time.DateOnly) || first.Status != "succeeded" {
		t.Fatalf("invalid recordless receipt: %+v", first)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO automation_runs
		(tenant_id,project_id,id,rule_id,rule_revision,trigger_position,status,source_record_id,scheduled_for)
		VALUES ($1,$2,$3,$4,$5,1,'succeeded',$6,$7)`, admin.TenantID, project.ID, first.ID+"-forged", ruleID, rule.Revision, record.ID, firstSlot)
	var pgError *pgconn.PgError
	if !errors.As(err, &pgError) || pgError.ConstraintName != "automation_runs_rule_revision_scope_fk" {
		t.Fatalf("scheduled rule revision accepted a work-item execution receipt: %v", err)
	}
	countRecipients := func(runID string) int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_metric_digest_notifications WHERE (tenant_id,project_id,run_id)=($1,$2,$3)`,
			admin.TenantID, project.ID, runID).Scan(&count))
		return count
	}
	if countRecipients(first.ID) != 2 {
		t.Fatal("initial digest did not atomically enqueue one entry for each member")
	}
	input.ExpectedRevision = rule.Revision
	input.Name = "已修改摘要规则"
	updatedRef := chartRef
	updatedRef.ChartID = alternate.ID
	input.Action.Charts = []store.MetricChartRef{updatedRef}
	schedule.LocalTime = "13:00"
	updated, err := store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, ruleID, input)
	must(t, err)
	if tick(date.Add(13 * time.Hour)) {
		t.Fatal("editing a consumed local date replayed the digest")
	}
	var generation, initialGeneration int64
	for i, revision := range []int64{rule.Revision, updated.Revision} {
		target := &initialGeneration
		if i != 0 {
			target = &generation
		}
		must(t, db.QueryRowContext(ctx, `SELECT schedule_generation FROM automation_rule_revisions WHERE
			(tenant_id,project_id,rule_id,revision)=($1,$2,$3,$4)`, admin.TenantID, project.ID, ruleID, revision).Scan(target))
	}
	if initialGeneration != generation {
		t.Fatalf("non-calendar rules changed the generation: %d -> %d", initialGeneration, generation)
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, "lin"))
	secondSlot := date.AddDate(0, 0, 1).Add(13 * time.Hour)
	_, err = db.ExecContext(ctx, `ALTER TABLE member_metric_digest_notifications ADD CONSTRAINT temporary_reject_digest_enqueues
		CHECK (recipient_member_id <> 'zhou') NOT VALID`)
	must(t, err)
	if advanced, err := store.AutomationServiceForTest(repo).RunNextMetricDigestAutomation(ctx, secondSlot); advanced || err == nil || len(runs()) != 1 {
		t.Fatalf("failed enqueue consumed its occurrence: %v, %v", advanced, err)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_metric_digest_notifications DROP CONSTRAINT temporary_reject_digest_enqueues`)
	must(t, err)
	if !tick(secondSlot) {
		t.Fatal("rule did not run its second scheduled date")
	}
	second := runs()[0]
	if second.RuleRevision != updated.Revision || countRecipients(second.ID) != 1 {
		t.Fatalf("digest ignored its new rule revision or retained a revoked recipient: %+v", second)
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, "zhou"))
	thirdSlot := secondSlot.AddDate(0, 0, 1)
	if !tick(thirdSlot) || tick(thirdSlot) {
		t.Fatal("unavailable recipient roster did not consume exactly one slot")
	}
	third := runs()[0]
	if third.Status != "skipped" || third.ReasonCode != "metric_digest_recipients_unavailable" || countRecipients(third.ID) != 0 {
		t.Fatalf("missing roster did not produce a bounded skip receipt: %+v", third)
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installed.Installation.ID, project.ID))
	if tick(thirdSlot.AddDate(0, 0, 1)) || len(runs()) != 3 {
		t.Fatal("revoked application authority consumed another scheduled slot")
	}
}
