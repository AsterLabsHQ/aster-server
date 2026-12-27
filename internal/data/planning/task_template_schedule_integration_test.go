package planning_test

import (
	"database/sql"
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTaskTemplateBaselinePinOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project := createTaskTemplateProject(t, repo, admin, "基准工期", "software")
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	durationV1, durationV2 := 2, 4
	config.TaskTemplates[0].DefaultOnCreate = false
	config.TaskTemplates[0].Items = []configmodel.TaskTemplateItem{
		{ID: "build", TypeID: "task", Title: "实施", DurationWorkdays: &durationV1},
		{ID: "document", TypeID: "task", Title: "文档"},
	}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, input, "")
		must(t, err)
		return record
	}
	manualParent := create(workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "手动套用"})
	if manualParent.TaskTemplateApplication != nil {
		t.Fatalf("parent should not apply a template automatically: %+v", manualParent)
	}
	manualChild := create(workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "实施", OwnerID: manualParent.ID})
	applied, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, manualParent.ID, config.TaskTemplates[0].ID, planningbiz.ApplyTaskTemplateInput{})
	must(t, err)
	if len(applied.Items) != 2 || applied.Items[0].Schedule != nil || applied.Items[0].Revision != 1 {
		t.Fatalf("pinning a baseline should leave dates and task revision unchanged: %+v", applied)
	}
	oldTask, unsetTask := applied.Items[0], applied.Items[1]

	config.TaskTemplates[0].Items[0].DurationWorkdays = &durationV2
	config.TaskTemplates[0].DefaultOnCreate = true
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	next := create(workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "默认套用"})
	if next.TaskTemplateApplication == nil || len(next.TaskTemplateApplication.TaskIDs) != 2 {
		t.Fatalf("creation did not apply task template: %+v", next)
	}
	newTaskID := next.TaskTemplateApplication.TaskIDs[0]
	newTask, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, newTaskID)
	must(t, err)
	if newTask.Schedule != nil || newTask.Revision != 1 {
		t.Fatalf("default application added a schedule or a revision: %+v", newTask)
	}
	retry, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, manualParent.ID, config.TaskTemplates[0].ID, planningbiz.ApplyTaskTemplateInput{})
	must(t, err)
	if len(retry.Items) != 2 || retry.Items[0].ID != oldTask.ID {
		t.Fatalf("replay did not retain original tasks: %+v", retry)
	}

	title := "新版配置发布后修改的标题"
	currentTask, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, oldTask.ID)
	must(t, err)
	updated, err := repo.WorkItems.UpdateWorkItem(ctx, workItemActor(admin), project.ID, oldTask.ID, workitemmodel.UpdateWorkItemInput{
		Revision: currentTask.WorkItemRevision, Title: &title,
	})
	must(t, err)
	assertBaseline := func(taskID string, expected sql.NullInt64) {
		t.Helper()
		var baseline sql.NullInt64
		must(t, db.QueryRowContext(ctx, `SELECT base_duration_workdays FROM tasks
			WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, admin.TenantID, project.ID, taskID).Scan(&baseline))
		if baseline != expected {
			t.Fatalf("task %s baseline = %+v, want %+v", taskID, baseline, expected)
		}
	}
	assertAll := func() {
		t.Helper()
		assertBaseline(oldTask.ID, sql.NullInt64{Int64: 2, Valid: true})
		assertBaseline(newTaskID, sql.NullInt64{Int64: 4, Valid: true})
		assertBaseline(unsetTask.ID, sql.NullInt64{})
		assertBaseline(manualChild.ID, sql.NullInt64{})
	}
	assertAll()

	after, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, oldTask.ID)
	must(t, err)
	if after.Parent != nil || after.ChildCount == nil || *after.ChildCount != 0 {
		t.Fatalf("task ownership must not create a work item hierarchy: %+v", after)
	}
	// Only the detail reads the child count and the attachments.
	after.ChildCount, after.Attachments = nil, nil
	if !reflect.DeepEqual(updated, after) {
		t.Fatalf("reloading the original work item changed it: before=%+v after=%+v", updated, after)
	}
}

func TestTaskTemplateWorkdayScheduleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "workday-schedule"}
	inputCalendar := planningfixture.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []planningfixture.WorkCalendarRule{
		{Date: "2026-11-28", Working: true},
		{Date: "2026-11-30", Working: false},
	}}
	calendar, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, inputCalendar)
	must(t, err)

	project := createTaskTemplateProject(t, repo, admin, "工作日排期", "software")
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	duration, estimate := 2, 17
	config.TaskTemplates[0].Items = []configmodel.TaskTemplateItem{
		{ID: "ship", TypeID: "task", Title: "发布", DependsOn: []string{"test", "docs"}},
		{ID: "test", TypeID: "task", Title: "验证", DurationWorkdays: &duration, DependsOn: []string{"build"}},
		{ID: "docs", TypeID: "task", Title: "文档", DependsOn: []string{"build"}},
		{ID: "build", TypeID: "task", Title: "开发", DurationWorkdays: &duration, EstimateMinutes: &estimate},
	}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	templateID := config.TaskTemplates[0].ID
	parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "研发计划"}, "")
	must(t, err)
	preview := func(actor testworld.Actor, date, direction string) (planningbiz.TaskTemplateSchedulePreview, error) {
		return repo.Planning.PreviewTaskTemplateSchedule(ctx, planningActor(actor), project.ID, parent.ID, templateID,
			planningbiz.TaskTemplateScheduleInput{AnchorDate: date, ScheduleDirection: direction})
	}
	assertDates := func(result planningbiz.TaskTemplateSchedulePreview, expected [][3]string) {
		t.Helper()
		var actual [][3]string
		for _, item := range result.Items {
			actual = append(actual, [3]string{item.ItemID, item.Schedule.StartDate, item.Schedule.DueDate})
		}
		if !reflect.DeepEqual(actual, expected) {
			t.Fatalf("unexpected dates: got %v want %v", actual, expected)
		}
	}
	forward, err := preview(admin, "2026-11-27", "forward")
	must(t, err)
	assertDates(forward, [][3]string{
		{"ship", "2026-12-03", "2026-12-03"},
		{"test", "2026-12-01", "2026-12-02"},
		{"docs", "2026-12-01", "2026-12-01"},
		{"build", "2026-11-27", "2026-11-28"},
	})
	if forward.CalendarRevision != calendar.Revision || forward.ConfigRevision != config.Revision ||
		forward.Items[3].Schedule.EstimateMinutes == nil || *forward.Items[3].Schedule.EstimateMinutes != estimate {
		t.Fatalf("preview omitted calendar, project revision, or work estimate: %+v", forward)
	}
	backward, err := preview(admin, "2026-12-03", "backward")
	must(t, err)
	assertDates(backward, [][3]string{
		{"ship", "2026-12-03", "2026-12-03"},
		{"test", "2026-12-01", "2026-12-02"},
		{"docs", "2026-12-02", "2026-12-02"},
		{"build", "2026-11-27", "2026-11-28"},
	})
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = preview(viewer, "2026-11-27", "forward")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")

	applyInput := planningbiz.ApplyTaskTemplateInput{AnchorDate: "2026-11-27", ScheduleDirection: "forward",
		ExpectedCalendarRevision: &forward.CalendarRevision, ExpectedConfigRevision: &forward.ConfigRevision}
	applied, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, parent.ID, templateID, applyInput)
	must(t, err)
	if applied.CalendarRevision == nil || *applied.CalendarRevision != calendar.Revision || len(applied.Items) != len(forward.Items) {
		t.Fatalf("application did not record the exact preview calendar: %+v", applied)
	}
	for i, item := range applied.Items {
		if !reflect.DeepEqual(item.Schedule, (*workitemmodel.Schedule)(&forward.Items[i].Schedule)) {
			t.Fatalf("applied item %s differs from preview: %+v", item.ID, item.Schedule)
		}
	}
	var auditedRevision int64
	must(t, db.QueryRowContext(ctx, `SELECT (details->>'calendarRevision')::bigint FROM audit_events
		WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'task_template.applied'`,
		admin.TenantID, project.ID).Scan(&auditedRevision))
	if auditedRevision != calendar.Revision {
		t.Fatalf("application audit has revision %d, want %d", auditedRevision, calendar.Revision)
	}

	calendar.Rules = append(calendar.Rules, planningfixture.WorkCalendarRule{Date: "2026-11-27", Working: false})
	updated, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, calendar)
	must(t, err)
	replayed, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, parent.ID, templateID, applyInput)
	must(t, err)
	if !reflect.DeepEqual(applied, replayed) {
		t.Fatalf("calendar update changed an existing application receipt: %+v", replayed)
	}
	create := workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "新排期", TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{
		ID: templateID, AnchorDate: "2026-12-03", ScheduleDirection: "backward", ExpectedCalendarRevision: &forward.CalendarRevision,
	}}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "workday-calendar-idempotency")
	requireDomainError(t, err, http.StatusConflict, "stale_work_calendar_revision")
	projectRecords, err := repo.ProjectRecords(ctx, workItemActor(admin), project.ID)
	must(t, err)
	if len(projectRecords) != 5 {
		t.Fatalf("stale calendar left partial records: %d", len(projectRecords))
	}
	create.TaskTemplate.ExpectedCalendarRevision = &updated.Revision
	created, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "workday-calendar-idempotency")
	must(t, err)
	if created.TaskTemplateApplication == nil || len(created.TaskTemplateApplication.TaskIDs) != len(backward.Items) {
		t.Fatalf("creation did not apply the configured template: %+v", created)
	}
	worked, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, created.TaskTemplateApplication.TaskIDs[3])
	must(t, err)
	if worked.Schedule == nil || worked.Schedule.StartDate != "2026-11-26" || worked.Schedule.DueDate != "2026-11-28" {
		t.Fatalf("creation did not use the latest calendar: %+v", worked.Schedule)
	}
	create.TaskTemplate.ExpectedCalendarRevision = &forward.CalendarRevision
	receipt, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, create, "workday-calendar-idempotency")
	must(t, err)
	if receipt.ID != created.ID || !reflect.DeepEqual(receipt.TaskTemplateApplication, created.TaskTemplateApplication) {
		t.Fatalf("creation retry did not preserve application receipt: %+v", receipt)
	}

	snapshot, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(admin), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "计划模板"})
	must(t, err)
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "复制计划", SpaceID: project.SpaceID, TemplateID: snapshot.ID})
	must(t, err)
	copied, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(admin), clone.ID)
	must(t, err)
	if !reflect.DeepEqual(copied.Items, config.TaskTemplates) {
		t.Fatalf("project template copy lost baseline workdays: %+v", copied.Items)
	}

	archived, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "已归档计划"}, "")
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	_, err = repo.Planning.PreviewTaskTemplateSchedule(ctx, planningActor(admin), project.ID, archived.ID, templateID,
		planningbiz.TaskTemplateScheduleInput{AnchorDate: applyInput.AnchorDate, ScheduleDirection: applyInput.ScheduleDirection})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, archived.ID, templateID, applyInput)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}

func TestTaskTemplateDependencyScheduleExclusionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project := createTaskTemplateProject(t, repo, admin, "逐条配置工序排期", "software")
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	two, three := 2, 3
	config.TaskTemplates[0].Items = []configmodel.TaskTemplateItem{
		{ID: "build", TypeID: "task", Title: "实施", DurationWorkdays: &two},
		{ID: "docs", TypeID: "task", Title: "撰写文档", DurationWorkdays: &three,
			DependsOn: []string{"build"}, ScheduleExcludedPredecessorIDs: []string{"build"}},
		{ID: "test", TypeID: "task", Title: "测试", DependsOn: []string{"build"}},
	}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	templateID := config.TaskTemplates[0].ID
	create := func(title string, options *workitemmodel.CreateRecordTaskTemplateInput, key string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement", Title: title, TaskTemplate: options,
		}, key)
		must(t, err)
		return record
	}
	parent := create("手动套用任务模板", nil, "")
	pending := create("待套用任务模板", nil, "")
	preview := func(parentID, anchor, direction string) planningbiz.TaskTemplateSchedulePreview {
		t.Helper()
		result, err := repo.Planning.PreviewTaskTemplateSchedule(ctx, planningActor(admin), project.ID, parentID, templateID,
			planningbiz.TaskTemplateScheduleInput{AnchorDate: anchor, ScheduleDirection: direction})
		must(t, err)
		return result
	}
	assertDates := func(items []planning.TaskTemplateScheduleItem, expected [][2]string) {
		t.Helper()
		dates := make([][2]string, 0, len(items))
		for _, item := range items {
			dates = append(dates, [2]string{item.Schedule.StartDate, item.Schedule.DueDate})
		}
		if !reflect.DeepEqual(dates, expected) {
			t.Fatalf("task dates = %v, want %v", dates, expected)
		}
	}
	forward := preview(parent.ID, "2026-12-07", "forward")
	assertDates(forward.Items, [][2]string{
		{"2026-12-07", "2026-12-08"}, {"2026-12-07", "2026-12-09"}, {"2026-12-09", "2026-12-09"},
	})
	backward := preview(parent.ID, "2026-12-11", "backward")
	assertDates(backward.Items, [][2]string{
		{"2026-12-09", "2026-12-10"}, {"2026-12-09", "2026-12-11"}, {"2026-12-11", "2026-12-11"},
	})
	input := planningbiz.ApplyTaskTemplateInput{AnchorDate: "2026-12-07", ScheduleDirection: "forward",
		ExpectedConfigRevision: &forward.ConfigRevision, ExpectedCalendarRevision: &forward.CalendarRevision}
	applied, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, parent.ID, templateID, input)
	must(t, err)
	assertGenerated := func(rootID string, ids []string, items []planning.TaskTemplateScheduleItem) {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, rootID)
		must(t, err)
		rows := make(map[string]planningbiz.RecordPlanRow, len(plan.Rows))
		for _, row := range plan.Rows {
			rows[row.RecordID] = row
		}
		if len(ids) != len(items) {
			t.Fatalf("generated %d items, want %d", len(ids), len(items))
		}
		for i, id := range ids {
			row := rows[id]
			if !reflect.DeepEqual(row.Schedule, &items[i].Schedule) {
				t.Fatalf("task %s dates = %+v, want %+v", id, row.Schedule, items[i].Schedule)
			}
			if i == 0 {
				continue
			}
			linked := i == 2
			expected := []planningbiz.TaskDependency{{PredecessorID: ids[0], Kind: "finish_to_start", ScheduleLinked: &linked}}
			if !reflect.DeepEqual(row.TaskDependencies, expected) {
				t.Fatalf("task %s dependencies = %+v, want %+v", id, row.TaskDependencies, expected)
			}
		}
	}
	manualIDs := make([]string, 0, len(applied.Items))
	for _, item := range applied.Items {
		manualIDs = append(manualIDs, item.ID)
	}
	assertGenerated(parent.ID, manualIDs, forward.Items)
	createOptions := &workitemmodel.CreateRecordTaskTemplateInput{ID: templateID, AnchorDate: "2026-12-11",
		ScheduleDirection: "backward", ExpectedCalendarRevision: &backward.CalendarRevision}
	created := create("创建时套用任务模板", createOptions, "exclude-template-dependencies")
	if created.TaskTemplateApplication == nil {
		t.Fatal("creation did not apply the task template")
	}
	assertGenerated(created.ID, created.TaskTemplateApplication.TaskIDs, backward.Items)

	config.TaskTemplates[0].Items[1].ScheduleExcludedPredecessorIDs = nil
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	_, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, pending.ID, templateID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	replayed, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, parent.ID, templateID, input)
	must(t, err)
	if !reflect.DeepEqual(replayed, applied) {
		t.Fatalf("publishing new settings changed the original manual receipt: %+v", replayed)
	}
	recreated := create("创建时套用任务模板", createOptions, "exclude-template-dependencies")
	if recreated.ID != created.ID || !reflect.DeepEqual(recreated.TaskTemplateApplication, created.TaskTemplateApplication) {
		t.Fatalf("publishing new settings changed the original creation receipt: %+v", recreated)
	}
	assertGenerated(parent.ID, manualIDs, forward.Items)
	assertGenerated(created.ID, created.TaskTemplateApplication.TaskIDs, backward.Items)
	assertDates(preview(pending.ID, input.AnchorDate, input.ScheduleDirection).Items, [][2]string{
		{"2026-12-07", "2026-12-08"}, {"2026-12-09", "2026-12-11"}, {"2026-12-09", "2026-12-09"},
	})

	docs := applied.Items[1]
	started, done := "in_progress", "done"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, docs.ID, workitemtx.UpdateRecordTxInput{Revision: docs.Revision, Status: &started})
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	build := applied.Items[0]
	build, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, build.ID, workitemtx.UpdateRecordTxInput{Revision: build.Revision, Status: &started})
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, build.ID, workitemtx.UpdateRecordTxInput{Revision: build.Revision, Status: &done})
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, docs.ID, workitemtx.UpdateRecordTxInput{Revision: docs.Revision, Status: &started})
	must(t, err)
}
