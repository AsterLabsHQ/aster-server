package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestPlatformHolidayCalendarAndPreviewOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	tenantAdmin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "holiday-test"}
	ordinary := store.Principal{TenantID: store.DemoTenantID, MemberID: "chen"}
	app := store.Principal{TenantID: store.DemoTenantID, AppID: "app-1", InstallationID: "inst-1"}

	// Built-in CN 2026 & 2027 data is seeded by Migrate.
	summaries, err := repo.ListHolidayCalendars(ctx, ordinary)
	must(t, err)
	if len(summaries) < 2 {
		t.Fatalf("expected built-in CN 2026/2027 holiday calendars, got %+v", summaries)
	}
	cn2026, err := repo.HolidayCalendar(ctx, ordinary, "CN", 2026)
	must(t, err)
	if cn2026.Revision != 1 || len(cn2026.Days) == 0 {
		t.Fatalf("unexpected CN 2026 calendar: %+v", cn2026)
	}

	// Non-platform-admins (ordinary member, tenant admin, application) cannot mutate platform holiday calendars.
	sample := store.ReplaceHolidayCalendarInput{Days: []store.HolidayCalendarDay{
		{Date: "2028-01-01", Working: false, Name: "元旦"},
	}}
	for _, denied := range []store.Principal{ordinary, tenantAdmin, app} {
		_, err = repo.ReplaceHolidayCalendar(ctx, denied, "CN", 2028, sample)
		requireDomainError(t, err, http.StatusForbidden, "platform_admin_required")
		err = repo.DeleteHolidayCalendar(ctx, denied, "CN", 2026)
		requireDomainError(t, err, http.StatusForbidden, "platform_admin_required")
	}

	person, err := repo.CreateTenantMember(ctx, tenantAdmin, store.CreateTenantMemberInput{
		Kind: store.MemberKindHuman, Name: "Platform calendar administrator", Login: "platform.calendar",
	})
	must(t, err)
	platformOnly := store.Principal{TenantID: person.TenantID, MemberID: person.ID}
	must(t, repo.GrantPlatformAdmin(ctx, platformOnly.TenantID, platformOnly.MemberID))
	_, err = repo.ReplaceHolidayCalendar(ctx, platformOnly, "ZZ", 2028, sample)
	must(t, err)
	must(t, repo.DeleteHolidayCalendar(ctx, platformOnly, "ZZ", 2028))
	_, err = repo.TenantMembers(ctx, platformOnly)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.Applications(ctx, platformOnly)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	mixed := app
	mixed.MemberID = platformOnly.MemberID
	_, err = repo.ReplaceHolidayCalendar(ctx, mixed, "ZZ", 2028, sample)
	requireDomainError(t, err, http.StatusForbidden, "platform_admin_required")

	// Grant platform admin to tenantAdmin and verify import validation.
	must(t, repo.GrantPlatformAdmin(ctx, tenantAdmin.TenantID, tenantAdmin.MemberID))
	_, err = repo.ReplaceHolidayCalendar(ctx, tenantAdmin, "cn", 2028, sample)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_holiday_region")
	_, err = repo.ReplaceHolidayCalendar(ctx, tenantAdmin, "CN", 1969, sample)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_holiday_year")
	_, err = repo.ReplaceHolidayCalendar(ctx, tenantAdmin, "CN", 2028, store.ReplaceHolidayCalendarInput{Days: []store.HolidayCalendarDay{
		{Date: "2027-12-31", Working: false, Name: "跨年错误"},
	}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_holiday_calendar")
	_, err = repo.ReplaceHolidayCalendar(ctx, tenantAdmin, "CN", 2028, store.ReplaceHolidayCalendarInput{Days: []store.HolidayCalendarDay{
		{Date: "2028-01-01", Working: false, Name: "元旦"},
		{Date: "2028-01-01", Working: true, Name: "重复日期"},
	}})
	requireDomainError(t, err, http.StatusBadRequest, "duplicate_holiday_date")

	// Import custom region/year, then replace and verify revision increments & Migrate stays idempotent.
	created, err := repo.ReplaceHolidayCalendar(ctx, tenantAdmin, "US", 2026, store.ReplaceHolidayCalendarInput{Days: []store.HolidayCalendarDay{
		{Date: "2026-07-04", Working: false, Name: "Independence Day"},
		{Date: "2026-01-01", Working: false, Name: "New Year's Day"},
	}})
	must(t, err)
	if created.Revision != 1 || len(created.Days) != 2 || created.Days[0].Date != "2026-01-01" {
		t.Fatalf("unexpected imported US 2026 calendar: %+v", created)
	}
	replaced, err := repo.ReplaceHolidayCalendar(ctx, tenantAdmin, "US", 2026, store.ReplaceHolidayCalendarInput{Days: []store.HolidayCalendarDay{
		{Date: "2026-01-01", Working: false, Name: "New Year's Day"},
	}})
	must(t, err)
	if replaced.Revision != 2 || len(replaced.Days) != 1 {
		t.Fatalf("replace did not bump revision or replace days: %+v", replaced)
	}
	must(t, store.Migrate(ctx, db))
	stillCN2026, err := repo.HolidayCalendar(ctx, ordinary, "CN", 2026)
	must(t, err)
	if stillCN2026.Revision != 1 {
		t.Fatalf("re-running Migrate altered CN 2026 revision: %+v", stillCN2026)
	}

	// Delete custom calendar works and returns 404 on second delete.
	must(t, repo.DeleteHolidayCalendar(ctx, tenantAdmin, "US", 2026))
	err = repo.DeleteHolidayCalendar(ctx, tenantAdmin, "US", 2026)
	requireDomainError(t, err, http.StatusNotFound, "holiday_calendar_not_found")

	// Configure tenant calendar with CN holidayRegion and a single-day rule overriding Oct 1.
	published, err := repo.UpdateTenantWorkCalendar(ctx, tenantAdmin, store.TenantWorkCalendar{
		Revision:        0,
		WorkingWeekdays: []int{1, 2, 3, 4, 5},
		HolidayRegion:   "CN",
		Rules: []store.WorkCalendarRule{
			{Date: "2026-10-01", Working: true},
		},
	})
	must(t, err)
	if published.Revision != 1 || published.HolidayRegion != "CN" {
		t.Fatalf("tenant calendar did not persist holidayRegion: %+v", published)
	}

	// Preview checks precedence (rule > holiday > weekday), source, and holidayName.
	preview, err := repo.PreviewTenantWorkCalendar(ctx, ordinary, store.WorkCalendarPreviewInput{
		StartDate: "2026-09-30",
		EndDate:   "2026-10-11",
	})
	must(t, err)
	if preview.HolidayRegion != "CN" || preview.HolidayDataMissing || len(preview.MissingHolidayYears) != 0 {
		t.Fatalf("unexpected holiday preview metadata for CN 2026: %+v", preview)
	}
	byDate := map[string]store.WorkCalendarDay{}
	for _, day := range preview.Days {
		byDate[day.Date] = day
	}
	checkDay := func(date string, working bool, source, name string) {
		t.Helper()
		got, ok := byDate[date]
		if !ok {
			t.Fatalf("missing preview date %s", date)
		}
		if got.Working != working || got.Source != source || got.HolidayName != name {
			t.Errorf("%s: got %+v, want working=%t source=%q name=%q", date, got, working, source, name)
		}
	}
	checkDay("2026-09-30", true, "weekday", "")
	checkDay("2026-10-01", true, "rule", "")
	checkDay("2026-10-02", false, "holiday", "国庆节")
	checkDay("2026-10-07", false, "holiday", "国庆节")
	checkDay("2026-10-08", true, "weekday", "")
	checkDay("2026-10-10", true, "holiday", "国庆节调休")
	checkDay("2026-10-11", false, "weekday", "")

	// Preview crossing into 2028 (missing CN 2028) marks holidayDataMissing=true and falls back to weekdays.
	missingPreview, err := repo.PreviewTenantWorkCalendar(ctx, ordinary, store.WorkCalendarPreviewInput{
		StartDate: "2027-12-31",
		EndDate:   "2028-01-03",
	})
	must(t, err)
	if !missingPreview.HolidayDataMissing || !slices.Equal(missingPreview.MissingHolidayYears, []int{2028}) {
		t.Fatalf("expected missing 2028 holiday data flag, got %+v", missingPreview)
	}
	// 2028-01-03 is Monday -> falls back to weekday working=true.
	lastDay := missingPreview.Days[len(missingPreview.Days)-1]
	if lastDay.Date != "2028-01-03" || !lastDay.Working || lastDay.Source != "weekday" {
		t.Fatalf("missing holiday year did not fall back to weekday: %+v", lastDay)
	}
}

func TestRecordPlanScheduleUsesRegionalHolidaysWithoutAutoRescheduleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "holiday-schedule"}
	must(t, repo.GrantPlatformAdmin(ctx, admin.TenantID, admin.MemberID))

	// Enable CN regional holidays on tenant calendar.
	_, err := repo.UpdateTenantWorkCalendar(ctx, admin, store.TenantWorkCalendar{
		Revision:        0,
		WorkingWeekdays: []int{1, 2, 3, 4, 5},
		HolidayRegion:   "CN",
	})
	must(t, err)

	space, err := repo.CreateSpace(ctx, admin, "节假日排期空间")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "work-task", Key: "work-task", Name: "研发任务", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "节假日排期项目", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)

	root, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "国庆交付需求",
	}, "")
	must(t, err)
	task, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "work-task", OwnerID: root.ID, Title: "跨国庆任务",
	}, "")
	must(t, err)

	// Schedule starting 2026-09-29 (Tue) with 5 workdays:
	// Working days in CN 2026: 09-29 (Tue), 09-30 (Wed), [10-01..10-07 National Day rest], 10-08 (Thu), 10-09 (Fri), 10-10 (Sat comp workday) => ends 2026-10-10!
	scheduleInput := store.RecordPlanScheduleInput{
		AnchorDate: "2026-09-29",
		Direction:  "forward",
		Durations: []store.RecordPlanScheduleDuration{
			{RowID: "record:" + task.ID, Workdays: 5},
		},
	}
	preview, err := repo.PreviewRecordPlanSchedule(ctx, admin, project.ID, root.ID, scheduleInput)
	must(t, err)
	var taskItem *store.RecordPlanScheduleItem
	for i := range preview.Items {
		if preview.Items[i].RowID == "record:"+task.ID {
			taskItem = &preview.Items[i]
			break
		}
	}
	if taskItem == nil || taskItem.Schedule.StartDate != "2026-09-29" || taskItem.Schedule.DueDate != "2026-10-10" {
		t.Fatalf("expected 5 workdays across CN National Day to span 2026-09-29..2026-10-10, got %+v", taskItem)
	}
	_, err = repo.ApplyRecordPlanSchedule(ctx, admin, project.ID, root.ID, store.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: scheduleInput,
		PreviewHash:             preview.PreviewHash,
	})
	must(t, err)

	// Mutating regional holiday data afterwards does NOT auto-reschedule existing records.
	_, err = repo.ReplaceHolidayCalendar(ctx, admin, "CN", 2026, store.ReplaceHolidayCalendarInput{Days: []store.HolidayCalendarDay{}})
	must(t, err)
	after, err := repo.Record(ctx, admin, project.ID, task.ID)
	must(t, err)
	if after.Schedule == nil || after.Schedule.StartDate != "2026-09-29" || after.Schedule.DueDate != "2026-10-10" {
		t.Fatalf("existing schedule changed after holiday update: %+v", after.Schedule)
	}
}
