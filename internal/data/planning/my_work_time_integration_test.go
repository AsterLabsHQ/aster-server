package planning_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestMyWorkTimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	author := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	baseline, err := repo.Planning.TenantWorkCalendar(ctx, testSubject(author))
	must(t, err)
	if baseline.StandardDailyMinutes != 480 || baseline.Revision != 0 {
		t.Fatalf("calendar did not supply the default standard day: %+v", baseline)
	}
	const insertCalendar = `INSERT INTO tenant_work_calendar_revisions (tenant_id,revision,settings,actor_member_id,request_id)
		VALUES ($1,1,$2::jsonb,$3,'calendar-fixture')`
	_, err = db.ExecContext(ctx, insertCalendar, admin.TenantID,
		`{"workingWeekdays":[1,2,3,4,5],"rules":[],"standardDailyMinutes":0}`, admin.MemberID)
	if err == nil {
		t.Fatal("calendar storage accepted an explicit zero standard duration")
	}
	_, err = db.ExecContext(ctx, insertCalendar, admin.TenantID,
		`{"workingWeekdays":[1,2,3,4,5],"rules":[]}`, admin.MemberID)
	if err == nil {
		t.Fatal("calendar storage accepted missing standard duration")
	}
	calendar, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{
		Revision: baseline.Revision, WorkingWeekdays: []int{1, 2, 3, 4, 5}, StandardDailyMinutes: 420,
		Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-09", Working: false}, {Date: "2026-12-12", Working: true}},
	})
	must(t, err)
	if calendar.Revision != 1 || calendar.StandardDailyMinutes != 420 {
		t.Fatalf("calendar did not publish the standard duration: %+v", calendar)
	}
	stale := calendar
	missing := calendar
	missing.StandardDailyMinutes = 0
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, missing)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_calendar")
	unchanged, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, calendar)
	must(t, err)
	if unchanged.Revision != calendar.Revision || unchanged.StandardDailyMinutes != 420 {
		t.Fatalf("identical submission changed standard work time: %+v", unchanged)
	}

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "个人工时汇总")
	must(t, err)
	config := configmodel.ProjectDefinition{Revision: 1, Types: []configmodel.ProjectWorkItemType{
		{ID: "entry", Key: "entry", Name: "日常工作"},
		{ID: "private", Key: "private", Name: "限参与人工作", Visibility: "participants"},
	}}
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project := func(name string) definitionmodel.Project {
		t.Helper()
		value, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), value.ID, author.MemberID, "editor")
		must(t, err)
		return value
	}
	first, second := project("研发一组"), project("研发二组")
	cfg, err := repo.Definition.Config(ctx, definitionActorForTest(admin), second.ID)
	must(t, err)
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), second.ID, configmodel.ProjectContentInput{
		Revision:           cfg.Revision,
		RecordNumberSeries: []configmodel.RecordNumberSeries{{ID: "release", Prefix: "REL", TypeIDs: []string{"entry"}}},
	})
	must(t, err)
	create := func(projectID, kind, title string, assignees ...string) workitemmodel.Record {
		t.Helper()
		value, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, AssigneeIDs: assignees}, "")
		must(t, err)
		return value
	}
	firstItem := create(first.ID, "entry", "第一组事项")
	secondItem := create(second.ID, "entry", "第二组归档事项")
	if firstItem.DisplayCode != "" || secondItem.DisplayCode != "REL-1" {
		t.Fatalf("expected an unnumbered item and REL-1, got %q and %q", firstItem.DisplayCode, secondItem.DisplayCode)
	}
	private := create(first.ID, "private", "后来撤权的事项", author.MemberID)
	log := func(who testworld.Actor, projectID string, record workitemmodel.Record, date string, minutes int, key string) planningfixture.WorkTimeEntry {
		t.Helper()
		value, err := repo.Planning.CreateWorkTimeEntry(ctx, testSubject(who), who.RequestID, projectID, record.ID, planningfixture.CreateWorkTimeEntryInput{
			WorkDate: date, Minutes: minutes, Description: "条目仅属于登记人",
		}, key)
		must(t, err)
		return value
	}
	const monday, sunday = "2026-12-07", "2026-12-13"
	type coordinates struct{ title, project, spaceID, code string }
	wanted := make(map[string]coordinates)
	keep := func(entry planningfixture.WorkTimeEntry, record workitemmodel.Record, project definitionmodel.Project) {
		wanted[entry.ID] = coordinates{record.Title, project.Name, project.SpaceID, record.DisplayCode}
	}
	original := log(author, first.ID, firstItem, monday, 120, "monday-first")
	keep(original, firstItem, first)
	if replay := log(author, first.ID, firstItem, monday, 120, "monday-first"); replay.ID != original.ID {
		t.Fatalf("registration replay returned %s, want %s", replay.ID, original.ID)
	}
	keep(log(author, second.ID, secondItem, monday, 90, "monday-second"), secondItem, second)
	keep(log(author, first.ID, firstItem, "2026-12-09", 30, "holiday"), firstItem, first)
	keep(log(author, second.ID, secondItem, "2026-12-12", 60, "makeup-workday"), secondItem, second)
	keep(log(author, first.ID, firstItem, sunday, 120, "sunday"), firstItem, first)
	log(author, first.ID, private, monday, 999, "record-revoked")
	log(author, first.ID, firstItem, "2026-12-14", 500, "outside-period")
	log(admin, first.ID, firstItem, monday, 700, "someone-else")
	voided := log(author, first.ID, firstItem, monday, 800, "voided")
	_, err = repo.Planning.VoidWorkTimeEntry(ctx, testSubject(author), author.RequestID, first.ID, firstItem.ID, voided.ID, voided.Revision)
	must(t, err)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), first.ID, private.ID, workitemtx.UpdateRecordTxInput{Revision: private.Revision, AssigneeIDs: []string{}})
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), second.ID, secondItem.ID, lifecycleFixtureRevision(t, repo, admin, second.ID, secondItem.ID), true)
	must(t, err)

	input := planningfixture.WorkTimeEntryListInput{StartDate: monday, EndDate: sunday, Limit: 1}
	overview := func(who testworld.Actor, input planningfixture.WorkTimeEntryListInput) planningfixture.MyWorkTimeOverview {
		t.Helper()
		value, err := repo.Planning.MyWorkTime(ctx, testSubject(who), input)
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
	var previous planningfixture.MyWorkTimeEntry
	for range 5 {
		if len(value.Items) != 1 || value.TotalActualMinutes != unchangedTotals {
			t.Fatalf("pagination changed the overall totals or page size: %+v", value)
		}
		entry := value.Items[0]
		want, exists := wanted[entry.ID]
		if !exists || entry.MemberID != author.MemberID || entry.ProjectName != want.project || entry.RecordTitle != want.title ||
			entry.SpaceID != want.spaceID || entry.DisplayCode != want.code {
			t.Fatalf("foreign or duplicate entry appeared in the personal overview: %+v", entry)
		}
		if previous.ID != "" && (entry.WorkDate > previous.WorkDate || entry.WorkDate == previous.WorkDate && entry.ID >= previous.ID) {
			t.Fatalf("page out of descending date and ID order: %+v after %+v", entry, previous)
		}
		previous = entry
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
	_, err = repo.Planning.MyWorkTime(ctx, testSubject(admin), input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	input.Cursor = ""
	other := overview(admin, input)
	if len(other.Items) != 1 || other.TotalActualMinutes != 700 || other.EntryCount != 1 {
		t.Fatalf("project administrator saw another member's ledger: %+v", other)
	}
	_, err = repo.Planning.MyWorkTime(ctx, testSubject(author), planningfixture.WorkTimeEntryListInput{StartDate: "2025-01-01", EndDate: "2026-01-02"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_my_work_time_range")
	_, err = repo.Planning.MyWorkTime(ctx, testSubject(testworld.Actor{TenantID: admin.TenantID, AppID: "app-test", InstallationID: "app-test-installation"}), input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	weekend := overview(author, planningfixture.WorkTimeEntryListInput{StartDate: sunday, EndDate: sunday})
	if weekend.TotalStandardMinutes != 0 || weekend.TotalActualMinutes != 120 || weekend.SaturationPercent != nil {
		t.Fatalf("saturation was defined with no standard minutes: %+v", weekend)
	}

	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), first.ID, author.MemberID, "viewer")
	must(t, err)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(admin), second.ID, author.MemberID))
	reduced := overview(author, input)
	if reduced.EntryCount != 3 || reduced.TotalActualMinutes != 270 || reduced.TotalStandardMinutes != 2100 {
		t.Fatalf("updated authorization did not control both aggregates and entries: %+v", reduced)
	}
	calendar.StandardDailyMinutes = 540
	calendar, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, calendar)
	must(t, err)
	updated := overview(author, input)
	if updated.CalendarRevision != calendar.Revision || updated.TotalStandardMinutes != 2700 || updated.StandardDailyMinutes != 540 ||
		updated.SaturationPercent == nil || *updated.SaturationPercent != "10" {
		t.Fatalf("new calendar revision did not affect the overview: %+v", updated)
	}
	if updated.TotalAvailableMinutes != 2700 || updated.AvailableSaturationPercent == nil || *updated.AvailableSaturationPercent != "10" {
		t.Fatalf("a member without personal time does not follow the calendar: %+v", updated)
	}
	_, err = repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(admin), author.MemberID, planningbiz.ReplaceMemberWorkTimeInput{
		WorkingWeekdays: []planningbiz.MemberWorkTimeWeekday{
			{Weekday: 1, Minutes: 300}, {Weekday: 2, Minutes: 300}, {Weekday: 3, Minutes: 600},
			{Weekday: 5, Minutes: 600}, {Weekday: 6, Minutes: 300}, {Weekday: 7, Minutes: 900},
		},
		Absences: []planningbiz.MemberWorkTimeAbsence{
			{StartDate: monday, EndDate: monday, Minutes: 150}, {StartDate: "2026-12-08", EndDate: "2026-12-08", Minutes: 0},
		},
	})
	must(t, err)
	personal := overview(author, input)
	if personal.TotalStandardMinutes != 2700 || *personal.SaturationPercent != "10" ||
		personal.TotalAvailableMinutes != 1050 || personal.AvailableSaturationPercent == nil || !strings.HasPrefix(*personal.AvailableSaturationPercent, "25.714") {
		t.Fatalf("personal capacity did not apply next to the standard: %+v", personal)
	}
	if day := personal.Days[0]; day.StandardMinutes != 540 || day.AvailableMinutes != 150 || day.AvailableSaturationPercent == nil || *day.AvailableSaturationPercent != "80" {
		t.Fatalf("half-day absence was ignored: %+v", day)
	}
	if day := personal.Days[1]; day.StandardMinutes != 540 || day.AvailableMinutes != 0 || day.AvailableSaturationPercent != nil || day.SaturationPercent == nil {
		t.Fatalf("a full absence still had capacity: %+v", day)
	}
	for i, want := range []int64{150, 0, 0, 0, 600, 300, 0} {
		if got := personal.Days[i].AvailableMinutes; got != want {
			t.Errorf("available minutes on %s = %d, want %d", personal.Days[i].WorkDate, got, want)
		}
	}
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_work_calendar_revision")
}
