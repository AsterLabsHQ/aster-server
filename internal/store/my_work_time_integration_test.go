package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestMyWorkTimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	author := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	baseline, err := store.PlanningForTest(repo).TenantWorkCalendar(ctx, author)
	must(t, err)
	if baseline.StandardDailyMinutes != 480 || baseline.Revision != 0 {
		t.Fatalf("calendar did not supply the legacy standard day: %+v", baseline)
	}
	const insertCalendar = `INSERT INTO tenant_work_calendar_revisions (tenant_id,revision,settings,actor_member_id,request_id)
		VALUES ($1,1,$2::jsonb,$3,'legacy-fixture')`
	_, err = db.ExecContext(ctx, insertCalendar, admin.TenantID,
		`{"workingWeekdays":[1,2,3,4,5],"rules":[],"standardDailyMinutes":0}`, admin.MemberID)
	if err == nil {
		t.Fatal("calendar storage accepted an explicit zero standard duration")
	}
	_, err = db.ExecContext(ctx, insertCalendar, admin.TenantID,
		`{"workingWeekdays":[1,2,3,4,5],"rules":[]}`, admin.MemberID)
	must(t, err)
	stored, err := store.PlanningForTest(repo).TenantWorkCalendar(ctx, author)
	must(t, err)
	if stored.StandardDailyMinutes != 480 || stored.Revision != 1 {
		t.Fatalf("stored legacy calendar lost the 480-minute fallback: %+v", stored)
	}
	calendar, err := store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{
		Revision: stored.Revision, WorkingWeekdays: []int{1, 2, 3, 4, 5}, StandardDailyMinutes: 420,
		Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-09", Working: false}, {Date: "2026-12-12", Working: true}},
	})
	must(t, err)
	if calendar.Revision != 2 || calendar.StandardDailyMinutes != 420 {
		t.Fatalf("calendar did not publish the standard duration: %+v", calendar)
	}
	olderClient := calendar
	olderClient.StandardDailyMinutes = 0
	unchanged, err := store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, olderClient)
	must(t, err)
	if unchanged.Revision != calendar.Revision || unchanged.StandardDailyMinutes != 420 {
		t.Fatalf("old client silently reset standard work time: %+v", unchanged)
	}

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "个人工时汇总")
	must(t, err)
	config := store.ProjectDefinition{Revision: 1, Types: []store.ProjectWorkItemType{
		{ID: "entry", Key: "entry", Name: "日常工作"},
		{ID: "private", Key: "private", Name: "限参与人工作", Visibility: "participants"},
	}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project := func(name string) store.Project {
		t.Helper()
		value, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), value.ID, author.MemberID, "editor")
		must(t, err)
		return value
	}
	first, second := project("研发一组"), project("研发二组")
	create := func(projectID, kind, title string, assignees ...string) store.Record {
		t.Helper()
		value, err := createRecordForTest(repo, ctx, admin, projectID, store.CreateRecordInput{TypeID: kind, Title: title, AssigneeIDs: assignees}, "")
		must(t, err)
		return value
	}
	firstItem := create(first.ID, "entry", "第一组事项")
	secondItem := create(second.ID, "entry", "第二组归档事项")
	private := create(first.ID, "private", "后来撤权的事项", author.MemberID)
	log := func(who store.Principal, projectID string, record store.Record, date string, minutes int, key string) planningfixture.WorkTimeEntry {
		t.Helper()
		value, err := store.PlanningForTest(repo).CreateWorkTimeEntry(ctx, who, projectID, record.ID, planningfixture.CreateWorkTimeEntryInput{
			WorkDate: date, Minutes: minutes, Description: "条目仅属于登记人",
		}, key)
		must(t, err)
		return value
	}
	const monday, sunday = "2026-12-07", "2026-12-13"
	wanted := make(map[string]struct{ title, project string })
	keep := func(entry planningfixture.WorkTimeEntry, record store.Record, project store.Project) {
		wanted[entry.ID] = struct{ title, project string }{record.Title, project.Name}
	}
	keep(log(author, first.ID, firstItem, monday, 120, "monday-first"), firstItem, first)
	keep(log(author, second.ID, secondItem, monday, 90, "monday-second"), secondItem, second)
	keep(log(author, first.ID, firstItem, "2026-12-09", 30, "holiday"), firstItem, first)
	keep(log(author, second.ID, secondItem, "2026-12-12", 60, "makeup-workday"), secondItem, second)
	keep(log(author, first.ID, firstItem, sunday, 120, "sunday"), firstItem, first)
	log(author, first.ID, private, monday, 999, "record-revoked")
	log(author, first.ID, firstItem, "2026-12-14", 500, "outside-period")
	log(admin, first.ID, firstItem, monday, 700, "someone-else")
	voided := log(author, first.ID, firstItem, monday, 800, "voided")
	_, err = store.PlanningForTest(repo).VoidWorkTimeEntry(ctx, author, first.ID, firstItem.ID, voided.ID, voided.Revision)
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, admin, first.ID, private.ID, store.UpdateRecordInput{Revision: private.Revision, AssigneeIDs: []string{}})
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, admin, second.ID, secondItem.ID, lifecycleFixtureRevision(t, repo, admin, second.ID, secondItem.ID), true)
	must(t, err)

	input := planningfixture.WorkTimeEntryListInput{StartDate: monday, EndDate: sunday, Limit: 1}
	overview := func(who store.Principal, input planningfixture.WorkTimeEntryListInput) planningfixture.MyWorkTimeOverview {
		t.Helper()
		value, err := store.PlanningForTest(repo).MyWorkTime(ctx, who, input)
		must(t, err)
		return value
	}
	value := overview(author, input)
	if value.CalendarRevision != calendar.Revision || value.StandardDailyMinutes != 420 || value.TotalActualMinutes != 420 ||
		value.TotalStandardMinutes != 2100 || value.EntryCount != 5 || value.SaturationPercent == nil || *value.SaturationPercent != "20" || len(value.Days) != 7 {
		t.Fatalf("unexpected cross-project time and saturation: %+v", value)
	}
	if day := value.Days[0]; day.WorkDate != monday || !day.Working || day.StandardMinutes != 420 || day.ActualMinutes != 210 ||
		day.EntryCount != 2 || day.SaturationPercent == nil || *day.SaturationPercent != "50" {
		t.Fatalf("workday did not aggregate both projects: %+v", day)
	}
	if day := value.Days[2]; day.Working || day.StandardMinutes != 0 || day.ActualMinutes != 30 || day.SaturationPercent != nil {
		t.Fatalf("holiday unexpectedly had capacity or lost overtime: %+v", day)
	}
	if day := value.Days[5]; !day.Working || day.StandardMinutes != 420 || day.ActualMinutes != 60 {
		t.Fatalf("adjusted working Saturday did not receive capacity: %+v", day)
	}
	if day := value.Days[1]; day.ActualMinutes != 0 || day.EntryCount != 0 || day.SaturationPercent == nil || *day.SaturationPercent != "0" {
		t.Fatalf("empty working day was not represented as zero saturation: %+v", day)
	}
	unchangedTotals := value.TotalActualMinutes
	firstCursor := value.NextCursor
	for range 5 {
		if len(value.Items) != 1 || value.TotalActualMinutes != unchangedTotals {
			t.Fatalf("pagination changed the overall totals or page size: %+v", value)
		}
		entry := value.Items[0]
		want, exists := wanted[entry.ID]
		if !exists || entry.MemberID != author.MemberID || entry.ProjectName != want.project || entry.RecordTitle != want.title {
			t.Fatalf("foreign or duplicate entry appeared in the personal overview: %+v", entry)
		}
		delete(wanted, entry.ID)
		if value.NextCursor == "" {
			break
		}
		input.Cursor = value.NextCursor
		value = overview(author, input)
	}
	if len(wanted) != 0 || value.NextCursor != "" {
		t.Fatalf("page sequence did not return all five readable entries: %+v", wanted)
	}
	input.Cursor = firstCursor
	_, err = store.PlanningForTest(repo).MyWorkTime(ctx, admin, input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	input.Cursor = ""
	other := overview(admin, input)
	if len(other.Items) != 1 || other.TotalActualMinutes != 700 || other.EntryCount != 1 {
		t.Fatalf("project administrator saw another member's ledger: %+v", other)
	}
	_, err = store.PlanningForTest(repo).MyWorkTime(ctx, author, planningfixture.WorkTimeEntryListInput{StartDate: "2025-01-01", EndDate: "2026-01-02"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_my_work_time_range")
	_, err = store.PlanningForTest(repo).MyWorkTime(ctx, store.Principal{TenantID: admin.TenantID, AppID: "app-test"}, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	weekend := overview(author, planningfixture.WorkTimeEntryListInput{StartDate: sunday, EndDate: sunday})
	if weekend.TotalStandardMinutes != 0 || weekend.TotalActualMinutes != 120 || weekend.SaturationPercent != nil {
		t.Fatalf("saturation was defined with no standard minutes: %+v", weekend)
	}

	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), first.ID, author.MemberID, "viewer")
	must(t, err)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), second.ID, author.MemberID))
	reduced := overview(author, input)
	if reduced.EntryCount != 3 || reduced.TotalActualMinutes != 270 || reduced.TotalStandardMinutes != 2100 {
		t.Fatalf("updated authorization did not control both aggregates and entries: %+v", reduced)
	}
	calendar.StandardDailyMinutes = 540
	calendar, err = store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, calendar)
	must(t, err)
	updated := overview(author, input)
	if updated.CalendarRevision != calendar.Revision || updated.TotalStandardMinutes != 2700 || updated.StandardDailyMinutes != 540 ||
		updated.SaturationPercent == nil || *updated.SaturationPercent != "10" {
		t.Fatalf("new calendar revision did not affect the overview: %+v", updated)
	}
	_, err = store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, olderClient)
	requireDomainError(t, err, http.StatusConflict, "stale_work_calendar_revision")
}
