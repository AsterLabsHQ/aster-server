package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld"
)

func TestProjectScheduleQueriesUseDisplayColumnsAndAuthorizedNodeFiltersOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	viewsReader := newTestViewsReader(t, db, repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "保存视图甘特排期")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, viewer.MemberID, "member")
	must(t, err)
	config := nodeFlowConfiguration()
	nodes := config.Workflows[0].NodeFlow.Nodes
	nodes[0].ScheduleRequired = true
	nodes[1].ScheduleRequired = true
	config.Fields = append(config.Fields,
		store.ProjectField{ID: "dates", Key: "dates", Name: "整体排期", Kind: "date_range"},
		store.ProjectField{ID: "effort", Key: "effort", Name: "整体估算", Kind: "number"},
	)
	config.Types[0].FieldBindings = append(config.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "dates"}, store.ProjectFieldBinding{FieldID: "effort", ReadRoleIDs: []string{"lead"}},
	)
	config.Types[0].OverallSchedule = &store.WorkItemOverallSchedule{
		DateRangeFieldID: "dates", EstimateFieldID: "effort", RoleIDs: []string{"lead"},
	}
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "plain", Key: "plain", Name: "无整体排期类型"},
		store.ProjectWorkItemType{ID: "step", Key: "step", Name: "执行任务", IsTask: true},
	)
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "甘特排期视图", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	const first, last = "2026-12-07", "2026-12-11"
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		Title: "交付工作项", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}},
		Values: map[string]json.RawMessage{
			"extended": json.RawMessage("true"),
			"dates":    json.RawMessage(`{"startDate":"2026-12-06","endDate":"2026-12-10"}`),
			"effort":   json.RawMessage("90"),
		},
	}, "")
	must(t, err)
	plain, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: "仅工作项行", TypeID: "plain"}, "")
	must(t, err)
	estimate := 45
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanInput{
		RecordRevision:   planRootRevisionFixture(t, repo, admin, project.ID, root.ID),
		SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID),
		RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{
			{NodeID: "intake", Schedule: store.Schedule{DueDate: first}},
			{NodeID: "build", Schedule: store.Schedule{EstimateMinutes: &estimate}},
			{NodeID: "verify", Schedule: store.Schedule{StartDate: "2026-12-14", DueDate: "2026-12-15"}},
		}},
	})
	must(t, err)
	task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		Title: "窗口内任务", TypeID: "step", OwnerID: root.ID,
		AssigneeIDs: []string{admin.MemberID}, Schedule: &store.Schedule{StartDate: first, DueDate: last},
	}, "")
	must(t, err)

	active, disabled := true, false
	normalColumns, scheduleColumns := []string{"extended"}, []string{"dates"}
	createView := func(name, typeID string, nodeFilter *store.ProjectViewScheduleNodeFilter, showTasks bool) store.SavedView {
		t.Helper()
		view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
			Name: name, Visibility: "private", Mode: "list", TypeID: typeID, Columns: &normalColumns,
			Schedule: &store.ProjectViewScheduleSettings{Columns: &scheduleColumns, NodeFilter: nodeFilter, ShowTasks: showTasks},
		})
		must(t, err)
		return view
	}
	query := func(view store.SavedView) testSchedulePage {
		t.Helper()
		page, err := viewsReader.QueryProjectViewSchedule(ctx, admin, project.ID, view.ID, testScheduleQuery{
			StartDate: first, EndDate: last,
		})
		must(t, err)
		return page
	}
	filtered := createView("仅显示已排期的受理节点", "delivery", &store.ProjectViewScheduleNodeFilter{
		ScheduleRequired: &active, Name: "受理", Statuses: []string{"active"}, AssigneeIDs: []string{admin.MemberID}, Scheduled: &active,
	}, true)
	page := query(filtered)
	if len(page.Rows) != 1 || page.Rows[0].Record.ID != root.ID {
		t.Fatalf("unexpected saved view rows: %#v", page.Rows)
	}
	if page.Rows[0].Record.Values["extended"] != nil || page.Rows[0].Record.Values["dates"] == nil {
		t.Fatalf("schedule columns do not replace ordinary display columns: %#v", page.Rows[0].Record.Values)
	}
	if len(page.Bars) != 3 {
		t.Fatalf("want overall date, one node and one task: %#v", page.Bars)
	}
	kinds := make(map[string]int, len(page.Bars))
	for _, bar := range page.Bars {
		kinds[bar.Kind]++
		switch bar.Kind {
		case "work_item":
			if bar.RecordID != root.ID || bar.DateRangeFieldID != "dates" || bar.StartDate != "2026-12-06" || bar.EndDate != "2026-12-10" {
				t.Fatalf("overall bar lost its configured field or original dates: %#v", bar)
			}
		case "node":
			if bar.NodeID != "intake" || bar.PlanRootID != root.ID || bar.StartDate != "" || bar.EndDate != first {
				t.Fatalf("one-sided node date was not preserved: %#v", bar)
			}
		case "task":
			if bar.RecordID != task.ID || bar.PlanRootID != root.ID || bar.StartDate != first || bar.EndDate != last {
				t.Fatalf("task bar lost its plan root or dates: %#v", bar)
			}
		default:
			t.Fatalf("unexpected bar kind: %#v", bar)
		}
	}

	for _, kind := range []string{"work_item", "node", "task"} {
		if kinds[kind] != 1 {
			t.Fatalf("expected one bar per kind, got %v", kinds)
		}
	}
	shared, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "可读整体日期与受限估算", Visibility: "shared", CriteriaAudience: "view_readers", Mode: "list", TypeID: "delivery",
		Schedule: &store.ProjectViewScheduleSettings{Columns: &scheduleColumns},
	})
	must(t, err)
	viewerPage, err := viewsReader.QueryProjectViewSchedule(ctx, viewer, project.ID, shared.ID, testScheduleQuery{StartDate: first, EndDate: last})
	must(t, err)
	viewerOverall := slices.IndexFunc(viewerPage.Bars, func(bar testScheduleBar) bool { return bar.Kind == "work_item" })
	if viewerOverall < 0 || viewerPage.Bars[viewerOverall].DateRangeFieldID != "dates" || viewerPage.Bars[viewerOverall].EstimateMinutes != nil {
		t.Fatalf("the overall bar should use the readable dates regardless of estimate access: %#v", viewerPage.Bars)
	}

	wide := query(createView("只返回窗口内日期或已存的估算", "delivery", nil, false))
	if i := slices.IndexFunc(wide.Bars, func(bar testScheduleBar) bool { return bar.NodeID == "verify" }); i >= 0 {
		t.Fatalf("out-of-window bar was returned: %#v", wide.Bars[i])
	}

	unscheduled := query(createView("带预计工时但尚未排期", "delivery", &store.ProjectViewScheduleNodeFilter{
		ScheduleRequired: &active, Name: "实施", Scheduled: &disabled,
	}, false))
	if len(unscheduled.Bars) != 2 {
		t.Fatalf("want overall bar and estimate-only node, with tasks hidden: %#v", unscheduled.Bars)
	}
	i := slices.IndexFunc(unscheduled.Bars, func(bar testScheduleBar) bool { return bar.Kind == "node" })
	if i < 0 {
		t.Fatal("estimate-only node was omitted")
	}
	build := unscheduled.Bars[i]
	if build.NodeID != "build" || build.StartDate != "" || build.EndDate != "" || build.EstimateMinutes == nil || *build.EstimateMinutes != estimate {
		t.Fatalf("estimate-only node was treated as scheduled: %#v", build)
	}

	plainColumns := []string{"__status"}
	plainView, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "无排期类型列表", Visibility: "private", Mode: "list", TypeID: "plain",
		Schedule: &store.ProjectViewScheduleSettings{Columns: &plainColumns},
	})
	must(t, err)
	plainPage := query(plainView)
	if len(plainPage.Rows) != 1 || plainPage.Rows[0].Record.ID != plain.ID || len(plainPage.Bars) != 0 {
		t.Fatalf("unscheduled type should have a row without a bar: %#v", plainPage)
	}

	for _, dates := range [][2]string{{"", first}, {"2026-2-01", first}, {last, first}, {first, "2027-12-08"}} {
		_, err := viewsReader.QueryProjectViewSchedule(ctx, admin, project.ID, filtered.ID, testScheduleQuery{
			StartDate: dates[0], EndDate: dates[1],
		})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_schedule_window")
	}
	_, err = viewsReader.QueryProjectViewSchedule(ctx, admin, project.ID, filtered.ID, testScheduleQuery{
		StartDate: first, EndDate: "2027-12-07",
	})
	must(t, err)
	second, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		Title: "A 排期窗口续页", TypeID: "delivery", RoleAssignments: map[string][]string{"lead": {admin.MemberID}},
	}, "")
	must(t, err)
	input := testScheduleQuery{RecordTreeQuery: store.RecordTreeQuery{Limit: 1}, StartDate: first, EndDate: last}
	firstPage, err := viewsReader.QueryProjectViewSchedule(ctx, admin, project.ID, filtered.ID, input)
	must(t, err)
	if len(firstPage.Rows) != 1 || firstPage.Rows[0].Record.ID != second.ID || firstPage.NextCursor == "" {
		t.Fatalf("expected the first sorted row and a next cursor: %#v", firstPage)
	}
	input.Cursor = firstPage.NextCursor
	nextPage, err := viewsReader.QueryProjectViewSchedule(ctx, admin, project.ID, filtered.ID, input)
	must(t, err)
	if len(nextPage.Rows) != 1 || nextPage.Rows[0].Record.ID != root.ID || nextPage.NextCursor != "" {
		t.Fatalf("expected the next row under the same time window: %#v", nextPage)
	}
	input.EndDate = "2026-12-12"
	_, err = viewsReader.QueryProjectViewSchedule(ctx, admin, project.ID, filtered.ID, input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
}

func TestProjectScheduleTaskWithHiddenOwnerUsesVisiblePlanCoordinatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "任务排期所属范围")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, viewer.MemberID, "member")
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{
			{ID: "private-owner", Key: "private-owner", Name: "受限父项", Visibility: "participants"},
			{ID: "private-step", Key: "private-step", Name: "受限任务", IsTask: true, Visibility: "participants"},
			{ID: "parent-step", Key: "parent-step", Name: "公开父任务", IsTask: true},
			{ID: "step", Key: "step", Name: "公开任务", IsTask: true},
		},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "可读任务排期", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	owner, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: "隐去的计划", TypeID: "private-owner"}, "")
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, viewer, project.ID, owner.ID)
	requireStatus(t, err, http.StatusNotFound)
	task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		Title: "有日期的任务", TypeID: "step", Schedule: &store.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08"},
	}, "")
	must(t, err)
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "任务排期列表", Visibility: "shared", CriteriaAudience: "view_readers", Mode: "list", TypeID: "step",
		Schedule: &store.ProjectViewScheduleSettings{ShowTasks: true, ShowDependencies: true},
	})
	must(t, err)
	viewsReader := newTestViewsReader(t, db, repo)
	read := func(planRootID, parentID string) []testworld.Response {
		t.Helper()
		page, err := viewsReader.QueryProjectViewSchedule(ctx, viewer, project.ID, view.ID, testScheduleQuery{
			StartDate: "2026-12-07", EndDate: "2026-12-11",
		})
		must(t, err)
		if len(page.Rows) != 1 || len(page.Bars) != 1 || page.Bars[0].Kind != "task" ||
			page.Bars[0].RecordID != task.ID || page.Bars[0].PlanRootID != planRootID || page.Bars[0].ParentID != parentID ||
			len(page.CriticalPaths) != 1 || page.CriticalPaths[0].PlanRootID != planRootID {
			t.Fatalf("expected a readable task with its local plan coordinates: %#v", page)
		}
		payload, err := json.Marshal(page)
		must(t, err)
		return []testworld.Response{{Status: http.StatusOK, ContentType: "application/json", Body: payload}}
	}
	baseline := read(task.ID, "")
	_, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		Title: "可见任务下的受限任务", TypeID: "private-step", OwnerID: task.ID,
		Schedule: &store.Schedule{StartDate: "2026-12-09", DueDate: "2026-12-10"},
	}, "")
	must(t, err)
	must(t, testworld.Equal(baseline, read(task.ID, "")))

	// Keep the visible task fixed and change only its link to an unreadable owner.
	_, err = db.ExecContext(ctx, `UPDATE tasks SET owner_id=$4 WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		admin.TenantID, project.ID, task.ID, owner.ID)
	must(t, err)
	must(t, testworld.Equal(baseline, read(task.ID, "")))

	visibleParent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		Title: "可读的中间父任务", TypeID: "parent-step",
	}, "")
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE tasks SET owner_id=$4 WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		admin.TenantID, project.ID, task.ID, visibleParent.ID)
	must(t, err)
	visibleChain := read(visibleParent.ID, visibleParent.ID)
	_, err = db.ExecContext(ctx, `UPDATE tasks SET owner_id=$4 WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		admin.TenantID, project.ID, visibleParent.ID, owner.ID)
	must(t, err)
	must(t, testworld.Equal(visibleChain, read(visibleParent.ID, visibleParent.ID)))
}
