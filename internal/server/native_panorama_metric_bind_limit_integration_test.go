package server_test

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

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaMetricBindLimitOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	trace := &panoramaMetricBindTracer{}
	repo := projectfixture.New(pgfixture.OpenWithTracer(t, ctx, trace))
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "全景度量参数验收")
	must(t, err)

	const projectCount, typesPerProject = 4, 50
	const rank, mappedRank = "rank", "mapped-rank"
	definition := configmodel.ProjectDefinition{Revision: 1, Fields: []configmodel.ProjectField{{ID: rank, Key: rank, Name: "级别", Kind: "number"}}}
	for i := range typesPerProject {
		id := "ranked-" + strconv.Itoa(i)
		definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: id, Key: id, Name: "有级别的工作项 " + strconv.Itoa(i),
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: rank}}})
	}
	release := publishViewFixtureTemplate(t, repo, owner, space.ID, definition)
	filter := func(fieldID string, minimum int) *viewsmodel.RecordQueryFilter {
		// One group and its conditions use the whole node budget.
		group := &viewsmodel.RecordQueryFilter{All: make([]viewsmodel.RecordQueryFilter, viewsmodel.MaxRecordFilterNodes-1)}
		for i := range group.All {
			if i > 30 {
				group.All[i] = viewsmodel.RecordQueryFilter{FieldID: fieldID, Operator: "is_set"}
				continue
			}
			group.All[i] = viewsmodel.RecordQueryFilter{FieldID: fieldID, Operator: "gte", Value: json.RawMessage(strconv.Itoa(minimum + i))}
		}
		return group
	}
	viewInput := viewsmodel.PanoramaViewInput{Name: "200 个筛选来源", SpaceID: space.ID, Visibility: "shared",
		Columns: []viewsmodel.PanoramaViewColumn{{ID: mappedRank, Name: "归一的级别"}}}
	var matching []string
	for p := range projectCount {
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: fmt.Sprintf("过滤来源项目 %d", p),
			SpaceID: space.ID}, release)
		must(t, err)
		for k, kind := range definition.Types {
			viewInput.Sources = append(viewInput.Sources, viewsmodel.PanoramaViewSource{ProjectID: project.ID, TypeID: kind.ID, Filter: filter(rank, 0)})
			column := &viewInput.Columns[0]
			column.Mappings = append(column.Mappings, viewsmodel.PanoramaViewColumnMapping{ProjectID: project.ID, TypeID: kind.ID, FieldID: rank})
			if (p == 0 && k == 0) || (p == projectCount-1 && k == typesPerProject-1) {
				item, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind.ID, Title: "度量参数验收",
					Values: map[string]json.RawMessage{rank: json.RawMessage(strconv.Itoa(31 + 8*p))}}, "")
				must(t, err)
				matching = append(matching, item.ID)
			}
		}
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), viewInput)
	must(t, err)
	query := viewsmodel.PanoramaMetricQueryInput{Filter: filter(mappedRank, 0)}
	for i := range 8 {
		query.Measures = append(query.Measures, viewsmodel.PanoramaMetricMeasure{ID: "count-" + strconv.Itoa(i), Operation: "count", Filter: filter(mappedRank, i*5)})
	}
	started := time.Now()
	metric, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, owner), view.ID, query)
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
		page, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, owner), view.ID, drill)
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
