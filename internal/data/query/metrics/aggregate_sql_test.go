package metrics

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestRecordDimensionSetsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := seedFlowWorld(t, db, "dimensions")
	id := world.seedRecordWithSpans(t, world.projectA, "task", time.Now(), nil, nil, nil)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(statement string, values ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, statement, append([]any{world.tenantID, world.projectA}, values...)...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO field_defs (tenant_id,project_id,type_id,id,key,name,kind)
		SELECT $1,$2,'task',id,id,id,kind FROM (VALUES ('a','tags'),('b','tags'),('user-field','member'),('choices','multi_select')) f(id,kind)`)
	exec(`INSERT INTO field_options (tenant_id,project_id,type_id,field_id,id,label) VALUES ($1,$2,'task','choices','known','Current')`)
	exec(`UPDATE project_record_flows SET snapshot='{"statuses":[{"id":"todo","category":"in_progress"}]}'
		WHERE (tenant_id,project_id,type_id,config_revision)=($1,$2,'task',1)`)
	exec(`INSERT INTO project_config_revisions (tenant_id,project_id,revision,snapshot,definition) VALUES ($1,$2,2,'{}','{}')`)
	exec(`INSERT INTO project_record_flows (tenant_id,project_id,type_id,config_revision,flow_key,snapshot)
		VALUES ($1,$2,'task',2,'','{"statuses":[{"id":"todo","category":"done"}]}')`)
	exec(`UPDATE projects SET current_config_revision=2 WHERE (tenant_id,id)=($1,$2)`)
	planFor := func(dims ...metricsquery.PanoramaMetricDimension) metricPlan {
		t.Helper()
		plan, err := prepareMetricBoardChartPlan(ctx, tx, queryCaller{Caller: world.member}, metricBoardRow{ProjectID: world.projectA},
			MetricBoardChartSource{Kind: metricBoardSourceProject, ProjectID: world.projectA}, nil, true,
			metricsquery.PanoramaMetricQueryInput{Dimensions: dims, Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "items", Operation: "count"}}}, true)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	set := func(values map[string]any) {
		t.Helper()
		raw, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE records SET attributes=$4::jsonb WHERE (tenant_id,project_id,id)=($1,$2,$3)`, id, string(raw))
	}
	caller := queryCaller{Caller: world.member}
	plan := planFor(metricsquery.PanoramaMetricDimension{Kind: "property", Property: "status"},
		metricsquery.PanoramaMetricDimension{Kind: "property", Property: "statusCategory"},
		metricsquery.PanoramaMetricDimension{Kind: "column", ColumnID: "user-field"},
		metricsquery.PanoramaMetricDimension{Kind: "column", ColumnID: "choices"})
	for _, tc := range []struct {
		member  string
		options []string
		want    string
	}{
		{world.outsider.Subject.MemberID(), []string{"unknown"}, `["todo","in_progress",null,null]`},
		{world.member.Subject.MemberID(), []string{"unknown", "known", "known"}, `["todo","in_progress","dimensions-member","Current"]`},
	} {
		set(map[string]any{"user-field": tc.member, "choices": tc.options})
		result, err := queryPreparedMetrics(ctx, tx, caller, int64(1), plan)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Buckets) != 1 || result.Buckets[0].RowCount != 1 {
			t.Fatalf("unexpected buckets: %v", result.Buckets)
		}
		keys, err := json.Marshal(result.Buckets[0].Keys)
		if err != nil || string(keys) != tc.want {
			t.Fatalf("keys %s, want %s, err=%v", keys, tc.want, err)
		}
	}
	exec(`UPDATE project_record_flows SET snapshot='{"statuses":[]}'
		WHERE (tenant_id,project_id,type_id,config_revision)=($1,$2,'task',1)`)
	withoutPin, err := queryPreparedMetrics(ctx, tx, caller, int64(1), plan)
	if err != nil || len(withoutPin.Buckets) != 1 || withoutPin.Buckets[0].Keys[0] != nil || withoutPin.Buckets[0].Keys[1] != nil {
		t.Fatalf("status missing from the pinned workflow was not concealed: %v, %v", withoutPin.Buckets, err)
	}

	plan = planFor(metricsquery.PanoramaMetricDimension{Kind: "column", ColumnID: "a"}, metricsquery.PanoramaMetricDimension{Kind: "column", ColumnID: "b"})
	labels := func(n int) []string {
		var items []string
		for i := range n {
			items = append(items, strconv.Itoa(i))
		}
		return items
	}
	for _, search := range []string{"", "Item"} {
		plan.input.Search = search
		set(map[string]any{"a": append(labels(10), "1"), "b": labels(20)})
		result, err := queryPreparedMetrics(ctx, tx, caller, int64(1), plan)
		if err != nil || len(result.Buckets) != 200 {
			t.Fatalf("200 distinct tuples: %d, %v", len(result.Buckets), err)
		}
		for _, bucket := range result.Buckets {
			if bucket.RowCount != 1 {
				t.Fatal("duplicate element multiplied a bucket")
			}
		}
		set(map[string]any{"a": labels(11), "b": labels(20)})
		if _, err := queryPreparedMetrics(ctx, tx, caller, int64(1), plan); !errs.HasCode(err, "panorama_metric_bucket_limit") {
			t.Fatalf("220 distinct tuples: %v", err)
		}
	}
}
