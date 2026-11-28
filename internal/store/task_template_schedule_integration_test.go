package store_test

import (
	"database/sql"
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
)

func TestTaskTemplateBaselinePinOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "基准工期", TemplateID: "software"})
	must(t, err)
	config, err := repo.Config(ctx, admin, project.ID)
	must(t, err)
	durationV1, durationV2 := 2, 4
	config.TaskTemplates[0].DefaultOnCreate = false
	config.TaskTemplates[0].Items = []store.TaskTemplateItem{
		{ID: "build", TypeID: "task", Title: "实施", DurationWorkdays: &durationV1},
		{ID: "document", TypeID: "task", Title: "文档"},
	}
	config, err = repo.PublishConfig(ctx, admin, project.ID, config)
	must(t, err)
	create := func(input store.CreateRecordInput) store.Record {
		t.Helper()
		record, err := repo.CreateRecord(ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	manualParent := create(store.CreateRecordInput{TypeID: "requirement", Title: "手动套用"})
	if manualParent.TaskTemplateApplication != nil {
		t.Fatalf("parent should not apply a template automatically: %+v", manualParent)
	}
	manualChild := create(store.CreateRecordInput{TypeID: "task", Title: "实施", OwnerID: manualParent.ID})
	applied, err := repo.ApplyTaskTemplate(ctx, admin, project.ID, manualParent.ID, config.TaskTemplates[0].ID, store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(applied.Items) != 2 || applied.Items[0].Schedule != nil || applied.Items[0].Revision != 1 {
		t.Fatalf("pinning a baseline should leave dates and task revision unchanged: %+v", applied)
	}
	oldTask, unsetTask := applied.Items[0], applied.Items[1]

	config.TaskTemplates[0].Items[0].DurationWorkdays = &durationV2
	config.TaskTemplates[0].DefaultOnCreate = true
	config, err = repo.PublishConfig(ctx, admin, project.ID, config)
	must(t, err)
	next := create(store.CreateRecordInput{TypeID: "requirement", Title: "默认套用"})
	if next.TaskTemplateApplication == nil || len(next.TaskTemplateApplication.TaskIDs) != 2 {
		t.Fatalf("creation did not apply task template: %+v", next)
	}
	newTaskID := next.TaskTemplateApplication.TaskIDs[0]
	newTask, err := repo.Record(ctx, admin, project.ID, newTaskID)
	must(t, err)
	if newTask.Schedule != nil || newTask.Revision != 1 {
		t.Fatalf("default application added a schedule or a revision: %+v", newTask)
	}
	retry, err := repo.ApplyTaskTemplate(ctx, admin, project.ID, manualParent.ID, config.TaskTemplates[0].ID, store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(retry.Items) != 2 || retry.Items[0].ID != oldTask.ID {
		t.Fatalf("replay did not retain original tasks: %+v", retry)
	}

	title := "新版配置发布后修改的标题"
	updated, err := repo.UpdateRecord(ctx, admin, project.ID, oldTask.ID, store.UpdateRecordInput{Revision: oldTask.Revision, Title: &title})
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

	after, err := repo.Record(ctx, admin, project.ID, oldTask.ID)
	must(t, err)
	if !reflect.DeepEqual(updated, after) {
		t.Fatalf("reloading the original work item changed it: before=%+v after=%+v", updated, after)
	}
}

func TestHistoricalTaskTemplateBaselineMigrationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openHistoricalModelTestDB(t, ctx, "065_")
	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id,name) VALUES ('tenant','历史组织');
		INSERT INTO spaces (tenant_id,id,name) VALUES ('tenant','space','历史空间');
		INSERT INTO projects (tenant_id,id,space_id,name) VALUES ('tenant','project','space','历史项目');
		INSERT INTO project_config_revisions (tenant_id,project_id,revision,snapshot) VALUES
			('tenant','project',1,'{"taskTemplates":[{"id":"template","items":[{"title":"实施","typeId":"task","durationWorkdays":2},{"title":"文档","typeId":"task"}]}]}'),
			('tenant','project',2,'{"taskTemplates":[{"id":"template","items":[{"title":"实施","typeId":"task","durationWorkdays":4},{"title":"文档","typeId":"task"}]}]}');
		UPDATE projects SET current_config_revision=2 WHERE (tenant_id,id)=('tenant','project');
		INSERT INTO entity_types (tenant_id,project_id,id,key,name,is_task) VALUES
			('tenant','project','work','work','事项',false),('tenant','project','task','task','任务',true);
		INSERT INTO records (tenant_id,project_id,id,type_id,title,config_revision,revision) VALUES
			('tenant','project','root-old','work','旧事项',1,1),('tenant','project','root-new','work','新事项',2,1),
			('tenant','project','old-child','task','已改名',1,2),('tenant','project','old-no-baseline','task','文档',1,1),
			('tenant','project','new-child','task','实施',2,1),('tenant','project','new-no-baseline','task','文档',2,1),
			('tenant','project','manual','task','实施',1,1);
		INSERT INTO tasks (tenant_id,project_id,id,owner_id) VALUES
			('tenant','project','old-child','root-old'),('tenant','project','old-no-baseline','root-old'),
			('tenant','project','new-child','root-new'),('tenant','project','new-no-baseline','root-new'),
			('tenant','project','manual','root-old');
		INSERT INTO task_template_applications (tenant_id,project_id,parent_id,template_id,id,config_revision,request_hash,response) VALUES
			('tenant','project','root-old','template','first',1,decode(repeat('00',32),'hex'),
				'{"items":[{"id":"old-child","title":"实施","typeId":"task","ownerId":"root-old"},{"id":"old-no-baseline","title":"文档","typeId":"task","ownerId":"root-old"}]}'),
			('tenant','project','root-new','template','second',2,decode(repeat('01',32),'hex'),
				'{"items":[{"id":"new-child","title":"实施","typeId":"task","ownerId":"root-new"},{"id":"new-no-baseline","title":"文档","typeId":"task","ownerId":"root-new"}]}')`)
	must(t, err)
	snapshot := func() string {
		t.Helper()
		var rows string
		must(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id)::text FROM records r
			WHERE (r.tenant_id,r.project_id)=('tenant','project')`).Scan(&rows))
		return rows
	}
	before := snapshot()
	applyHistoricalModelMigrations(t, ctx, db, "065_", "066_")
	for _, check := range []struct {
		id       string
		baseline sql.NullInt64
	}{
		{"old-child", sql.NullInt64{Int64: 2, Valid: true}},
		{"new-child", sql.NullInt64{Int64: 4, Valid: true}},
		{"old-no-baseline", sql.NullInt64{}},
		{"new-no-baseline", sql.NullInt64{}},
		{"manual", sql.NullInt64{}},
	} {
		var actual sql.NullInt64
		must(t, db.QueryRowContext(ctx, `SELECT base_duration_workdays FROM tasks
			WHERE (tenant_id,project_id,id)=('tenant','project',$1)`, check.id).Scan(&actual))
		if actual != check.baseline {
			t.Fatalf("backfilled task %s baseline = %+v, want %+v", check.id, actual, check.baseline)
		}
	}
	if after := snapshot(); after != before {
		t.Fatal("backfill changed original work items")
	}
}

func TestTaskTemplateWorkdayScheduleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "workday-schedule"}
	inputCalendar := store.TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []store.WorkCalendarRule{
		{Date: "2026-11-28", Working: true},
		{Date: "2026-11-30", Working: false},
	}}
	calendar, err := repo.UpdateTenantWorkCalendar(ctx, admin, inputCalendar)
	must(t, err)

	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "工作日排期", TemplateID: "software"})
	must(t, err)
	config, err := repo.Config(ctx, admin, project.ID)
	must(t, err)
	duration, estimate := 2, 17
	config.TaskTemplates[0].Items = []store.TaskTemplateItem{
		{ID: "ship", TypeID: "task", Title: "发布", DependsOn: []string{"test", "docs"}},
		{ID: "test", TypeID: "task", Title: "验证", DurationWorkdays: &duration, DependsOn: []string{"build"}},
		{ID: "docs", TypeID: "task", Title: "文档", DependsOn: []string{"build"}},
		{ID: "build", TypeID: "task", Title: "开发", DurationWorkdays: &duration, EstimateMinutes: &estimate},
	}
	config, err = repo.PublishConfig(ctx, admin, project.ID, config)
	must(t, err)
	templateID := config.TaskTemplates[0].ID
	parent, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "研发计划"}, "")
	must(t, err)
	preview := func(actor store.Principal, date, direction string) (store.TaskTemplateSchedulePreview, error) {
		return repo.PreviewTaskTemplateSchedule(ctx, actor, project.ID, parent.ID, templateID,
			store.TaskTemplateScheduleInput{AnchorDate: date, ScheduleDirection: direction})
	}
	assertDates := func(result store.TaskTemplateSchedulePreview, expected [][3]string) {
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
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = repo.SetProjectMember(ctx, admin, project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = preview(viewer, "2026-11-27", "forward")
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")

	applyInput := store.ApplyTaskTemplateInput{AnchorDate: "2026-11-27", ScheduleDirection: "forward",
		ExpectedCalendarRevision: &forward.CalendarRevision, ExpectedConfigRevision: &forward.ConfigRevision}
	applied, err := repo.ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, templateID, applyInput)
	must(t, err)
	if applied.CalendarRevision == nil || *applied.CalendarRevision != calendar.Revision || len(applied.Items) != len(forward.Items) {
		t.Fatalf("application did not record the exact preview calendar: %+v", applied)
	}
	for i, item := range applied.Items {
		if !reflect.DeepEqual(item.Schedule, &forward.Items[i].Schedule) {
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

	calendar.Rules = append(calendar.Rules, store.WorkCalendarRule{Date: "2026-11-27", Working: false})
	updated, err := repo.UpdateTenantWorkCalendar(ctx, admin, calendar)
	must(t, err)
	replayed, err := repo.ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, templateID, applyInput)
	must(t, err)
	if !reflect.DeepEqual(applied, replayed) {
		t.Fatalf("calendar update changed an existing application receipt: %+v", replayed)
	}
	create := store.CreateRecordInput{TypeID: "requirement", Title: "新排期", TaskTemplate: &store.CreateRecordTaskTemplateInput{
		ID: templateID, AnchorDate: "2026-12-03", ScheduleDirection: "backward", ExpectedCalendarRevision: &forward.CalendarRevision,
	}}
	_, err = repo.CreateRecord(ctx, admin, project.ID, create, "workday-calendar-idempotency")
	requireDomainError(t, err, http.StatusConflict, "stale_work_calendar_revision")
	workspace, err := repo.Workspace(ctx, admin, project.ID)
	must(t, err)
	if len(workspace.Records) != 5 {
		t.Fatalf("stale calendar left partial records: %d", len(workspace.Records))
	}
	create.TaskTemplate.ExpectedCalendarRevision = &updated.Revision
	created, err := repo.CreateRecord(ctx, admin, project.ID, create, "workday-calendar-idempotency")
	must(t, err)
	if created.TaskTemplateApplication == nil || len(created.TaskTemplateApplication.TaskIDs) != len(backward.Items) {
		t.Fatalf("creation did not apply the configured template: %+v", created)
	}
	worked, err := repo.Record(ctx, admin, project.ID, created.TaskTemplateApplication.TaskIDs[3])
	must(t, err)
	if worked.Schedule == nil || worked.Schedule.StartDate != "2026-11-26" || worked.Schedule.DueDate != "2026-11-28" {
		t.Fatalf("creation did not use the latest calendar: %+v", worked.Schedule)
	}
	create.TaskTemplate.ExpectedCalendarRevision = &forward.CalendarRevision
	receipt, err := repo.CreateRecord(ctx, admin, project.ID, create, "workday-calendar-idempotency")
	must(t, err)
	if receipt.ID != created.ID || !reflect.DeepEqual(receipt.TaskTemplateApplication, created.TaskTemplateApplication) {
		t.Fatalf("creation retry did not preserve application receipt: %+v", receipt)
	}

	snapshot, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{ProjectID: project.ID, Name: "计划模板"})
	must(t, err)
	clone, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "复制计划", TemplateID: snapshot.ID})
	must(t, err)
	copied, err := repo.TaskTemplateCatalog(ctx, admin, clone.ID)
	must(t, err)
	if !reflect.DeepEqual(copied.Items, config.TaskTemplates) {
		t.Fatalf("project template copy lost baseline workdays: %+v", copied.Items)
	}

	archived, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "已归档计划"}, "")
	must(t, err)
	_, err = repo.SetRecordArchived(ctx, admin, project.ID, archived.ID, archived.Revision, true)
	must(t, err)
	_, err = repo.PreviewTaskTemplateSchedule(ctx, admin, project.ID, archived.ID, templateID,
		store.TaskTemplateScheduleInput{AnchorDate: applyInput.AnchorDate, ScheduleDirection: applyInput.ScheduleDirection})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = repo.ApplyTaskTemplate(ctx, admin, project.ID, archived.ID, templateID, applyInput)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}

func TestTaskTemplateDependencyScheduleExclusionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "逐条配置工序排期", TemplateID: "software"})
	must(t, err)
	config, err := repo.Config(ctx, admin, project.ID)
	must(t, err)
	two, three := 2, 3
	config.TaskTemplates[0].Items = []store.TaskTemplateItem{
		{ID: "build", TypeID: "task", Title: "实施", DurationWorkdays: &two},
		{ID: "docs", TypeID: "task", Title: "撰写文档", DurationWorkdays: &three,
			DependsOn: []string{"build"}, ScheduleExcludedPredecessorIDs: []string{"build"}},
		{ID: "test", TypeID: "task", Title: "测试", DependsOn: []string{"build"}},
	}
	config, err = repo.PublishConfig(ctx, admin, project.ID, config)
	must(t, err)
	templateID := config.TaskTemplates[0].ID
	create := func(title string, options *store.CreateRecordTaskTemplateInput, key string) store.Record {
		t.Helper()
		record, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "requirement", Title: title, TaskTemplate: options,
		}, key)
		must(t, err)
		return record
	}
	parent := create("手动套用任务模板", nil, "")
	pending := create("待套用任务模板", nil, "")
	preview := func(parentID, anchor, direction string) store.TaskTemplateSchedulePreview {
		t.Helper()
		result, err := repo.PreviewTaskTemplateSchedule(ctx, admin, project.ID, parentID, templateID,
			store.TaskTemplateScheduleInput{AnchorDate: anchor, ScheduleDirection: direction})
		must(t, err)
		return result
	}
	assertDates := func(items []store.TaskTemplateScheduleItem, expected [][2]string) {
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
	input := store.ApplyTaskTemplateInput{AnchorDate: "2026-12-07", ScheduleDirection: "forward",
		ExpectedConfigRevision: &forward.ConfigRevision, ExpectedCalendarRevision: &forward.CalendarRevision}
	applied, err := repo.ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, templateID, input)
	must(t, err)
	assertGenerated := func(rootID string, ids []string, items []store.TaskTemplateScheduleItem) {
		t.Helper()
		plan, err := repo.RecordPlan(ctx, admin, project.ID, rootID)
		must(t, err)
		rows := make(map[string]store.RecordPlanRow, len(plan.Rows))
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
			expected := []store.TaskDependency{{PredecessorID: ids[0], Kind: "finish_to_start", ScheduleLinked: &linked}}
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
	createOptions := &store.CreateRecordTaskTemplateInput{ID: templateID, AnchorDate: "2026-12-11",
		ScheduleDirection: "backward", ExpectedCalendarRevision: &backward.CalendarRevision}
	created := create("创建时套用任务模板", createOptions, "exclude-template-dependencies")
	if created.TaskTemplateApplication == nil {
		t.Fatal("creation did not apply the task template")
	}
	assertGenerated(created.ID, created.TaskTemplateApplication.TaskIDs, backward.Items)

	config.TaskTemplates[0].Items[1].ScheduleExcludedPredecessorIDs = nil
	_, err = repo.PublishConfig(ctx, admin, project.ID, config)
	must(t, err)
	_, err = repo.ApplyTaskTemplate(ctx, admin, project.ID, pending.ID, templateID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	replayed, err := repo.ApplyTaskTemplate(ctx, admin, project.ID, parent.ID, templateID, input)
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
	_, err = repo.UpdateRecord(ctx, admin, project.ID, docs.ID, store.UpdateRecordInput{Revision: docs.Revision, Status: &started})
	requireDomainError(t, err, http.StatusConflict, "task_predecessors_incomplete")
	build := applied.Items[0]
	build, err = repo.UpdateRecord(ctx, admin, project.ID, build.ID, store.UpdateRecordInput{Revision: build.Revision, Status: &started})
	must(t, err)
	_, err = repo.UpdateRecord(ctx, admin, project.ID, build.ID, store.UpdateRecordInput{Revision: build.Revision, Status: &done})
	must(t, err)
	_, err = repo.UpdateRecord(ctx, admin, project.ID, docs.ID, store.UpdateRecordInput{Revision: docs.Revision, Status: &started})
	must(t, err)
}
