package planning_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestTenantWorkCalendarOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "calendar-publish"}
	ordinary := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	foreign := foreignCalendarAdmin(t, repo)
	baseline, err := repo.Planning.TenantWorkCalendar(ctx, testSubject(ordinary))
	must(t, err)
	if baseline.Revision != 0 || baseline.CanEdit || !slices.Equal(baseline.WorkingWeekdays, []int{1, 2, 3, 4, 5}) || baseline.Rules == nil {
		t.Fatalf("ordinary member did not receive the virtual baseline: %+v", baseline)
	}
	adminBaseline, err := repo.Planning.TenantWorkCalendar(ctx, testSubject(admin))
	must(t, err)
	if !adminBaseline.CanEdit {
		t.Fatal("tenant administrator cannot see the edit capability")
	}
	unchanged, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{5, 4, 3, 2, 1}})
	must(t, err)
	if unchanged.Revision != 0 || !unchanged.CanEdit {
		t.Fatalf("renumbered baseline on identical save: %+v", unchanged)
	}

	input := planningfixture.TenantWorkCalendar{
		StandardDailyMinutes: 480,
		WorkingWeekdays:      []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{
			{Date: "2026-12-05", Working: false},
			{Date: "2026-12-05", Working: true, RepeatEveryDays: 14, UntilDate: "2026-12-19"},
			{Date: "2026-12-07", Working: false},
		},
	}
	request := planningfixture.WorkCalendarPreviewInput{StartDate: "2026-12-04", EndDate: "2027-01-02", Calendar: &input}
	_, err = repo.Planning.PreviewTenantWorkCalendar(ctx, testSubject(ordinary), request)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(ordinary), ordinary.RequestID, input)
	requireDomainError(t, err, http.StatusForbidden, "tenant_admin_required")
	draft, err := repo.Planning.PreviewTenantWorkCalendar(ctx, testSubject(admin), request)
	must(t, err)
	assertCalendarDays(t, draft, 0, map[string]bool{
		"2026-12-04": true, "2026-12-05": false, "2026-12-06": false, "2026-12-07": false,
		"2026-12-08": true, "2026-12-12": false, "2026-12-19": true, "2027-01-02": false,
	})

	currentPreview, err := repo.Planning.PreviewTenantWorkCalendar(ctx, testSubject(ordinary), planningfixture.WorkCalendarPreviewInput{StartDate: "2026-12-07", EndDate: "2026-12-07"})
	must(t, err)
	assertCalendarDays(t, currentPreview, 0, map[string]bool{"2026-12-07": true})
	published, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, input)
	must(t, err)
	if published.Revision != 1 || !published.CanEdit {
		t.Fatalf("first publish has incorrect revision or permissions: %+v", published)
	}
	request.Calendar = nil
	currentPreview, err = repo.Planning.PreviewTenantWorkCalendar(ctx, testSubject(ordinary), request)
	must(t, err)
	if currentPreview.Revision != 1 || !slices.Equal(currentPreview.Days, draft.Days) {
		t.Fatalf("published day values diverged from draft preview: %+v", currentPreview)
	}
	otherTenant, err := repo.Planning.TenantWorkCalendar(ctx, testSubject(foreign))
	must(t, err)
	if otherTenant.Revision != 0 || len(otherTenant.Rules) != 0 {
		t.Fatalf("other tenant picked up published calendar: %+v", otherTenant)
	}
	var author, requestID string
	var canEditPersisted bool
	must(t, db.QueryRowContext(ctx, `SELECT actor_member_id, request_id, settings ? 'canEdit'
		FROM tenant_work_calendar_revisions WHERE tenant_id = $1 AND revision = 1`, admin.TenantID).
		Scan(&author, &requestID, &canEditPersisted))
	if author != admin.MemberID || requestID != admin.RequestID || canEditPersisted {
		t.Fatalf("published settings omit permissions and retain audit separately: %q %q %t", author, requestID, canEditPersisted)
	}

	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_work_calendar_revision")
	published.Rules[0], published.Rules[1] = published.Rules[1], published.Rules[0]
	reordered, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, published)
	must(t, err)
	currentPreview, err = repo.Planning.PreviewTenantWorkCalendar(ctx, testSubject(ordinary), request)
	must(t, err)
	if reordered.Revision != 2 {
		t.Fatalf("rule order did not advance revision: %+v", reordered)
	}
	assertCalendarDays(t, currentPreview, 2, map[string]bool{"2026-12-05": true, "2026-12-19": true})

	start := make(chan struct{})
	results := make(chan error, 2)
	for _, days := range [][]int{{1, 2, 3, 4}, {1, 2, 3, 4, 5, 6}} {
		go func() {
			<-start
			_, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{StandardDailyMinutes: 480, Revision: reordered.Revision, WorkingWeekdays: days})
			results <- err
		}()
	}
	close(start)
	var passed, stale int
	for range 2 {
		if err := <-results; err == nil {
			passed++
		} else {
			requireDomainError(t, err, http.StatusConflict, "stale_work_calendar_revision")
			stale++
		}
	}
	last, err := repo.Planning.TenantWorkCalendar(ctx, testSubject(admin))
	must(t, err)
	if passed != 1 || stale != 1 || last.Revision != 3 {
		t.Fatalf("concurrent publishes did not use the same CAS: saved=%d stale=%d current=%+v", passed, stale, last)
	}

	_, err = repo.Planning.PreviewTenantWorkCalendar(ctx, testSubject(ordinary), planningfixture.WorkCalendarPreviewInput{StartDate: "0001-01-01", EndDate: "9999-12-31"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_calendar_range")
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{
		StandardDailyMinutes: 480,
		Revision:             last.Revision, WorkingWeekdays: []int{1}, Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-07", UntilDate: "2026-12-09"}},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_calendar")
}

func assertCalendarDays(t *testing.T, preview planningfixture.WorkCalendarPreview, revision int64, expected map[string]bool) {
	t.Helper()
	if preview.Revision != revision {
		t.Fatalf("preview revision %d, want %d", preview.Revision, revision)
	}
	actual := make(map[string]bool, len(preview.Days))
	for _, day := range preview.Days {
		actual[day.Date] = day.Working
	}
	for date, working := range expected {
		value, present := actual[date]
		if !present || value != working {
			t.Errorf("calendar day %s: working=%t present=%t, want working=%t", date, value, present, working)
		}
	}
}

func TestMemberWorkTimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	ordinary := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	other := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	app := testworld.Actor{TenantID: admin.TenantID, AppID: "app-work-time", InstallationID: "inst-work-time"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	foreign := foreignCalendarAdmin(t, repo)

	// Virtual baseline before any row is stored.
	baseline, err := repo.Planning.MemberWorkTime(ctx, testSubject(ordinary), ordinary.MemberID)
	must(t, err)
	if baseline.MemberID != ordinary.MemberID || baseline.DailyMinutes != nil || baseline.Revision != 0 ||
		baseline.UpdatedAt != nil || baseline.Absences == nil || len(baseline.Absences) != 0 {
		t.Fatalf("unexpected virtual member work time baseline: %+v", baseline)
	}

	// Applications are refused on both GET and PUT.
	_, err = repo.Planning.MemberWorkTime(ctx, testSubject(app), ordinary.MemberID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(app), ordinary.MemberID, planningfixture.ReplaceMemberWorkTimeInput{
		ExpectedRevision: 0,
		Absences:         []planningfixture.MemberWorkTimeAbsence{},
	})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	// Ordinary members cannot read or change another member and receive the same denial as for an unknown member.
	for _, target := range []string{other.MemberID, "no-such-member"} {
		_, err = repo.Planning.MemberWorkTime(ctx, testSubject(ordinary), target)
		requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
		_, err = repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(ordinary), target, planningfixture.ReplaceMemberWorkTimeInput{
			ExpectedRevision: 0,
			Absences:         []planningfixture.MemberWorkTimeAbsence{},
		})
		requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	}

	// Tenant admin receives unknown-member denial for nonexistent or cross-tenant members.
	_, err = repo.Planning.MemberWorkTime(ctx, testSubject(admin), "no-such-member")
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = repo.Planning.MemberWorkTime(ctx, testSubject(foreign), ordinary.MemberID)
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")

	// Member replaces own document: unsorted absences are stored and returned sorted.
	daily360 := 360
	first, err := repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(ordinary), ordinary.MemberID, planningfixture.ReplaceMemberWorkTimeInput{
		ExpectedRevision: 0,
		DailyMinutes:     &daily360,
		Absences: []planningfixture.MemberWorkTimeAbsence{
			{StartDate: "2026-06-10", EndDate: "2026-06-11", Minutes: 120},
			{StartDate: "2026-06-02", EndDate: "2026-06-03", Minutes: 0},
		},
	})
	must(t, err)
	if first.Revision != 1 || first.DailyMinutes == nil || *first.DailyMinutes != 360 || first.UpdatedAt == nil ||
		len(first.Absences) != 2 || first.Absences[0].StartDate != "2026-06-02" || first.Absences[1].StartDate != "2026-06-10" {
		t.Fatalf("first replace returned unexpected document: %+v", first)
	}

	// Identical replace keeps the revision; stale revisions fail with 409.
	same, err := repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(ordinary), ordinary.MemberID, planningfixture.ReplaceMemberWorkTimeInput{
		ExpectedRevision: 1,
		DailyMinutes:     &daily360,
		Absences: []planningfixture.MemberWorkTimeAbsence{
			{StartDate: "2026-06-02", EndDate: "2026-06-03", Minutes: 0},
			{StartDate: "2026-06-10", EndDate: "2026-06-11", Minutes: 120},
		},
	})
	must(t, err)
	if same.Revision != 1 {
		t.Fatalf("identical replace bumped revision: %+v", same)
	}
	_, err = repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(ordinary), ordinary.MemberID, planningfixture.ReplaceMemberWorkTimeInput{
		ExpectedRevision: 0,
		Absences:         []planningfixture.MemberWorkTimeAbsence{},
	})
	requireDomainError(t, err, http.StatusConflict, "stale_member_work_time_revision")

	// Tenant admin reads and replaces another member's document, resetting dailyMinutes to NULL.
	adminRead, err := repo.Planning.MemberWorkTime(ctx, testSubject(admin), ordinary.MemberID)
	must(t, err)
	if adminRead.Revision != 1 || adminRead.DailyMinutes == nil || *adminRead.DailyMinutes != 360 {
		t.Fatalf("admin read diverged from saved document: %+v", adminRead)
	}
	replaced, err := repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(admin), ordinary.MemberID, planningfixture.ReplaceMemberWorkTimeInput{
		ExpectedRevision: 1,
		DailyMinutes:     nil,
		Absences:         []planningfixture.MemberWorkTimeAbsence{{StartDate: "2026-07-01", EndDate: "2026-07-01", Minutes: 0}},
	})
	must(t, err)
	if replaced.Revision != 2 || replaced.DailyMinutes != nil || len(replaced.Absences) != 1 || replaced.Absences[0].StartDate != "2026-07-01" {
		t.Fatalf("admin replace did not update document: %+v", replaced)
	}

	// Concurrent first-time creation at expectedRevision 0 allows only one winner.
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, minutes := range []int{300, 420} {
		go func() {
			<-start
			m := minutes
			_, err := repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(other), other.MemberID, planningfixture.ReplaceMemberWorkTimeInput{
				ExpectedRevision: 0,
				DailyMinutes:     &m,
				Absences:         []planningfixture.MemberWorkTimeAbsence{},
			})
			results <- err
		}()
	}
	close(start)
	var passed, stale int
	for range 2 {
		if err := <-results; err == nil {
			passed++
		} else {
			requireDomainError(t, err, http.StatusConflict, "stale_member_work_time_revision")
			stale++
		}
	}
	if passed != 1 || stale != 1 {
		t.Fatalf("concurrent initial replaces did not serialize cleanly: passed=%d stale=%d", passed, stale)
	}
}
