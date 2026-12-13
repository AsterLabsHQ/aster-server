package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func openSearchBenchmarkDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	db := openBlankSearchBenchmarkDB(t, ctx, nil)
	must(t, pgfixture.SeedDemo(ctx, db))
	return db
}

func openBlankSearchBenchmarkDB(t *testing.T, ctx context.Context, tracer pgx.QueryTracer) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_SEARCH_BENCH_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_SEARCH_BENCH_DATABASE_URL to enable the dedicated search benchmark")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid search benchmark database configuration")
	}
	const benchmarkDatabase = "ones_search_bench"
	if config.Database != benchmarkDatabase {
		t.Fatalf("search benchmarks require database %s", benchmarkDatabase)
	}
	admin := stdlib.OpenDB(*config)
	t.Cleanup(func() { must(t, admin.Close()) })
	var name string
	if err := admin.QueryRowContext(ctx, `SELECT current_database()`).Scan(&name); err != nil || name != benchmarkDatabase {
		t.Fatalf("cannot verify the dedicated %s database", benchmarkDatabase)
	}
	schema := pgfixture.Identifier("ones_search_bench_")
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	isolated := config.Copy()
	isolated.RuntimeParams["search_path"] = schema
	isolated.Tracer = tracer
	db := stdlib.OpenDB(*isolated)
	t.Cleanup(func() { must(t, db.Close()) })
	must(t, platformschema.Migrate(ctx, db))
	return db
}

// Keep this workload runnable on the parent of the search index commit so the
// same calls can measure the write cost before and after index maintenance.
func TestSearchWriteCostOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openSearchBenchmarkDB(t, ctx)
	definitions := newDefinitionTestService(db, nil)
	workItems := newWorkItemTestService(db)
	actor := testworld.Actor{TenantID: platformschema.DemoTenantID, MemberID: platformschema.DemoMemberID}
	owner := definitionActorForAPITest(t, actor)
	space, err := definitions.CreateSpace(ctx, owner, "搜索写入基准空间")
	must(t, err)
	project, err := createDefinedProject(ctx, definitions, owner, configmodel.CreateProjectInput{Name: "搜索索引写入计时", SpaceID: space.ID}, configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{
			ID: "bench_item", Key: "bench_item", Name: "测试工作项",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "notes"}},
		}},
		Fields: []configmodel.ProjectField{{ID: "notes", Key: "notes", Name: "说明", Kind: "text"}},
	})
	must(t, err)

	const warmups, count = 20, 1000
	inputs := make([]workitemmodel.CreateWorkItemInput, warmups+count)
	for index := range inputs {
		inputs[index] = workitemmodel.CreateWorkItemInput{
			TypeID: "bench_item",
			Title:  fmt.Sprintf("接口评审写入 %04d", index),
			Values: map[string]json.RawMessage{"notes": json.RawMessage(`"需要留出设计评审和回归验收时间。"`)},
		}
	}
	for _, input := range inputs[:warmups] {
		_, err := createAPITestRecord(t, workItems, ctx, actor, project.ID, input, "")
		must(t, err)
	}
	durations := make([]time.Duration, 0, count)
	batchStart := time.Now()
	for _, input := range inputs[warmups:] {
		start := time.Now()
		_, err := createAPITestRecord(t, workItems, ctx, actor, project.ID, input, "")
		durations = append(durations, time.Since(start))
		must(t, err)
	}
	elapsed := time.Since(batchStart)
	slices.Sort(durations)
	p95 := durations[(count*95+99)/100-1]
	t.Logf("search_write_cost count=%d warmups=%d total_ms=%.3f p95_ms=%.3f",
		count, warmups, float64(elapsed)/float64(time.Millisecond), float64(p95)/float64(time.Millisecond))
}

func TestSearchUpdateWriteCostOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openSearchBenchmarkDB(t, ctx)
	definitions := newDefinitionTestService(db, nil)
	workItems := newWorkItemTestService(db)
	actor := testworld.Actor{TenantID: platformschema.DemoTenantID, MemberID: platformschema.DemoMemberID}
	owner := definitionActorForAPITest(t, actor)
	space, err := definitions.CreateSpace(ctx, owner, "搜索更新基准空间")
	must(t, err)
	project, err := createDefinedProject(ctx, definitions, owner, configmodel.CreateProjectInput{Name: "搜索索引更新写入计时", SpaceID: space.ID}, configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{
			ID: "bench_item", Key: "bench_item", Name: "测试工作项",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "notes"}, {FieldID: "priority"}},
		}},
		Fields: []configmodel.ProjectField{
			{ID: "notes", Key: "notes", Name: "说明", Kind: "text"},
			{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []crossspacemodel.CandidateFieldOption{{ID: "high", Label: "高"}, {ID: "low", Label: "低"}}},
		},
	})
	must(t, err)

	rec, err := createAPITestRecord(t, workItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bench_item",
		Title:  "接口评审更新基准工作项",
		Values: map[string]json.RawMessage{
			"notes":    json.RawMessage(`"需要留出设计评审和回归验收时间。"`),
			"priority": json.RawMessage(`"high"`),
		},
	}, "")
	must(t, err)

	const warmups, count = 20, 1000
	rev := rec.Revision
	measureUpdate := func(kind string, build func(i int) workitemtx.UpdateRecordTxInput) {
		for i := range warmups {
			in := build(i)
			in.Revision = rev
			updated, err := updateAPITestRecord(t, workItems, ctx, actor, project.ID, rec.ID, in)
			must(t, err)
			rev = updated.Revision
		}
		durations := make([]time.Duration, 0, count)
		batchStart := time.Now()
		for i := range count {
			in := build(i)
			in.Revision = rev
			start := time.Now()
			updated, err := updateAPITestRecord(t, workItems, ctx, actor, project.ID, rec.ID, in)
			durations = append(durations, time.Since(start))
			must(t, err)
			rev = updated.Revision
		}
		elapsed := time.Since(batchStart)
		slices.Sort(durations)
		pct := func(p int) float64 { return float64(durations[(count*p+99)/100-1]) / float64(time.Millisecond) }
		t.Logf("search_update_write_cost kind=%s count=%d warmups=%d total_ms=%.3f p50_ms=%.3f p95_ms=%.3f p99_ms=%.3f",
			kind, count, warmups, float64(elapsed)/float64(time.Millisecond), pct(50), pct(95), pct(99))
	}

	measureUpdate("non_text_toggle", func(i int) workitemtx.UpdateRecordTxInput {
		val := `"high"`
		if i%2 == 0 {
			val = `"low"`
		}
		return workitemtx.UpdateRecordTxInput{Values: map[string]json.RawMessage{"priority": json.RawMessage(val)}}
	})
	measureUpdate("title_change", func(i int) workitemtx.UpdateRecordTxInput {
		title := fmt.Sprintf("接口评审标题更新 %04d", i)
		return workitemtx.UpdateRecordTxInput{Title: &title}
	})
}
