package automation_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAutomationMetricDigestOccurrencesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "度量摘要排程空间")
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "work", Key: "work", Name: "工作项"}}}
	project, err := projectfixture.CreateConfiguredProject(ctx, world.Definition, definitionActor(admin), configmodel.CreateProjectInput{Name: "度量摘要排程项目", SpaceID: space.ID}, definition)
	must(t, err)
	record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "work", Title: "工作项"}, "")
	must(t, err)
	for _, member := range []string{"zhou", "lin"} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, member, "viewer")
		must(t, err)
	}
	installed := installLinkTestApplication(t, world, admin, project, "度量摘要调度执行者", "editor", automationmodel.ExecutorScopes())
	view, err := world.Views.CreateView(ctx, viewsmodel.Actor{Subject: actorSubject(admin)}, project.ID, viewsmodel.ViewInput{Name: "摘要视图", Mode: "list", Visibility: "shared"})
	must(t, err)
	chart, err := world.Views.CreateProjectViewMetricChart(ctx, viewsmodel.Actor{Subject: actorSubject(admin)}, project.ID, view.ID, viewsmodel.MetricChartInput{
		Name: "计数", Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		Display: viewsmodel.MetricChartDisplay{Type: "table"},
	})
	must(t, err)
	alternate, err := world.Views.CreateProjectViewMetricChart(ctx, viewsmodel.Actor{Subject: actorSubject(admin)}, project.ID, view.ID, viewsmodel.MetricChartInput{
		Name: "另一张计数图", Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
	})
	must(t, err)
	date := time.Now().UTC().AddDate(0, 0, 4).Truncate(24 * time.Hour)
	firstSlot := date.Add(8 * time.Hour)
	schedule := automationmodel.AutomationSchedule{Frequency: "day", Every: 1, StartDate: date.Format(time.DateOnly), LocalTime: "08:00", TimeZone: "UTC"}
	chartRef := notificationmodel.MetricChartRef{Kind: "project_view", ProjectID: project.ID, ViewID: view.ID, ChartID: chart.ID}
	input := automationmodel.AutomationRuleInput{Name: "项目定时度量摘要", InstallationID: installed.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "automation.recurring_scheduled", Schedule: &schedule},
		Actions: []automationmodel.AutomationAction{{Kind: "send_metric_digest", Charts: []notificationmodel.MetricChartRef{chartRef}, MemberIDs: []string{"zhou", "lin"}}},
	}
	const ruleID = "project-metric-digest"
	copyInput := func() automationmodel.AutomationRuleInput {
		candidate := input
		candidate.Actions = []automationmodel.AutomationAction{input.Actions[0].Clone()}
		return candidate
	}
	for _, invalid := range []func(*automationmodel.AutomationRuleInput){
		func(input *automationmodel.AutomationRuleInput) {
			input.Trigger.EventType = "work_item.created"
			input.Trigger.TypeID = "shot"
		},
		func(input *automationmodel.AutomationRuleInput) { input.Trigger.TypeID = "shot" },
		func(input *automationmodel.AutomationRuleInput) { input.Trigger.NodeID = "design" },
		func(input *automationmodel.AutomationRuleInput) {
			input.Conditions = []automationmodel.AutomationCondition{{FieldID: "name", Operator: "is_set"}}
		},
		func(input *automationmodel.AutomationRuleInput) { input.Actions[0].Kind = "create_record" },
		func(input *automationmodel.AutomationRuleInput) { input.ConditionMatch = "any" },
		func(input *automationmodel.AutomationRuleInput) {
			input.Actions = append(input.Actions, input.Actions[0])
		},
		func(input *automationmodel.AutomationRuleInput) {
			input.Actions[0].Charts = make([]notificationmodel.MetricChartRef, 11)
		},
		func(input *automationmodel.AutomationRuleInput) {
			input.Actions[0].Charts = []notificationmodel.MetricChartRef{chartRef, chartRef}
		},
		func(input *automationmodel.AutomationRuleInput) { input.Actions[0].ChannelID = chartRef.ChartID },
	} {
		candidate := copyInput()
		invalid(&candidate)
		_, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, candidate)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_definition")
	}
	candidate := copyInput()
	candidate.Actions[0].MemberIDs = []string{"not-a-project-member"}
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, candidate)
	requireDomainError(t, err, http.StatusBadRequest, "metric_digest_recipient_unavailable")
	candidate = copyInput()
	missingView := chartRef
	missingView.ViewID = "nonexistent-view"
	candidate.Actions[0].Charts = []notificationmodel.MetricChartRef{missingView}
	_, err = world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, candidate)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")

	rule, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
	must(t, err)
	for _, actions := range []string{
		`[{"kind":"set_fields"}]`,
		`[{"kind":"send_metric_digest"},{"kind":"set_fields"}]`,
	} {
		_, err := db.ExecContext(ctx, `UPDATE automation_rule_revisions SET actions=$5::jsonb
			WHERE (tenant_id,project_id,rule_id,revision)=($1,$2,$3,$4)`, admin.TenantID, project.ID, ruleID, rule.Revision, actions)
		var violation *pgconn.PgError
		if !errors.As(err, &violation) || violation.ConstraintName != "automation_rule_revisions_schedule_check" {
			t.Fatalf("expected scheduled rule to require exactly one digest action for %s, got %v", actions, err)
		}
	}
	preview, err := world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{ExpectedRevision: &rule.Revision})
	must(t, err)
	if preview.Status != "would_apply" || preview.ScheduledFor == nil || !preview.ScheduledFor.Equal(firstSlot) ||
		preview.OccurrenceDate != date.Format(time.DateOnly) || preview.SourceRecordID != "" || len(preview.RecipientResolution) != 0 {
		t.Fatalf("recordless preview was not a schedule-only projection: %+v", preview)
	}
	_, err = world.Automation.PreviewAutomationRule(ctx, automationActor(admin), project.ID, ruleID, automationmodel.AutomationPreviewInput{EventID: "event"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_automation_preview_selector")
	tick := func(at time.Time) bool {
		t.Helper()
		advanced, err := world.Automation.RunNextMetricDigestAutomation(ctx, at)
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
			advanced, err := world.Automation.RunNextMetricDigestAutomation(ctx, firstSlot)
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
	runs := func() []automationmodel.AutomationRun {
		t.Helper()
		page, err := world.Automation.ListAutomationRuns(ctx, automationActor(admin), project.ID, ruleID, automationmodel.RecordPageQuery{})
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
	input.Actions[0].Charts = []notificationmodel.MetricChartRef{updatedRef}
	schedule.LocalTime = "13:00"
	updated, err := world.Automation.PutAutomationRule(ctx, automationActor(admin), project.ID, ruleID, input)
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
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActor(admin), project.ID, "lin"))
	secondSlot := date.AddDate(0, 0, 1).Add(13 * time.Hour)
	_, err = db.ExecContext(ctx, `ALTER TABLE member_metric_digest_notifications ADD CONSTRAINT temporary_reject_digest_enqueues
		CHECK (recipient_member_id <> 'zhou') NOT VALID`)
	must(t, err)
	if advanced, err := world.Automation.RunNextMetricDigestAutomation(ctx, secondSlot); advanced || err == nil || len(runs()) != 1 {
		t.Fatalf("failed enqueue consumed its occurrence: %v, %v", advanced, err)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_metric_digest_notifications DROP CONSTRAINT temporary_reject_digest_enqueues`)
	must(t, err)
	if tick(secondSlot) {
		t.Fatal("rule retried the failed digest before its backoff elapsed")
	}
	_, err = db.ExecContext(ctx, `UPDATE background_job_leases SET available_at = clock_timestamp() - interval '1 second'
		WHERE (queue_kind,tenant_id,scope_id)=('automation_metric_digest',$1,$2) AND attempts=1 AND blocked_at IS NULL`,
		admin.TenantID, project.ID)
	must(t, err)
	if !tick(secondSlot) {
		t.Fatal("rule did not run its second scheduled date")
	}
	second := runs()[0]
	if second.RuleRevision != updated.Revision || countRecipients(second.ID) != 1 {
		t.Fatalf("digest ignored its new rule revision or retained a revoked recipient: %+v", second)
	}
	var pending int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM background_job_leases
		WHERE (queue_kind,tenant_id,scope_id)=('automation_metric_digest',$1,$2)
		AND (attempts > 0 OR lease_token IS NOT NULL)`, admin.TenantID, project.ID).Scan(&pending))
	if pending != 0 {
		t.Fatalf("successful retry left %d durable retry rows", pending)
	}
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActor(admin), project.ID, "zhou"))
	thirdSlot := secondSlot.AddDate(0, 0, 1)
	if !tick(thirdSlot) || tick(thirdSlot) {
		t.Fatal("unavailable recipient roster did not consume exactly one slot")
	}
	third := runs()[0]
	if third.Status != "skipped" || third.ReasonCode != "metric_digest_recipients_unavailable" || countRecipients(third.ID) != 0 {
		t.Fatalf("missing roster did not produce a bounded skip receipt: %+v", third)
	}
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, "zhou", "viewer")
	must(t, err)
	fourthSlot := thirdSlot.AddDate(0, 0, 1)
	_, err = db.ExecContext(ctx, `ALTER TABLE member_metric_digest_notifications ADD CONSTRAINT temporary_reject_digest_enqueues
		CHECK (recipient_member_id <> 'zhou') NOT VALID`)
	must(t, err)
	if advanced, err := world.Automation.RunNextMetricDigestAutomation(ctx, fourthSlot); advanced || err == nil {
		t.Fatalf("poison digest initial attempt = (%t, %v)", advanced, err)
	}
	_, err = db.ExecContext(ctx, `UPDATE background_job_leases SET attempts=9, available_at = clock_timestamp() - interval '1 second'
		WHERE (queue_kind,tenant_id,scope_id)=('automation_metric_digest',$1,$2) AND attempts=1 AND blocked_at IS NULL`,
		admin.TenantID, project.ID)
	must(t, err)
	if advanced, err := world.Automation.RunNextMetricDigestAutomation(ctx, fourthSlot); !advanced || err == nil {
		t.Fatalf("poison digest terminal attempt = (%t, %v)", advanced, err)
	}
	var blocked bool
	must(t, db.QueryRowContext(ctx, `SELECT blocked_at IS NOT NULL AND attempts=10 AND lease_token IS NULL
		FROM background_job_leases WHERE (queue_kind,tenant_id,scope_id)=('automation_metric_digest',$1,$2)`,
		admin.TenantID, project.ID).Scan(&blocked))
	fourth := runs()[0]
	if !blocked || fourth.Status != "failed" || fourth.ReasonCode != "automation_worker_dlq" ||
		fourth.RuleRevision != updated.Revision || fourth.ScheduledFor == nil || !fourth.ScheduledFor.Equal(fourthSlot) ||
		countRecipients(fourth.ID) != 0 || tick(fourthSlot) {
		t.Fatalf("expected a blocked lease and one terminal failure receipt, got block=%t %+v", blocked, fourth)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_metric_digest_notifications DROP CONSTRAINT temporary_reject_digest_enqueues`)
	must(t, err)
	fifthSlot := fourthSlot.AddDate(0, 0, 1)
	if !tick(fifthSlot) || len(runs()) != 5 || runs()[0].Status != "succeeded" {
		t.Fatal("terminal occurrence prevented the next digest from succeeding")
	}
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, installed.Installation.ID, project.ID))
	if tick(fifthSlot.AddDate(0, 0, 1)) || len(runs()) != 5 {
		t.Fatal("revoked application authority consumed another scheduled slot")
	}
}
