package metrics

import (
	"context"
	"database/sql"
	"math"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

type flowTestWorld struct {
	db             *sql.DB
	tenantID       string
	foreignTenant  string
	spaceShanghai  string
	spaceNewYork   string
	projectA       string
	projectB       string
	projectPrivate string
	projectNY      string
	admin          metricsquery.Caller
	member         metricsquery.Caller
	restricted     metricsquery.Caller
	outsider       metricsquery.Caller
	foreignMember  metricsquery.Caller
	groupID        string
}

func seedFlowWorld(t *testing.T, db *sql.DB, prefix string) *flowTestWorld {
	t.Helper()
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	w := &flowTestWorld{
		db:             db,
		tenantID:       prefix + "-t1",
		foreignTenant:  prefix + "-t2",
		spaceShanghai:  prefix + "-sh",
		spaceNewYork:   prefix + "-ny",
		projectA:       prefix + "-pa",
		projectB:       prefix + "-pb",
		projectPrivate: prefix + "-ppriv",
		projectNY:      prefix + "-pny",
		groupID:        prefix + "-grp",
	}
	exec(`INSERT INTO tenants (id, name, slug) VALUES ($1, $1, $1), ($2, $2, $2)`, w.tenantID, w.foreignTenant)

	seedMember := func(tenantID, memberID string) metricsquery.Caller {
		uid, err := platformid.NewString()
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO users (id, name) VALUES ($1, $2)`, uid, memberID)
		exec(`INSERT INTO tenant_members (tenant_id, id, user_id, name) VALUES ($1, $2, $3, $2)`, tenantID, memberID, uid)
		sub, err := authz.NewMemberSubject(tenantID, memberID)
		if err != nil {
			t.Fatal(err)
		}
		return metricsquery.MemberCaller(sub)
	}
	w.admin = seedMember(w.tenantID, prefix+"-admin")
	w.member = seedMember(w.tenantID, prefix+"-member")
	w.restricted = seedMember(w.tenantID, prefix+"-restricted")
	w.outsider = seedMember(w.tenantID, prefix+"-outsider")
	w.foreignMember = seedMember(w.foreignTenant, prefix+"-foreign")

	exec(`INSERT INTO spaces (tenant_id, id, name, base_time_zone) VALUES
		($1, $2, $2, 'Asia/Shanghai'),
		($1, $3, $3, 'America/New_York')`,
		w.tenantID, w.spaceShanghai, w.spaceNewYork)
	for _, spaceID := range []string{w.spaceShanghai, w.spaceNewYork} {
		exec(`INSERT INTO space_members (tenant_id, space_id, member_id, role) VALUES
			($1, $2, $3, 'admin'),
			($1, $2, $4, 'member'),
			($1, $2, $5, 'member')`,
			w.tenantID, spaceID, w.admin.Subject.MemberID(), w.member.Subject.MemberID(), w.restricted.Subject.MemberID())
	}

	exec(`INSERT INTO tenant_permission_groups (tenant_id, id, name, space_id) VALUES ($1, $2, $2, $3)`,
		w.tenantID, w.groupID, w.spaceShanghai)
	exec(`INSERT INTO tenant_permission_group_members (tenant_id, group_id, member_id) VALUES ($1, $2, $3)`,
		w.tenantID, w.groupID, w.restricted.Subject.MemberID())

	seedProject := func(projectID, spaceID string, includeMember bool) {
		exec(`INSERT INTO projects (tenant_id, id, name, space_id) VALUES ($1, $2, $2, $3)`, w.tenantID, projectID, spaceID)
		exec(`INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 1, '{}', '{}')`, w.tenantID, projectID)
		exec(`UPDATE projects SET current_config_revision = 1 WHERE (tenant_id, id) = ($1, $2)`, w.tenantID, projectID)
		exec(`INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES ($1, $2, $3, 'admin')`,
			w.tenantID, projectID, w.admin.Subject.MemberID())
		if includeMember {
			exec(`INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES ($1, $2, $3, 'editor'), ($1, $2, $4, 'editor')`,
				w.tenantID, projectID, w.member.Subject.MemberID(), w.restricted.Subject.MemberID())
		}
		exec(`INSERT INTO entity_types (tenant_id, project_id, id, key, name) VALUES ($1, $2, 'task', 'task', 'Task')`, w.tenantID, projectID)
		exec(`INSERT INTO entity_types (tenant_id, project_id, id, key, name, read_group_ids) VALUES ($1, $2, 'secret', 'secret', 'Secret', $3::text[])`,
			w.tenantID, projectID, []string{w.groupID})
		exec(`INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot) VALUES
			($1, $2, 1, 'task', 'default', '{}'),
			($1, $2, 1, 'secret', 'default', '{}')`, w.tenantID, projectID)
	}
	seedProject(w.projectA, w.spaceShanghai, true)
	seedProject(w.projectB, w.spaceShanghai, true)
	seedProject(w.projectPrivate, w.spaceShanghai, false)
	seedProject(w.projectNY, w.spaceNewYork, true)
	return w
}

type seedSpan struct {
	statusID  string
	category  string
	enteredAt time.Time
	exitedAt  *time.Time
	rev       int64
	synthetic bool
}

func (w *flowTestWorld) seedRecordWithSpans(t *testing.T, projectID, typeID string, createdAt time.Time, archivedAt, deletedAt *time.Time, spans []seedSpan) string {
	t.Helper()
	ctx := t.Context()
	id, err := platformid.NewString()
	if err != nil {
		t.Fatal(err)
	}
	currentStatus := "todo"
	maxRev := int64(1)
	if len(spans) > 0 {
		currentStatus = spans[len(spans)-1].statusID
		maxRev = spans[len(spans)-1].rev
	}
	var deletedBy *string
	var recycleStamp *string
	if deletedAt != nil {
		actor := w.admin.Subject.MemberID()
		deletedBy = &actor
		stamp, err := platformid.NewString()
		if err != nil {
			t.Fatal(err)
		}
		recycleStamp = &stamp
	}
	if _, err := w.db.ExecContext(ctx, `INSERT INTO records
		(tenant_id, project_id, id, type_id, title, status, revision, config_revision, flow_key, created_at, updated_at, archived_at, deleted_at, deleted_by_member_id, record_recycle_stamp)
		VALUES ($1, $2, $3, $4, 'Item', $5, $6, 1, 'default', $7, $7, $8, $9, $10, $11::uuid)`,
		w.tenantID, projectID, id, typeID, currentStatus, maxRev, createdAt, archivedAt, deletedAt, deletedBy, recycleStamp); err != nil {
		t.Fatal(err)
	}
	for i, s := range spans {
		if _, err := w.db.ExecContext(ctx, `INSERT INTO metric_work_item_status_spans
			(tenant_id, project_id, record_id, seq, type_id, status_id, status_category, entered_at, exited_at, entered_revision, synthetic)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			w.tenantID, projectID, id, i+1, typeID, s.statusID, s.category, s.enteredAt, s.exitedAt, s.rev, s.synthetic); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func ptrTime(tm time.Time) *time.Time { return &tm }

func assertApproxFloat(t *testing.T, label string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %v", label, want)
	}
	if math.Abs(*got-want) > 1e-6 {
		t.Fatalf("%s = %v, want %v", label, *got, want)
	}
}

func TestFlowMetricsTimeZonesDSTAndBucketsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	w := seedFlowWorld(t, db, "flow-tz")

	// 1. Asia/Shanghai (+08:00): 2026-05-01T16:30:00Z is 2026-05-02 00:30+08.
	//    2026-05-01T15:30:00Z is 2026-05-01 23:30+08.
	tDay1Late := time.Date(2026, 5, 1, 15, 30, 0, 0, time.UTC)
	tDay2Early := time.Date(2026, 5, 1, 16, 30, 0, 0, time.UTC)
	tDay4Mid := time.Date(2026, 5, 4, 2, 0, 0, 0, time.UTC) // 2026-05-04 10:00+08 (running bucket now)

	w.seedRecordWithSpans(t, w.projectA, "task", tDay1Late, nil, nil, []seedSpan{
		{statusID: "todo", category: "todo", enteredAt: tDay1Late, exitedAt: ptrTime(tDay2Early), rev: 1},
		{statusID: "done", category: "done", enteredAt: tDay2Early, exitedAt: nil, rev: 2},
	})
	// Item created at running bucket present moment (2026-05-04 10:00+08).
	w.seedRecordWithSpans(t, w.projectA, "task", tDay4Mid, nil, nil, []seedSpan{
		{statusID: "doing", category: "in_progress", enteredAt: tDay4Mid, exitedAt: nil, rev: 1},
	})
	// Item in the future (after now) must not count in the running bucket.
	tFuture := tDay4Mid.Add(2 * time.Hour)
	w.seedRecordWithSpans(t, w.projectA, "task", tFuture, nil, nil, []seedSpan{
		{statusID: "todo", category: "todo", enteredAt: tFuture, exitedAt: nil, rev: 1},
	})

	svc := NewServiceWithClock(platformdb.NewTxManager(db), func() time.Time { return tDay4Mid })
	res, err := svc.QueryFlowMetrics(ctx, w.admin, w.spaceShanghai, metricsquery.FlowMetricsQueryInput{
		ProjectIDs:  []string{w.projectA},
		From:        "2026-04-30",
		To:          "2026-05-06", // 05-05 and 05-06 are future and must be omitted
		Granularity: "day",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.TimeZone != "Asia/Shanghai" {
		t.Fatalf("timeZone = %q, want Asia/Shanghai", res.TimeZone)
	}
	// Buckets: 04-30 (empty), 05-01, 05-02, 05-03 (empty transitions, carries state), 05-04 (running). No 05-05/05-06.
	if len(res.Buckets) != 5 {
		t.Fatalf("buckets = %d, want 5: %+v", len(res.Buckets), res.Buckets)
	}
	wantSH := []metricsquery.FlowMetricsBucket{
		{Start: "2026-04-30", End: "2026-04-30", Todo: 0, InProgress: 0, Done: 0, Completed: 0},
		{Start: "2026-05-01", End: "2026-05-01", Todo: 1, InProgress: 0, Done: 0, Completed: 0},
		{Start: "2026-05-02", End: "2026-05-02", Todo: 0, InProgress: 0, Done: 1, Completed: 1},
		{Start: "2026-05-03", End: "2026-05-03", Todo: 0, InProgress: 0, Done: 1, Completed: 0},
		{Start: "2026-05-04", End: "2026-05-04", Todo: 0, InProgress: 1, Done: 1, Completed: 0},
	}
	for i, want := range wantSH {
		if res.Buckets[i] != want {
			t.Fatalf("shanghai bucket[%d] = %+v, want %+v", i, res.Buckets[i], want)
		}
	}

	// Week & Month edges in Asia/Shanghai.
	weekRes, err := svc.QueryFlowMetrics(ctx, w.admin, w.spaceShanghai, metricsquery.FlowMetricsQueryInput{
		ProjectIDs: []string{w.projectA}, From: "2026-04-30", To: "2026-05-10", Granularity: "week",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 2026-04-30 (Thu)..2026-05-03 (Sun), then 2026-05-04 (Mon)..2026-05-10 (Sun, running at now).
	if len(weekRes.Buckets) != 2 ||
		weekRes.Buckets[0] != (metricsquery.FlowMetricsBucket{Start: "2026-04-30", End: "2026-05-03", Done: 1, Completed: 1}) ||
		weekRes.Buckets[1] != (metricsquery.FlowMetricsBucket{Start: "2026-05-04", End: "2026-05-10", InProgress: 1, Done: 1}) {
		t.Fatalf("unexpected week buckets: %+v", weekRes.Buckets)
	}
	monthRes, err := svc.QueryFlowMetrics(ctx, w.admin, w.spaceShanghai, metricsquery.FlowMetricsQueryInput{
		ProjectIDs: []string{w.projectA}, From: "2026-04-15", To: "2026-06-15", Granularity: "month",
	})
	if err != nil {
		t.Fatal(err)
	}
	// April (04-15..04-30 empty), May (05-01..05-31 running at 05-04), June omitted as future.
	if len(monthRes.Buckets) != 2 ||
		monthRes.Buckets[0] != (metricsquery.FlowMetricsBucket{Start: "2026-04-15", End: "2026-04-30"}) ||
		monthRes.Buckets[1] != (metricsquery.FlowMetricsBucket{Start: "2026-05-01", End: "2026-05-31", InProgress: 1, Done: 1, Completed: 1}) {
		t.Fatalf("unexpected month buckets: %+v", monthRes.Buckets)
	}

	// 2. America/New_York DST spring-forward (2026-03-08: 23h day, UTC-5 -> UTC-4).
	//    2026-03-09T03:30:00Z = 2026-03-08 23:30 EDT (still Mar 8).
	//    2026-03-09T04:30:00Z = 2026-03-09 00:30 EDT (already Mar 9).
	nyCreated := time.Date(2026, 3, 8, 6, 0, 0, 0, time.UTC)   // Mar 8 01:00 EST
	nyDoneMar8 := time.Date(2026, 3, 9, 3, 30, 0, 0, time.UTC) // Mar 8 23:30 EDT
	nyDoneMar9 := time.Date(2026, 3, 9, 4, 30, 0, 0, time.UTC) // Mar 9 00:30 EDT
	nyNow := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

	w.seedRecordWithSpans(t, w.projectNY, "task", nyCreated, nil, nil, []seedSpan{
		{statusID: "todo", category: "todo", enteredAt: nyCreated, exitedAt: ptrTime(nyDoneMar8), rev: 1},
		{statusID: "done", category: "done", enteredAt: nyDoneMar8, exitedAt: nil, rev: 2},
	})
	w.seedRecordWithSpans(t, w.projectNY, "task", nyCreated, nil, nil, []seedSpan{
		{statusID: "todo", category: "todo", enteredAt: nyCreated, exitedAt: ptrTime(nyDoneMar9), rev: 1},
		{statusID: "done", category: "done", enteredAt: nyDoneMar9, exitedAt: nil, rev: 2},
	})

	nySvc := NewServiceWithClock(platformdb.NewTxManager(db), func() time.Time { return nyNow })
	nyRes, err := nySvc.QueryFlowMetrics(ctx, w.admin, w.spaceNewYork, metricsquery.FlowMetricsQueryInput{
		ProjectIDs: []string{w.projectNY}, From: "2026-03-08", To: "2026-03-09", Granularity: "day",
	})
	if err != nil {
		t.Fatal(err)
	}
	if nyRes.TimeZone != "America/New_York" || len(nyRes.Buckets) != 2 ||
		nyRes.Buckets[0] != (metricsquery.FlowMetricsBucket{Start: "2026-03-08", End: "2026-03-08", Todo: 1, Done: 1, Completed: 1}) ||
		nyRes.Buckets[1] != (metricsquery.FlowMetricsBucket{Start: "2026-03-09", End: "2026-03-09", Done: 2, Completed: 1}) {
		t.Fatalf("unexpected NY DST buckets: %+v", nyRes)
	}

	// 3. America/New_York DST fall-back (2026-11-01: 25h day, UTC-4 -> UTC-5).
	//    2026-11-02T04:30:00Z = 2026-11-01 23:30 EST (still Nov 1).
	//    2026-11-02T05:30:00Z = 2026-11-02 00:30 EST (already Nov 2).
	fbCreated := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)
	fbDoneNov1 := time.Date(2026, 11, 2, 4, 30, 0, 0, time.UTC)
	fbDoneNov2 := time.Date(2026, 11, 2, 5, 30, 0, 0, time.UTC)
	fbNow := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)

	w.seedRecordWithSpans(t, w.projectNY, "task", fbCreated, nil, nil, []seedSpan{
		{statusID: "todo", category: "todo", enteredAt: fbCreated, exitedAt: ptrTime(fbDoneNov1), rev: 1},
		{statusID: "done", category: "done", enteredAt: fbDoneNov1, exitedAt: nil, rev: 2},
	})
	w.seedRecordWithSpans(t, w.projectNY, "task", fbCreated, nil, nil, []seedSpan{
		{statusID: "todo", category: "todo", enteredAt: fbCreated, exitedAt: ptrTime(fbDoneNov2), rev: 1},
		{statusID: "done", category: "done", enteredAt: fbDoneNov2, exitedAt: nil, rev: 2},
	})
	fbSvc := NewServiceWithClock(platformdb.NewTxManager(db), func() time.Time { return fbNow })
	fbRes, err := fbSvc.QueryFlowMetrics(ctx, w.admin, w.spaceNewYork, metricsquery.FlowMetricsQueryInput{
		ProjectIDs: []string{w.projectNY}, From: "2026-11-01", To: "2026-11-02", Granularity: "day",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(fbRes.Buckets) != 2 ||
		fbRes.Buckets[0].Completed != 1 || fbRes.Buckets[0].Todo != 1 || fbRes.Buckets[0].Done != 3 ||
		fbRes.Buckets[1].Completed != 1 || fbRes.Buckets[1].Todo != 0 || fbRes.Buckets[1].Done != 4 {
		t.Fatalf("unexpected NY fall-back DST buckets: %+v", fbRes.Buckets)
	}
}

func TestFlowMetricsPercentilesVisibilityLifecycleAndErrorsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	w := seedFlowWorld(t, db, "flow-sec")

	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)

	// Four completed items with known lead hours [10, 20, 30, 40] -> avg=25, p50=25, p85=35.5.
	// Three of them entered in_progress with cycle hours [4, 8, 12] -> avg=8, p50=8, p85=10.8.
	// The 4th skipped in_progress (lead time only).
	specs := []struct {
		leadH  time.Duration
		cycleH time.Duration // 0 means skipped in_progress
	}{
		{10 * time.Hour, 4 * time.Hour},
		{20 * time.Hour, 8 * time.Hour},
		{30 * time.Hour, 12 * time.Hour},
		{40 * time.Hour, 0},
	}
	for _, sp := range specs {
		doneAt := base.Add(sp.leadH)
		if sp.cycleH > 0 {
			ipAt := doneAt.Add(-sp.cycleH)
			w.seedRecordWithSpans(t, w.projectA, "task", base, nil, nil, []seedSpan{
				{statusID: "todo", category: "todo", enteredAt: base, exitedAt: ptrTime(ipAt), rev: 1},
				{statusID: "doing", category: "in_progress", enteredAt: ipAt, exitedAt: ptrTime(doneAt), rev: 2},
				{statusID: "done", category: "done", enteredAt: doneAt, exitedAt: nil, rev: 3},
			})
		} else {
			w.seedRecordWithSpans(t, w.projectA, "task", base, nil, nil, []seedSpan{
				{statusID: "todo", category: "todo", enteredAt: base, exitedAt: ptrTime(doneAt), rev: 1},
				{statusID: "done", category: "done", enteredAt: doneAt, exitedAt: nil, rev: 2},
			})
		}
	}

	// Reopened item (left done again) -> NOT completed, counts as inProgress.
	w.seedRecordWithSpans(t, w.projectA, "task", base, nil, nil, []seedSpan{
		{statusID: "todo", category: "todo", enteredAt: base, exitedAt: ptrTime(base.Add(2 * time.Hour)), rev: 1},
		{statusID: "done", category: "done", enteredAt: base.Add(2 * time.Hour), exitedAt: ptrTime(base.Add(5 * time.Hour)), rev: 2},
		{statusID: "doing", category: "in_progress", enteredAt: base.Add(5 * time.Hour), exitedAt: nil, rev: 3},
	})

	// Synthetic item in projectB.
	w.seedRecordWithSpans(t, w.projectB, "task", base, nil, nil, []seedSpan{
		{statusID: "todo", category: "todo", enteredAt: base.Add(time.Hour), exitedAt: nil, rev: 1, synthetic: true},
	})

	// Restricted-type item (visible to restricted group member & admin, hidden from regular member).
	w.seedRecordWithSpans(t, w.projectA, "secret", base, nil, nil, []seedSpan{
		{statusID: "todo", category: "todo", enteredAt: base, exitedAt: nil, rev: 1},
	})

	// Archived and soft-deleted items must be excluded completely.
	w.seedRecordWithSpans(t, w.projectA, "task", base, ptrTime(base.Add(time.Hour)), nil, []seedSpan{
		{statusID: "done", category: "done", enteredAt: base, exitedAt: nil, rev: 1},
	})
	w.seedRecordWithSpans(t, w.projectA, "task", base, nil, ptrTime(base.Add(time.Hour)), []seedSpan{
		{statusID: "done", category: "done", enteredAt: base, exitedAt: nil, rev: 1},
	})

	svc := NewServiceWithClock(platformdb.NewTxManager(db), func() time.Time { return now })
	input := metricsquery.FlowMetricsQueryInput{
		ProjectIDs:  []string{w.projectA, w.projectB},
		From:        "2026-06-01",
		To:          "2026-06-05",
		Granularity: "month",
	}

	// Regular member: cannot see restricted 'secret' item; archived and deleted items gone.
	memberRes, err := svc.QueryFlowMetrics(ctx, w.member, w.spaceShanghai, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(memberRes.Buckets) != 1 ||
		memberRes.Buckets[0].Todo != 1 || // only synthetic todo in projectB
		memberRes.Buckets[0].InProgress != 1 || // reopened item
		memberRes.Buckets[0].Done != 4 || // 4 active completed items (archived & deleted excluded)
		memberRes.Buckets[0].Completed != 4 {
		t.Fatalf("unexpected member buckets: %+v", memberRes.Buckets)
	}
	if memberRes.Cycle.Count != 4 || memberRes.SyntheticItems != 1 {
		t.Fatalf("unexpected member cycle/synthetic: %+v / %d", memberRes.Cycle, memberRes.SyntheticItems)
	}
	assertApproxFloat(t, "lead.average", memberRes.Cycle.LeadHours.Average, 25.0)
	assertApproxFloat(t, "lead.p50", memberRes.Cycle.LeadHours.P50, 25.0)
	assertApproxFloat(t, "lead.p85", memberRes.Cycle.LeadHours.P85, 35.5)
	assertApproxFloat(t, "cycle.average", memberRes.Cycle.CycleHours.Average, 8.0)
	assertApproxFloat(t, "cycle.p50", memberRes.Cycle.CycleHours.P50, 8.0)
	assertApproxFloat(t, "cycle.p85", memberRes.Cycle.CycleHours.P85, 10.8)

	// Restricted group member: sees the 'secret' item (Todo = 2 instead of 1).
	restrictedRes, err := svc.QueryFlowMetrics(ctx, w.restricted, w.spaceShanghai, input)
	if err != nil {
		t.Fatal(err)
	}
	if restrictedRes.Buckets[0].Todo != 2 {
		t.Fatalf("restricted member todo = %d, want 2", restrictedRes.Buckets[0].Todo)
	}

	// The answer is current up to the oldest event that the spans of a project miss.
	currentThrough := func(want *time.Time) {
		t.Helper()
		res, err := svc.QueryFlowMetrics(ctx, w.member, w.spaceShanghai, input)
		if err != nil {
			t.Fatal(err)
		}
		if (res.CurrentThrough == nil) != (want == nil) || (want != nil && !res.CurrentThrough.Equal(*want)) {
			t.Fatalf("currentThrough = %v, want %v", res.CurrentThrough, want)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO metric_status_span_progress (tenant_id, project_id, last_sequence, backfilled_at) VALUES ($1, $2, 4, $3)`, w.tenantID, w.projectA, base)
	currentThrough(nil)
	exec(`INSERT INTO metric_status_span_progress (tenant_id, project_id, last_sequence, backfilled_at) VALUES ($1, $2, 0, $3)`, w.tenantID, w.projectB, base)
	exec(`INSERT INTO event_relay_streams (tenant_id, scope_kind, scope_id, last_sequence) VALUES ($1, 'project', $2, 6)`, w.tenantID, w.projectA)
	exec(`INSERT INTO event_relay_queue (tenant_id, scope_kind, scope_id, stream_sequence, event_id, event_type, schema_version, occurred_at) VALUES
		($1, 'project', $2, 4, 'flow-seen', 'work_item.created', 1, $3),
		($1, 'project', $2, 5, 'flow-other', 'work_item.updated', 1, $3),
		($1, 'project', $2, 6, 'flow-missed', 'work_item.status_changed', 1, $4)`, w.tenantID, w.projectA, base, base.Add(time.Hour))
	currentThrough(ptrTime(base.Add(time.Hour)))

	// Type filter works.
	secretOnly := input
	secretOnly.TypeIDs = []string{"secret"}
	memberSecret, err := svc.QueryFlowMetrics(ctx, w.member, w.spaceShanghai, secretOnly)
	if err != nil {
		t.Fatal(err)
	}
	if memberSecret.Buckets[0].Todo != 0 || memberSecret.Cycle.Count != 0 || memberSecret.Cycle.LeadHours.Average != nil {
		t.Fatalf("regular member saw restricted type: %+v", memberSecret)
	}
	restrictedSecret, err := svc.QueryFlowMetrics(ctx, w.restricted, w.spaceShanghai, secretOnly)
	if err != nil {
		t.Fatal(err)
	}
	if restrictedSecret.Buckets[0].Todo != 1 {
		t.Fatalf("restricted group member missed secret type: %+v", restrictedSecret)
	}

	// Authorization errors: foreign organization, space outsider, unreadable project, application token.
	if _, err := svc.QueryFlowMetrics(ctx, w.foreignMember, w.spaceShanghai, input); !errs.HasCode(err, "space_not_found") {
		t.Fatalf("foreign org got %v, want space_not_found", err)
	}
	if _, err := svc.QueryFlowMetrics(ctx, w.outsider, w.spaceShanghai, input); !errs.HasCode(err, "space_not_found") {
		t.Fatalf("space outsider got %v, want space_not_found", err)
	}
	unreadableProject := input
	unreadableProject.ProjectIDs = []string{w.projectA, w.projectPrivate}
	if _, err := svc.QueryFlowMetrics(ctx, w.member, w.spaceShanghai, unreadableProject); !errs.HasCode(err, "project_not_found") {
		t.Fatalf("unreadable project got %v, want project_not_found", err)
	}
	appSub, err := authz.NewInstallationSubject(w.tenantID, "app-1", "inst-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.QueryFlowMetrics(ctx, metricsquery.InstallationCaller(appSub, [32]byte{1}), w.spaceShanghai, input); !errs.HasCode(err, "application_operation_forbidden") {
		t.Fatalf("application caller got %v, want application_operation_forbidden", err)
	}

	// Limits and wrong input validation.
	tooManyProjects := make([]string, 21)
	for i := range tooManyProjects {
		tooManyProjects[i] = "proj-" + string(rune('a'+i))
	}
	badInputs := []struct {
		name    string
		spaceID string
		in      metricsquery.FlowMetricsQueryInput
		code    string
	}{
		{"invalid space", "bad space", input, "invalid_space"},
		{"empty projects", w.spaceShanghai, metricsquery.FlowMetricsQueryInput{From: "2026-06-01", To: "2026-06-02", Granularity: "day"}, "invalid_flow_metrics_query"},
		{"21 projects", w.spaceShanghai, metricsquery.FlowMetricsQueryInput{ProjectIDs: tooManyProjects, From: "2026-06-01", To: "2026-06-02", Granularity: "day"}, "invalid_flow_metrics_query"},
		{"duplicate projects", w.spaceShanghai, metricsquery.FlowMetricsQueryInput{ProjectIDs: []string{w.projectA, w.projectA}, From: "2026-06-01", To: "2026-06-02", Granularity: "day"}, "invalid_flow_metrics_query"},
		{"empty typeIds slice", w.spaceShanghai, metricsquery.FlowMetricsQueryInput{ProjectIDs: []string{w.projectA}, TypeIDs: []string{}, From: "2026-06-01", To: "2026-06-02", Granularity: "day"}, "invalid_flow_metrics_query"},
		{"from after to", w.spaceShanghai, metricsquery.FlowMetricsQueryInput{ProjectIDs: []string{w.projectA}, From: "2026-06-05", To: "2026-06-01", Granularity: "day"}, "invalid_flow_metrics_query"},
		{"367 days", w.spaceShanghai, metricsquery.FlowMetricsQueryInput{ProjectIDs: []string{w.projectA}, From: "2025-06-01", To: "2026-06-02", Granularity: "day"}, "invalid_flow_metrics_query"},
		{"bad granularity", w.spaceShanghai, metricsquery.FlowMetricsQueryInput{ProjectIDs: []string{w.projectA}, From: "2026-06-01", To: "2026-06-02", Granularity: "quarter"}, "invalid_flow_metrics_query"},
		{"bad date format", w.spaceShanghai, metricsquery.FlowMetricsQueryInput{ProjectIDs: []string{w.projectA}, From: "2026-02-30", To: "2026-03-01", Granularity: "day"}, "invalid_flow_metrics_query"},
	}
	for _, tc := range badInputs {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.QueryFlowMetrics(context.Background(), w.admin, tc.spaceID, tc.in); !errs.HasCode(err, tc.code) {
				t.Fatalf("got %v, want code %s", err, tc.code)
			}
		})
	}
}
