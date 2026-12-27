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
