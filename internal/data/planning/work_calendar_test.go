package planning_test

import (
	"net/http"
	"slices"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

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
	empty := planningbiz.ReplaceMemberWorkTimeInput{
		WorkingWeekdays: []planningbiz.MemberWorkTimeWeekday{}, Absences: []planningbiz.MemberWorkTimeAbsence{},
	}
	read := func(caller testworld.Actor, id string) planningbiz.MemberWorkTime {
		t.Helper()
		result, err := repo.Planning.MemberWorkTime(ctx, testSubject(caller), id)
		must(t, err)
		return result
	}
	checkEmpty := func(got planningbiz.MemberWorkTime, revision int64) {
		t.Helper()
		if got.MemberID != ordinary.MemberID || got.Revision != revision || (got.UpdatedAt == nil) != (revision == 0) ||
			got.WorkingWeekdays == nil || len(got.WorkingWeekdays) != 0 || got.Absences == nil || len(got.Absences) != 0 {
			t.Fatalf("expected two empty lists at revision %d, got %+v", revision, got)
		}
	}
	checkEmpty(read(ordinary, ordinary.MemberID), 0)
	for _, tc := range []struct {
		caller testworld.Actor
		target string
		status int
		code   string
	}{
		{app, ordinary.MemberID, http.StatusForbidden, "application_operation_forbidden"},
		{ordinary, other.MemberID, http.StatusNotFound, "tenant_member_not_found"},
		{ordinary, "no-such-member", http.StatusNotFound, "tenant_member_not_found"},
		{admin, "no-such-member", http.StatusNotFound, "tenant_member_not_found"},
		{foreign, ordinary.MemberID, http.StatusNotFound, "tenant_member_not_found"},
	} {
		_, err := repo.Planning.MemberWorkTime(ctx, testSubject(tc.caller), tc.target)
		requireDomainError(t, err, tc.status, tc.code)
		_, err = repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(tc.caller), tc.target, empty)
		requireDomainError(t, err, tc.status, tc.code)
	}

	// The first explicit save owns revision 1 even when no overrides are requested.
	saved, err := repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(ordinary), ordinary.MemberID, empty)
	must(t, err)
	checkEmpty(saved, 1)
	checkEmpty(read(admin, ordinary.MemberID), 1)
	_, err = repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(admin), ordinary.MemberID, empty)
	requireDomainError(t, err, http.StatusConflict, "stale_member_work_time_revision")
	empty.ExpectedRevision = 1
	same, err := repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(admin), ordinary.MemberID, empty)
	must(t, err)
	checkEmpty(same, 1)
	if !same.UpdatedAt.Equal(*saved.UpdatedAt) {
		t.Fatal("identical save changed the timestamp")
	}

	input := planningbiz.ReplaceMemberWorkTimeInput{
		ExpectedRevision: 1,
		WorkingWeekdays:  []planningbiz.MemberWorkTimeWeekday{{Weekday: 7, Minutes: 1440}, {Weekday: 1, Minutes: 1}},
		Absences: []planningbiz.MemberWorkTimeAbsence{
			{StartDate: "2026-06-10", EndDate: "2026-06-11", Minutes: 120},
			{StartDate: "2026-06-02", EndDate: "2026-06-03", Minutes: 0},
		},
	}
	changed, err := repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(ordinary), ordinary.MemberID, input)
	must(t, err)
	slices.Reverse(input.WorkingWeekdays)
	slices.Reverse(input.Absences)
	input.ExpectedRevision = 2
	same, err = repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(admin), ordinary.MemberID, input)
	must(t, err)
	for _, got := range []planningbiz.MemberWorkTime{changed, same, read(admin, ordinary.MemberID)} {
		if got.Revision != 2 || got.UpdatedAt == nil || !got.UpdatedAt.Equal(*changed.UpdatedAt) ||
			!slices.Equal(got.WorkingWeekdays, input.WorkingWeekdays) || !slices.Equal(got.Absences, input.Absences) {
			t.Fatalf("sorted work time and revision did not round trip: %+v", got)
		}
	}
	input.WorkingWeekdays = []planningbiz.MemberWorkTimeWeekday{}
	reset, err := repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(admin), ordinary.MemberID, input)
	must(t, err)
	if reset.Revision != 3 || reset.WorkingWeekdays == nil || len(reset.WorkingWeekdays) != 0 || !slices.Equal(reset.Absences, input.Absences) {
		t.Fatalf("reset lost absences or retained weekdays: %+v", reset)
	}

	// A first insert and a replacement under the row lock both admit only one writer.
	for _, revision := range []int64{0, 1} {
		start := make(chan struct{})
		results := make(chan error, 2)
		for i, actor := range []testworld.Actor{other, admin} {
			go func() {
				<-start
				minutes := 300 + i + 10*int(revision)
				_, err := repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(actor), other.MemberID, planningbiz.ReplaceMemberWorkTimeInput{
					ExpectedRevision: revision,
					WorkingWeekdays:  []planningbiz.MemberWorkTimeWeekday{{Weekday: 3, Minutes: minutes}},
					Absences:         []planningbiz.MemberWorkTimeAbsence{{StartDate: "2026-06-03", EndDate: "2026-06-03", Minutes: minutes - 1}},
				})
				results <- err
			}()
		}
		close(start)
		passed := 0
		for range 2 {
			if err := <-results; err == nil {
				passed++
			} else {
				requireDomainError(t, err, http.StatusConflict, "stale_member_work_time_revision")
			}
		}
		got := read(other, other.MemberID)
		if passed != 1 || got.Revision != revision+1 || len(got.WorkingWeekdays) != 1 || len(got.Absences) != 1 ||
			got.WorkingWeekdays[0].Minutes != got.Absences[0].Minutes+1 {
			t.Fatalf("concurrent saves at revision %d: successes=%d, got %+v", revision, passed, got)
		}
	}

	_, err = db.ExecContext(ctx, `UPDATE users SET status='suspended', suspended_at=clock_timestamp()
		WHERE id=(SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2))`, ordinary.TenantID, ordinary.MemberID)
	must(t, err)
	_, err = repo.Planning.MemberWorkTime(ctx, testSubject(admin), ordinary.MemberID)
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
	_, err = repo.Planning.ReplaceMemberWorkTime(ctx, testSubject(admin), ordinary.MemberID, empty)
	requireDomainError(t, err, http.StatusNotFound, "tenant_member_not_found")
}

func TestMemberWeekConstraintsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	const insert = `INSERT INTO member_work_times (tenant_id,member_id,weekday_minutes)
		VALUES ($1,$2,$3::text::integer[])`
	for _, bad := range []any{
		nil, "{}", "{480}", "{0,0,0,0,0,0,0,0}", "{0,0,0,0,0,0,NULL}",
		"{-1,0,0,0,0,0,0}", "{0,0,0,0,0,0,1441}", "[0:6]={1,2,3,4,5,6,7}", "{{1,2,3,4,5,6,7}}",
	} {
		_, err := db.ExecContext(ctx, insert, schema.DemoTenantID, schema.DemoMemberID, bad)
		if err == nil {
			t.Fatalf("stored invalid week %v", bad)
		}
	}
	_, err := db.ExecContext(ctx, insert, schema.DemoTenantID, schema.DemoMemberID, "{1,0,0,0,0,0,1440}")
	must(t, err)
}
