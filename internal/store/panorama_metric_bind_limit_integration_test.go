package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestPanoramaMetricBindLimitOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	trace := &panoramaMetricBindTracer{}
	repo := newDefinitionTestStore(openProjectModelTestDBWithTracer(t, ctx, trace))
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "全景度量参数验收")
	must(t, err)

	const projectCount, typesPerProject = 4, 50
	const rank, mappedRank = "rank", "mapped-rank"
	definition := store.ProjectDefinition{Revision: 1, Fields: []store.ProjectField{{ID: rank, Key: rank, Name: "级别", Kind: "number"}}}
	for i := range typesPerProject {
		id := "ranked-" + strconv.Itoa(i)
		definition.Types = append(definition.Types, store.ProjectWorkItemType{ID: id, Key: id, Name: "有级别的工作项 " + strconv.Itoa(i),
			FieldBindings: []store.ProjectFieldBinding{{FieldID: rank}}})
	}
	release := publishDefinitionFixture(t, repo, owner, space.ID, definition)
	filter := func(fieldID string, minimum int) *store.RecordQueryFilter {
		// One group and 31 comparisons use the supported 32-node budget.
		group := &store.RecordQueryFilter{All: make([]store.RecordQueryFilter, 31)}
		for i := range group.All {
			group.All[i] = store.RecordQueryFilter{FieldID: fieldID, Operator: "gte", Value: json.RawMessage(strconv.Itoa(minimum + i))}
		}
		return group
	}
	viewInput := store.PanoramaViewInput{Name: "200 个筛选来源", SpaceID: space.ID, Visibility: "shared",
		Columns: []store.PanoramaViewColumn{{ID: mappedRank, Name: "归一的级别"}}}
	var matching []string
	for p := range projectCount {
		project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: fmt.Sprintf("过滤来源项目 %d", p),
			SpaceID: space.ID}, release.Revision)
		must(t, err)
		for k, kind := range definition.Types {
			viewInput.Sources = append(viewInput.Sources, store.PanoramaViewSource{ProjectID: project.ID, TypeID: kind.ID, Filter: filter(rank, 0)})
			column := &viewInput.Columns[0]
			column.Mappings = append(column.Mappings, store.PanoramaViewColumnMapping{ProjectID: project.ID, TypeID: kind.ID, FieldID: rank})
			if (p == 0 && k == 0) || (p == projectCount-1 && k == typesPerProject-1) {
				item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: kind.ID, Title: "度量参数验收",
					Values: map[string]json.RawMessage{rank: json.RawMessage(strconv.Itoa(31 + 8*p))}}, "")
				must(t, err)
				matching = append(matching, item.ID)
			}
		}
	}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), viewInput)
	must(t, err)
	query := store.PanoramaMetricQueryInput{Filter: filter(mappedRank, 0)}
	for i := range 8 {
		query.Measures = append(query.Measures, store.PanoramaMetricMeasure{ID: "count-" + strconv.Itoa(i), Operation: "count", Filter: filter(mappedRank, i*5)})
	}
	started := time.Now()
	metric, err := queryPanoramaMetrics(repo, ctx, owner, view.ID, query)
	must(t, err)
	t.Logf("conditional aggregate completed in %s", time.Since(started))
	if len(metric.Buckets) != 1 || metric.Buckets[0].RowCount != 2 {
		t.Fatalf("filtered metrics changed the shared bucket: %+v", metric)
	}
	for i, want := range []string{"2", "1", "1", "1", "1", "1", "0", "0"} {
		id := query.Measures[i].ID
		if count := metric.Buckets[0].Values[id]; count == nil || *count != want {
			t.Fatalf("wrong measure %s in %+v, want %s", id, metric.Buckets[0].Values, want)
		}
	}
	assertBound := func(label string, actual int64) {
		t.Helper()
		if actual == 0 || actual >= 65535 {
			t.Fatalf("%s used %d parameters, want below PostgreSQL's protocol limit", label, actual)
		}
		t.Logf("%s: %d parameters for %d sources", label, actual, len(viewInput.Sources))
	}
	assertBound("conditional aggregate", trace.metric.Load())

	drill := metricsfixture.PanoramaMetricDrilldownInput{Query: metricsQueryInput(query), ViewRevision: metric.ViewRevision, MeasureID: query.Measures[0].ID, Keys: []*string{}, Limit: 1}
	for i := len(matching) - 1; i >= 0; i-- {
		started := time.Now()
		page, err := drilldownPanoramaMetrics(repo, ctx, owner, view.ID, drill)
		must(t, err)
		t.Logf("conditional drilldown page %d completed in %s", len(matching)-i, time.Since(started))
		if len(page.Items) != 1 || page.Items[0].Record.ID != matching[i] || page.Items[0].Contribution != "1" || (page.NextCursor != "") != (i != 0) {
			t.Fatalf("wrong filtered contribution or continuation: %+v", page)
		}
		drill.Cursor = page.NextCursor
	}
	assertBound("conditional drilldown", trace.drilldown.Load())
}

type panoramaMetricBindTracer struct {
	metric, drilldown atomic.Int64
}

func (trace *panoramaMetricBindTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.HasPrefix(data.SQL, "WITH candidates AS NOT MATERIALIZED ("):
		trace.metric.Store(int64(len(data.Args)))
	case strings.HasPrefix(data.SQL, "WITH projected AS NOT MATERIALIZED ("):
		trace.drilldown.Store(int64(len(data.Args)))
	}
	return ctx
}

func (*panoramaMetricBindTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
