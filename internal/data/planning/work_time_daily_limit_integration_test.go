package planning_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkTimeDailyLimitOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	author := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "登记上限验证")
	must(t, err)
	release := publishPlanTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{ID: "entry", Key: "entry", Name: "日常事务"}}})
	type destination struct{ projectID, recordID string }
	create := func(name string) destination {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, author.MemberID, "editor")
		must(t, err)
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "entry", Title: name}, "")
		must(t, err)
		return destination{projectID: project.ID, recordID: record.ID}
	}
	first, second := create("容量项目一"), create("容量项目二")
	log := func(target destination, date string, minutes int, key string) (planningfixture.WorkTimeEntry, error) {
		return repo.Planning.CreateWorkTimeEntry(ctx, testSubject(author), author.RequestID, target.projectID, target.recordID, planningfixture.CreateWorkTimeEntryInput{
			WorkDate: date, Minutes: minutes,
		}, key)
	}
	correct := func(target destination, entry planningfixture.WorkTimeEntry, date string, minutes int, note string) (planningfixture.WorkTimeEntry, error) {
		return repo.Planning.UpdateWorkTimeEntry(ctx, testSubject(author), author.RequestID, target.projectID, target.recordID, entry.ID, planningfixture.UpdateWorkTimeEntryInput{
			Revision: entry.Revision, WorkDate: date, Minutes: minutes, Description: note,
		})
	}
	void := func(target destination, entry planningfixture.WorkTimeEntry) {
		t.Helper()
		_, err := repo.Planning.VoidWorkTimeEntry(ctx, testSubject(author), author.RequestID, target.projectID, target.recordID, entry.ID, entry.Revision)
		must(t, err)
	}
	limitError := func(err error) {
		t.Helper()
		requireDomainError(t, err, http.StatusConflict, "work_time_daily_limit_exceeded")
	}

	const monday = "2026-12-07"
	const wednesday = "2026-12-09"
	const sunday = "2026-12-13"
	firstEntry, err := log(first, monday, 800, "before-limit-first")
	must(t, err)
	secondEntry, err := log(second, monday, 500, "before-limit-second")
	must(t, err)
	calendar, err := repo.Planning.TenantWorkCalendar(ctx, testSubject(author))
	must(t, err)
	if calendar.DailyWorkTimeLimitMinutes != nil {
		t.Fatalf("tenant unexpectedly had a default cap: %+v", calendar)
	}
	limit := 600
	calendar.DailyWorkTimeLimitMinutes = &limit
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(author), author.RequestID, calendar)
	requireStatus(t, err, http.StatusForbidden)
	calendar, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, calendar)
	must(t, err)
	if calendar.DailyWorkTimeLimitMinutes == nil || *calendar.DailyWorkTimeLimitMinutes != limit {
		t.Fatalf("tenant admin update did not persist the daily cap: %+v", calendar)
	}
	previousClient := calendar
	previousClient.DailyWorkTimeLimitMinutes = nil
	retained, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, previousClient)
	must(t, err)
	if retained.Revision != calendar.Revision || retained.DailyWorkTimeLimitMinutes == nil || *retained.DailyWorkTimeLimitMinutes != limit {
		t.Fatalf("omitting the limit reset a configured policy: %+v", retained)
	}
	receipt, err := log(first, monday, 800, "before-limit-first")
	must(t, err)
	if receipt.ID != firstEntry.ID || receipt.Minutes != 800 || receipt.Revision != 1 {
		t.Fatalf("old creation receipt was re-evaluated against the new cap: %+v", receipt)
	}
	_, err = log(first, monday, 1, "above-lowered-limit")
	limitError(err)
	_, err = correct(first, firstEntry, monday, 801, "")
	limitError(err)
	firstEntry, err = correct(first, firstEntry, monday, 800, "仅更正说明")
	must(t, err)
	firstEntry, err = correct(first, firstEntry, monday, 700, "逐步调低")
	must(t, err)
	void(second, secondEntry)
	firstEntry, err = correct(first, firstEntry, monday, 500, "回到上限内")
	must(t, err)
	_, err = correct(first, firstEntry, monday, 600, "同日只计算差额")
	must(t, err)
	_, err = log(second, monday, 1, "exact-limit")
	limitError(err)

	_, err = log(first, wednesday, 350, "parallel-baseline")
	must(t, err)
	type submission struct {
		target destination
		key    string
		entry  planningfixture.WorkTimeEntry
		err    error
	}
	start := make(chan struct{})
	results := make(chan submission, 2)
	barrier, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer barrier.Rollback()
	_, err = barrier.ExecContext(ctx, `SELECT pg_advisory_xact_lock(20261128,hashtext(jsonb_build_array($1::text,$2::text)::text))`,
		author.TenantID, author.MemberID)
	must(t, err)
	for i, target := range []destination{first, second} {
		go func() {
			<-start
			key := []string{"parallel-first", "parallel-second"}[i]
			value, err := log(target, wednesday, 200, key)
			results <- submission{target: target, key: key, entry: value, err: err}
		}()
	}
	close(start)
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks
			WHERE locktype='advisory' AND classid=20261128::oid AND objsubid=2 AND NOT granted
			AND database=(SELECT oid FROM pg_database WHERE datname=current_database())`).Scan(&waiting))
		if waiting == 2 {
			break
		}
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatal("cross-project writers did not both wait on the member's capacity lock")
		}
	}
	must(t, barrier.Commit())
	one, two := <-results, <-results
	if one.err != nil {
		one, two = two, one
	}
	must(t, one.err)
	limitError(two.err)
	void(one.target, one.entry)
	_, err = log(two.target, wednesday, 200, two.key)
	must(t, err)

	_, err = log(second, sunday, 550, "work-on-holiday")
	must(t, err)
	toMove, err := log(first, "2026-12-11", 60, "move-entry")
	must(t, err)
	_, err = correct(first, toMove, sunday, 60, "目标日期已接近上限")
	limitError(err)
	_, err = correct(first, toMove, sunday, 40, "调整后满足目标日期上限")
	must(t, err)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(admin), second.projectID, author.MemberID))
	_, err = log(first, sunday, 11, "hidden-work-still-counts")
	limitError(err)
	_, err = log(first, sunday, 10, "last-visible-minutes")
	must(t, err)
	summary, err := repo.Planning.MyWorkTime(ctx, testSubject(author), planningfixture.WorkTimeEntryListInput{StartDate: sunday, EndDate: sunday})
	must(t, err)
	if summary.TotalActualMinutes != 50 || summary.EntryCount != 2 || summary.DailyWorkTimeLimitMinutes == nil || *summary.DailyWorkTimeLimitMinutes != limit {
		t.Fatalf("personal read should display the configured cap and only visible work: %+v", summary)
	}
	uncapped := 0
	calendar.DailyWorkTimeLimitMinutes = &uncapped
	cleared, err := repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, calendar)
	must(t, err)
	if cleared.DailyWorkTimeLimitMinutes != nil || cleared.Revision != calendar.Revision+1 {
		t.Fatalf("explicit zero did not remove the cap: %+v", cleared)
	}
	_, err = log(first, sunday, 90, "after-clear")
	must(t, err)
}
