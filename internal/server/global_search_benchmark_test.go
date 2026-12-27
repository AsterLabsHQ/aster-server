package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/searchfixture"
)

const (
	roughSearchMemberCount  = 1000
	roughSearchSpaceCount   = 20
	roughSearchProjectCount = 200
	roughSearchRecordCount  = 200_000
	roughSearchLargest      = 50_000
	roughSearchReindexCount = 10_000
	roughSearchReader       = "search-member-0001"
)

func searchWorkItemGroup(t *testing.T, result searchfixture.GlobalSearchResult) searchfixture.SearchGroup {
	t.Helper()
	for _, group := range result.Groups {
		if group.Category == searchfixture.SearchWorkItems {
			return group
		}
	}
	t.Fatalf("work item search group missing: %+v", result.Groups)
	return searchfixture.SearchGroup{}
}

func TestGlobalSearchRoughPerformanceOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()
	var planTrace *roughSearchPlanTrace
	var tracer pgx.QueryTracer
	if os.Getenv("ONES_SEARCH_BENCH_EXPLAIN") == "1" {
		planTrace = &roughSearchPlanTrace{}
		tracer = planTrace
	}
	db := openBlankSearchBenchmarkDB(t, ctx, tracer)
	search := searchfixture.New(db)
	var pgVersion, locale string
	must(t, db.QueryRowContext(ctx, `SELECT current_setting('server_version'),datctype
		FROM pg_catalog.pg_database WHERE datname=current_database()`).Scan(&pgVersion, &locale))
	t.Logf("search_benchmark_database postgres=%q locale=%q", pgVersion, locale)
	start := time.Now()
	reader, largest, rebuild := seedRoughSearchBenchmark(t, ctx, db)
	t.Logf("search_benchmark_seed_ms=%.3f", roughSearchMilliseconds(time.Since(start)))

	start = time.Now()
	indexed, err := searchfixture.NewWriteService(db).ReindexSearch(ctx, "")
	must(t, err)
	if indexed.Projects != roughSearchProjectCount || indexed.Records != roughSearchRecordCount {
		t.Fatalf("initial search index rebuilt unexpected sources: %+v", indexed)
	}
	t.Logf("search_benchmark_initial_index_ms=%.3f", roughSearchMilliseconds(time.Since(start)))
	var titles, descriptionFragments, commentFragments, activeRecords int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE fragment_kind='title'),
		count(*) FILTER (WHERE fragment_kind='description'),
		count(*) FILTER (WHERE fragment_kind='comment'),
		(SELECT count(*) FROM records WHERE tenant_id=$1 AND deleted_at IS NULL)
		FROM search_documents WHERE tenant_id=$1 AND object_kind='work_item'`, reader.TenantID).
		Scan(&titles, &descriptionFragments, &commentFragments, &activeRecords))
	if titles != activeRecords || descriptionFragments == 0 || commentFragments == 0 {
		t.Fatalf("incorrect indexed corpus: titles=%d live=%d descriptions=%d comments=%d",
			titles, activeRecords, descriptionFragments, commentFragments)
	}
	t.Logf("search_benchmark_index_documents titles=%d descriptions=%d comments=%d", titles, descriptionFragments, commentFragments)
	for _, id := range []int{1, 20} {
		_, err = newWorkItemTestService(db).Record(ctx, workItemActorForAPITest(t, reader), largest.ID, roughSearchRecordID(id))
		must(t, err)
	}
	_, err = newWorkItemTestService(db).Record(ctx, workItemActorForAPITest(t, reader), largest.ID, roughSearchRecordID(10))
	var failure *errs.Error
	if !errors.As(err, &failure) || failure.Status != http.StatusNotFound {
		t.Fatalf("restricted record lookup returned %v, want %d", err, http.StatusNotFound)
	}

	start = time.Now()
	reindexed, err := searchfixture.NewWriteService(db).ReindexSearch(ctx, rebuild.ID)
	reindexElapsed := time.Since(start)
	must(t, err)
	if reindexed.Projects != 1 || reindexed.Records != roughSearchReindexCount {
		t.Fatalf("unexpected measured reindex sources: %+v", reindexed)
	}
	t.Logf("search_benchmark_reindex records=%d elapsed_ms=%.3f target_ms=30000", reindexed.Records, roughSearchMilliseconds(reindexElapsed))
	_, err = db.ExecContext(ctx, `ANALYZE`)
	must(t, err)
	if planTrace != nil {
		explainRoughSearch(t, ctx, db, search, reader, planTrace)
	}

	for _, scenario := range []roughSearchScenario{
		{name: "suggest_short_title", query: "接口", suggest: true, targetMs: 150},
		{name: "suggest_pinyin_initials", query: "jkps", suggest: true, targetMs: 150},
		{name: "search_first_page", query: "接口评审", targetMs: 400},
		{name: "search_description_first_page", query: "连通依赖证据", targetMs: 400},
		{name: "search_comment_first_page", query: "检索批注意见", targetMs: 400},
		{name: "search_dense_first_page", query: "容量密集", targetMs: 400},
		{name: "search_dense_work_items_only", query: "容量密集", categories: []string{searchfixture.SearchWorkItems}, targetMs: 400},
	} {
		measureRoughSearch(t, ctx, search, reader, scenario)
	}
}

func seedRoughSearchBenchmark(t *testing.T, ctx context.Context, db *sql.DB) (testworld.Actor, definitionmodel.Project, definitionmodel.Project) {
	t.Helper()
	tenant, err := newIdentityTestService(db).CreateTenant(ctx, identityfixture.CreateTenantInput{
		Slug: "search-bench", Name: "搜索容量样本", OwnerLogin: "search-bench-admin", OwnerName: "搜索容量管理员",
	})
	must(t, err)
	admin := testworld.Actor{TenantID: tenant.TenantID, MemberID: tenant.MemberID}
	reader := testworld.Actor{TenantID: tenant.TenantID, MemberID: roughSearchReader}
	_, err = db.ExecContext(ctx, `WITH fixture AS MATERIALIZED (
		SELECT 'search-member-' || lpad(member.n::text,4,'0') AS member_id,
			('0199e000-0000-7000-8000-' || lpad(to_hex(member.n),12,'0'))::uuid AS user_id,
			'合成成员 ' || member.n AS name
		FROM generate_series(1,$2::int) AS member(n)
	), accounts AS (
		INSERT INTO users (id,name) SELECT user_id,name FROM fixture RETURNING id
	)
	INSERT INTO tenant_members (tenant_id,id,user_id)
	SELECT $1,fixture.member_id,accounts.id FROM fixture JOIN accounts ON accounts.id=fixture.user_id`,
		admin.TenantID, roughSearchMemberCount-1)
	must(t, err)
	definitions := newDefinitionTestService(db, nil)
	adminActor := definitionActorForAPITest(t, admin)
	spaces := make([]definitionmodel.Space, 0, roughSearchSpaceCount)
	for index := range roughSearchSpaceCount {
		space, err := definitions.CreateSpace(ctx, adminActor, fmt.Sprintf("搜索基准空间 %02d", index+1))
		must(t, err)
		spaces = append(spaces, space)
	}

	bindings := []configmodel.ProjectFieldBinding{
		{FieldID: "description"}, {FieldID: "internal", ReadRoleIDs: []string{"reviewer"}},
	}
	definition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "case", Key: "case", Name: "业务事项", FieldBindings: bindings, RoleIDs: []string{"reviewer"}},
			{ID: "private-case", Key: "private-case", Name: "暂限参与人", Visibility: "participants",
				FieldBindings: bindings, RoleIDs: []string{"reviewer"}},
		},
		Fields: []configmodel.ProjectField{
			{ID: "description", Key: "description", Name: "说明", Kind: "rich_text"},
			{ID: "internal", Key: "internal", Name: "内部评审", Kind: "text"},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审人"}},
	}
	var largest, rebuild definitionmodel.Project
	nextRecord := 1
	for index := range roughSearchProjectCount {
		project, err := definitions.CreateProject(ctx, adminActor, configmodel.CreateProjectInput{
			Name: fmt.Sprintf("搜索基准项目 %03d", index+1), SpaceID: spaces[index%len(spaces)].ID,
		})
		must(t, err)
		config, err := publishAPITestDefinition(ctx, definitions, adminActor, project.ID, definition)
		must(t, err)
		count := 707
		switch {
		case index == 0:
			largest, count = project, roughSearchLargest
		case index == 1:
			rebuild, count = project, roughSearchReindexCount
		case index < 16:
			count++
		}
		readerProject := index == 1 || (index%2 == 0 && index != roughSearchProjectCount-2)
		_, err = db.ExecContext(ctx, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
			SELECT $1,$2,'search-member-' || lpad(candidate.n::text,4,'0'),'viewer'
			FROM generate_series(1,$3::int) AS candidate(n)
			WHERE (candidate.n=1 AND $4::bool) OR (candidate.n>1 AND (candidate.n-2)%$5::int=$6::int)`,
			admin.TenantID, project.ID, roughSearchMemberCount-1, readerProject, roughSearchProjectCount, index)
		must(t, err)
		seedRoughSearchProject(t, ctx, db, admin, project.ID, config.Revision, readerProject, nextRecord, count)
		nextRecord += count
	}
	var projects, spaceCount, members, projectGrants, records, largestCount int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM projects WHERE tenant_id=$1),
		(SELECT count(*) FROM spaces WHERE tenant_id=$1),
		(SELECT count(*) FROM tenant_members WHERE tenant_id=$1),
		(SELECT count(*) FROM project_members WHERE (tenant_id,member_id)=($1,$2)),
		(SELECT count(*) FROM records WHERE tenant_id=$1),
		(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$3))`, admin.TenantID, reader.MemberID, largest.ID).
		Scan(&projects, &spaceCount, &members, &projectGrants, &records, &largestCount))
	if projects != roughSearchProjectCount || spaceCount != roughSearchSpaceCount || members != roughSearchMemberCount ||
		projectGrants != 100 || records != roughSearchRecordCount || largestCount != roughSearchLargest {
		t.Fatalf("wrong corpus shape: projects=%d spaces=%d members=%d reader_projects=%d records=%d largest=%d",
			projects, spaceCount, members, projectGrants, records, largestCount)
	}
	t.Logf("search_benchmark_fixture projects=%d spaces=%d members=%d reader_projects=%d records=%d largest=%d",
		projects, spaceCount, members, projectGrants, records, largestCount)
	return reader, largest, rebuild
}

func roughSearchRecordID(index int) string {
	return fmt.Sprintf("0199e001-0000-7000-8000-%012x", index)
}

func seedRoughSearchProject(t *testing.T, ctx context.Context, db *sql.DB, admin testworld.Actor,
	projectID string, revision int64, readerProject bool, first, count int,
) {
	t.Helper()
	const batchSize = 2500
	for from := first; from < first+count; from += batchSize {
		to := min(from+batchSize, first+count) - 1
		_, err := db.ExecContext(ctx, `WITH fixture AS MATERIALIZED (
			SELECT seed.n,('0199e001-0000-7000-8000-' || lpad(to_hex(seed.n),12,'0'))::uuid AS id,
				timestamptz '2026-01-01 00:00:00+00' + (seed.n%180)*interval '1 day'
					+ (seed.n%86400)*interval '1 second' AS created,
				lpad(seed.n::text,6,'0') AS code
			FROM generate_series($5::int,$6::int) AS seed(n)
		), inserted AS (
			INSERT INTO records (tenant_id,project_id,id,type_id,title,status,attributes,config_revision,flow_key,
				created_by_member_id,created_at,updated_at,archived_at,deleted_at,deleted_by_member_id,record_recycle_stamp,revision)
			SELECT $1,$2,fixture.id,CASE WHEN fixture.n%10=0 THEN 'private-case' ELSE 'case' END,
				(CASE WHEN fixture.n%250=1 THEN '接口评审' WHEN fixture.n%10 IN (2,3) THEN '容量密集' ELSE '日常任务' END)
					|| ' #' || fixture.code,
				CASE WHEN fixture.n%5=0 THEN 'done' WHEN fixture.n%3=0 THEN 'in_progress' ELSE 'todo' END,
				jsonb_build_object('description',
					CASE WHEN fixture.n%127=2 THEN '## 连通依赖证据' ELSE '## 工作安排' END
					|| E'\n\n检查进度、验收记录和 **下阶段** 交付情况。编号 ' || fixture.code)
					|| CASE WHEN fixture.n%4=0 THEN jsonb_build_object('internal','内部评审详情#' || fixture.code)
						ELSE '{}'::jsonb END,
				$4,'',$3,fixture.created,fixture.created + interval '8 hours',
				CASE WHEN fixture.n%31=0 AND fixture.n%53<>0 THEN fixture.created + interval '8 hours' END,
				CASE WHEN fixture.n%53=0 THEN fixture.created + interval '8 hours' END,
				CASE WHEN fixture.n%53=0 THEN $3 END,
				CASE WHEN fixture.n%53=0 THEN gen_random_uuid() END,
				CASE WHEN fixture.n%31=0 OR fixture.n%53=0 THEN 2 ELSE 1 END
			FROM fixture
			RETURNING tenant_id,project_id,id,created_at,deleted_at
		), assignments AS (
			INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id)
			SELECT inserted.tenant_id,inserted.project_id,inserted.id,$8
			FROM inserted JOIN fixture USING (id) WHERE $7::bool AND fixture.n%20=0
		)
		INSERT INTO record_comments (id,tenant_id,project_id,record_id,author_member_id,body,created_at,updated_at)
		SELECT ('0199e002-0000-7000-8000-' || lpad(to_hex(fixture.n),12,'0'))::uuid,
			inserted.tenant_id,inserted.project_id,inserted.id,$3,
			CASE WHEN fixture.n%257=3 THEN '请继续核对 **检索批注意见**。' ELSE '确认完成，后续跟踪补充资料。' END,
			inserted.created_at + interval '1 hour',inserted.created_at + interval '1 hour'
		FROM inserted JOIN fixture USING (id) WHERE fixture.n%5=3 AND inserted.deleted_at IS NULL`,
			admin.TenantID, projectID, admin.MemberID, revision, from, to, readerProject, roughSearchReader)
		must(t, err)
	}
}

type roughSearchScenario struct {
	name, query string
	categories  []string
	suggest     bool
	targetMs    int
}

type roughSearchPlanTrace struct {
	capture bool
	queries []roughSearchCapturedQuery
}

type roughSearchCapturedQuery struct {
	query string
	args  []any
}

func (trace *roughSearchPlanTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if trace.capture && strings.HasPrefix(data.SQL, "WITH search_authorized_projects") {
		trace.queries = append(trace.queries, roughSearchCapturedQuery{
			query: data.SQL, args: slices.Clone(data.Args),
		})
	}
	return ctx
}

func (*roughSearchPlanTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type roughSearchPlanNode struct {
	Type     string                `json:"Node Type"`
	Relation string                `json:"Relation Name"`
	Index    string                `json:"Index Name"`
	Rows     float64               `json:"Actual Rows"`
	Loops    float64               `json:"Actual Loops"`
	Time     float64               `json:"Actual Total Time"`
	Children []roughSearchPlanNode `json:"Plans"`
}

func explainRoughSearch(t *testing.T, ctx context.Context, db *sql.DB, search *searchfixture.Service, reader testworld.Actor, trace *roughSearchPlanTrace) {
	t.Helper()
	trace.queries = nil
	trace.capture = true
	_, err := search.GlobalSearch(ctx, searchfixture.MemberCaller(identityTestSubject(t, reader)), searchfixture.GlobalSearchInput{Query: "容量密集", Categories: []string{searchfixture.SearchWorkItems}})
	trace.capture = false
	if err != nil {
		var failure *errs.Error
		if !errors.As(err, &failure) || failure.Code != "search_timeout" {
			must(t, err)
		}
	}
	if len(trace.queries) == 0 {
		t.Fatal("benchmark could not capture the work item search statement")
	}
	for idx, captured := range trace.queries {
		prefix := fmt.Sprintf("stmt%d_", idx)
		logRoughSearchProfile(t, ctx, db, captured, prefix+"default", "")
		logRoughSearchProfile(t, ctx, db, captured, prefix+"jit_off", "SET LOCAL jit=off")
		logRoughSearchProfile(t, ctx, db, captured, prefix+"work_mem_16mb", "SET LOCAL work_mem='16MB'")
	}
}

func logRoughSearchProfile(t *testing.T, ctx context.Context, db *sql.DB, captured roughSearchCapturedQuery, label, setting string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	must(t, err)
	defer tx.Rollback()
	if setting != "" {
		_, err = tx.ExecContext(ctx, setting)
		must(t, err)
	}
	var raw []byte
	must(t, tx.QueryRowContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+captured.query, captured.args...).Scan(&raw))
	var reports []struct {
		Plan          roughSearchPlanNode
		ExecutionTime float64 `json:"Execution Time"`
		JIT           struct {
			Timing struct{ Total float64 }
		}
	}
	must(t, json.Unmarshal(raw, &reports))
	for _, report := range reports {
		t.Logf("search_benchmark_plan %s execution_ms=%.3f jit_ms=%.3f", label, report.ExecutionTime, report.JIT.Timing.Total)
		if strings.HasSuffix(label, "default") {
			logRoughSearchPlan(t, report.Plan, "")
		}
	}
	must(t, tx.Commit())
}

func logRoughSearchPlan(t *testing.T, node roughSearchPlanNode, indent string) {
	t.Helper()
	if node.Time*node.Loops < 1 {
		return
	}
	t.Logf("search_benchmark_plan %s%s relation=%s index=%s rows=%.0f loops=%.0f total_ms=%.3f",
		indent, node.Type, node.Relation, node.Index, node.Rows, node.Loops, node.Time*node.Loops)
	for _, child := range node.Children {
		logRoughSearchPlan(t, child, indent+"  ")
	}
}

type roughSearchSample struct {
	ElapsedMs         float64 `json:"elapsed_ms"`
	ReturnedWorkItems int     `json:"returned_work_items"`
	VisibleTotal      *int    `json:"visible_total,omitempty"`
	TotalIsLowerBound bool    `json:"total_is_lower_bound,omitempty"`
	Outcome           string  `json:"outcome"`
}

func measureRoughSearch(t *testing.T, ctx context.Context, search *searchfixture.Service, reader testworld.Actor, scenario roughSearchScenario) {
	t.Helper()
	const warmups, samples = 5, 40
	results := make([]roughSearchSample, 0, samples)
	latencies := make([]time.Duration, 0, samples)
	timeoutCount := 0
	for index := range warmups + samples {
		start := time.Now()
		var result searchfixture.GlobalSearchResult
		var err error
		if scenario.suggest {
			result, err = search.SuggestSearch(ctx, searchfixture.MemberCaller(identityTestSubject(t, reader)), scenario.query)
		} else {
			result, err = search.GlobalSearch(ctx, searchfixture.MemberCaller(identityTestSubject(t, reader)), searchfixture.GlobalSearchInput{Query: scenario.query, Categories: scenario.categories})
		}
		elapsed := time.Since(start)
		sample := roughSearchSample{ElapsedMs: roughSearchMilliseconds(elapsed), Outcome: "ok"}
		if err != nil {
			var failure *errs.Error
			if !errors.As(err, &failure) || failure.Code != "search_timeout" {
				t.Fatalf("%s returned an unexpected error: %v", scenario.name, err)
			}
			sample.Outcome = failure.Code
		} else {
			group := searchWorkItemGroup(t, result)
			sample.ReturnedWorkItems, sample.VisibleTotal, sample.TotalIsLowerBound = len(group.Items), group.Total, group.TotalIsLowerBound
			if sample.ReturnedWorkItems == 0 {
				t.Fatalf("%s matched no records in the seeded corpus", scenario.name)
			}
		}
		if index >= warmups {
			if sample.Outcome != "ok" {
				timeoutCount++
			}
			latencies = append(latencies, elapsed)
			results = append(results, sample)
		}
	}
	slices.Sort(latencies)
	percentile := func(p int) float64 {
		return roughSearchMilliseconds(latencies[(len(latencies)*p+99)/100-1])
	}
	report := struct {
		Scenario string              `json:"scenario"`
		Query    string              `json:"query"`
		Warmups  int                 `json:"warmups"`
		Samples  []roughSearchSample `json:"samples"`
		P50Ms    float64             `json:"p50_ms"`
		P95Ms    float64             `json:"p95_ms"`
		P99Ms    float64             `json:"p99_ms"`
		TargetMs int                 `json:"target_ms"`
		Timeouts int                 `json:"timeouts"`
	}{
		Scenario: scenario.name, Query: scenario.query, Warmups: warmups, Samples: results,
		P50Ms: percentile(50), P95Ms: percentile(95), P99Ms: percentile(99), TargetMs: scenario.targetMs, Timeouts: timeoutCount,
	}
	encoded, err := json.Marshal(report)
	must(t, err)
	t.Logf("search_benchmark_read %s", encoded)
}

func roughSearchMilliseconds(elapsed time.Duration) float64 {
	return float64(elapsed) / float64(time.Millisecond)
}

func TestGlobalSearchUnauthorizedIsolationAndPinyinOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
	defer cancel()
	var planTrace *roughSearchPlanTrace
	var tracer pgx.QueryTracer
	if os.Getenv("ONES_SEARCH_BENCH_EXPLAIN") == "1" {
		planTrace = &roughSearchPlanTrace{}
		tracer = planTrace
	}
	db := openBlankSearchBenchmarkDB(t, ctx, tracer)
	search := searchfixture.New(db)

	reader, _, _ := seedRoughSearchBenchmark(t, ctx, db)

	rows, err := db.QueryContext(ctx, `SELECT id FROM projects WHERE tenant_id=$1 ORDER BY id`, reader.TenantID)
	must(t, err)
	var allProjectIDs []string
	for rows.Next() {
		var id string
		must(t, rows.Scan(&id))
		allProjectIDs = append(allProjectIDs, id)
	}
	must(t, rows.Err())
	must(t, rows.Close())
	if len(allProjectIDs) != roughSearchProjectCount {
		t.Fatalf("expected %d projects, got %d", roughSearchProjectCount, len(allProjectIDs))
	}
	auth5 := allProjectIDs[2:7]
	auth20 := allProjectIDs[2:22]
	auth50 := allProjectIDs[2:52]
	unauth148 := allProjectIDs[52:]

	setupReader := func(memberID string, projectIDs []string) testworld.Actor {
		p := testworld.Actor{TenantID: reader.TenantID, MemberID: memberID}
		_, err := db.ExecContext(ctx, `DELETE FROM project_members WHERE tenant_id=$1 AND member_id=$2`, reader.TenantID, memberID)
		must(t, err)
		for _, pid := range projectIDs {
			_, err = db.ExecContext(ctx, `INSERT INTO project_members (tenant_id,project_id,member_id,role) VALUES ($1,$2,$3,'viewer')`,
				reader.TenantID, pid, memberID)
			must(t, err)
		}
		return p
	}
	r5 := setupReader("search-member-0002", auth5)
	r20 := setupReader("search-member-0003", auth20)
	r50 := setupReader("search-member-0004", auth50)

	// Add the substring to every dense record before replacing any title prefixes.
	_, err = db.ExecContext(ctx, `UPDATE records
		SET title = title || ' 密集中段词'
		WHERE tenant_id=$1 AND deleted_at IS NULL AND title LIKE '容量密集%'`, reader.TenantID)
	must(t, err)

	// Each prefix marker has its own 10 records per shared authorized project.
	// Both substring markers use the same 10 records per project.
	_, err = db.ExecContext(ctx, `WITH ranked AS (
		SELECT tenant_id, project_id, id,
			row_number() OVER (PARTITION BY project_id ORDER BY id) AS rn
		FROM records
		WHERE tenant_id=$1 AND deleted_at IS NULL AND archived_at IS NULL AND type_id='case' AND status<>'done'
			AND project_id = ANY($2::text[])
	)
	UPDATE records r
	SET title = CASE WHEN ranked.rn <= 10 THEN '隔离低干扰 中段低干扰 中段高干扰 '
		ELSE '隔离高干扰 ' END || r.title
	FROM ranked
	WHERE (r.tenant_id, r.project_id, r.id) = (ranked.tenant_id, ranked.project_id, ranked.id) AND ranked.rn <= 20`,
		reader.TenantID, auth5)
	must(t, err)

	// ~20.5k unauthorized hits across the 148 projects invisible to r5/r20/r50.
	_, err = db.ExecContext(ctx, `WITH target_unauth AS (
		SELECT tenant_id, project_id, id
		FROM records
		WHERE tenant_id=$1 AND deleted_at IS NULL AND project_id = ANY($2::text[])
			AND title LIKE '容量密集%'
	)
	UPDATE records r
	SET title = '隔离高干扰 前缀中段高干扰 ' || r.title
	FROM target_unauth u
	WHERE (r.tenant_id, r.project_id, r.id) = (u.tenant_id, u.project_id, u.id)`,
		reader.TenantID, unauth148)
	must(t, err)

	_, err = searchfixture.NewWriteService(db).ReindexSearch(ctx, "")
	must(t, err)
	_, err = db.ExecContext(ctx, `ANALYZE`)
	must(t, err)

	if planTrace != nil {
		for _, probe := range []struct {
			label string
			actor testworld.Actor
			query string
		}{
			{"dense_substring", reader, "密集中段词"},
			{"unauth_sub_high_50proj", r50, "中段高干扰"},
		} {
			planTrace.queries = nil
			planTrace.capture = true
			_, err := search.GlobalSearch(ctx, searchfixture.MemberCaller(identityTestSubject(t, probe.actor)), searchfixture.GlobalSearchInput{
				Query: probe.query, Categories: []string{searchfixture.SearchWorkItems},
			})
			planTrace.capture = false
			must(t, err)
			for idx, captured := range planTrace.queries {
				logRoughSearchProfile(t, ctx, db, captured, fmt.Sprintf("%s_stmt%d_default", probe.label, idx), "")
			}
		}
	}

	measure := func(name string, actor testworld.Actor, query string, samples, expectedTotal int) {
		const warmups = 5
		latencies := make([]time.Duration, 0, samples)
		timeouts := 0
		var items, totalVal int
		var lower bool
		for i := range warmups + samples {
			start := time.Now()
			res, err := search.GlobalSearch(ctx, searchfixture.MemberCaller(identityTestSubject(t, actor)), searchfixture.GlobalSearchInput{
				Query: query, Categories: []string{searchfixture.SearchWorkItems},
			})
			elapsed := time.Since(start)
			if err != nil {
				var failure *errs.Error
				if !errors.As(err, &failure) || failure.Code != "search_timeout" {
					t.Fatalf("%s returned unexpected error: %v", name, err)
				}
				if i >= warmups {
					timeouts++
					latencies = append(latencies, elapsed)
				}
				continue
			}
			group := searchWorkItemGroup(t, res)
			if expectedTotal >= 0 {
				actualTotal := -1
				if group.Total != nil {
					actualTotal = *group.Total
				}
				if actualTotal != expectedTotal || group.TotalIsLowerBound {
					t.Fatalf("%s expected %d exact hits, got total=%d lower=%t", name, expectedTotal, actualTotal, group.TotalIsLowerBound)
				}
			}
			if (expectedTotal == 0) != (len(group.Items) == 0) {
				t.Fatalf("%s returned an unexpected page containing %d records", name, len(group.Items))
			}
			if i == warmups+samples-1 {
				items = len(group.Items)
				if group.Total != nil {
					totalVal = *group.Total
				}
				lower = group.TotalIsLowerBound
			}
			if i >= warmups {
				latencies = append(latencies, elapsed)
			}
		}
		if timeouts == samples {
			t.Fatalf("%s timed out in all %d measured requests", name, samples)
		}
		slices.Sort(latencies)
		pct := func(p int) float64 { return roughSearchMilliseconds(latencies[(len(latencies)*p+99)/100-1]) }
		t.Logf("search_benchmark_isolation scenario=%s query=%q n=%d p50_ms=%.2f p95_ms=%.2f p99_ms=%.2f timeouts=%d items=%d total=%d lower=%t",
			name, query, samples, pct(50), pct(95), pct(99), timeouts, items, totalVal, lower)
	}

	measure("dense_substring_tier3", reader, "密集中段词", 25, -1)

	for _, readerCase := range []struct {
		name  string
		actor testworld.Actor
	}{{"5proj", r5}, {"20proj", r20}, {"50proj", r50}} {
		measure("unauth_prefix_low_"+readerCase.name, readerCase.actor, "隔离低干扰", 25, 50)
		measure("unauth_prefix_high_"+readerCase.name, readerCase.actor, "隔离高干扰", 25, 50)
		measure("unauth_sub_low_"+readerCase.name, readerCase.actor, "中段低干扰", 25, 50)
		measure("unauth_sub_high_"+readerCase.name, readerCase.actor, "中段高干扰", 25, 50)
	}

	for _, pinyinCase := range []struct {
		name, query string
		total       int
	}{
		{"pinyin_jkps", "jkps", -1},
		{"pinyin_spaced_4", "j k p s", -1},
		{"pinyin_spaced_2_jk", "j k", 0},
		{"pinyin_spaced_2_rc", "r c", 0},
	} {
		measure(pinyinCase.name, reader, pinyinCase.query, 25, pinyinCase.total)
	}
}
