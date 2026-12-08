package store_test

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestMetricChartPivotFromSQLKeepsSparseGroupsAndDrilldown(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "指标透视验证")
	must(t, err)
	const typeID = "delivery"
	var fields []store.ProjectField
	var bindings []store.ProjectFieldBinding
	for _, field := range []struct{ id, kind string }{{"team", "text"}, {"phase", "text"}, {"cost", "number"}} {
		fields = append(fields, store.ProjectField{ID: field.id, Key: field.id, Name: field.id, Kind: field.kind})
		bindings = append(bindings, store.ProjectFieldBinding{FieldID: field.id})
	}
	version := publishDefinitionFixture(t, repo, owner, space.ID, store.ProjectDefinition{
		Types:  []store.ProjectWorkItemType{{ID: typeID, Key: typeID, Name: "交付", FieldBindings: bindings}},
		Fields: fields,
	})
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "指标透视数据", SpaceID: space.ID,
	}, version.Revision)
	must(t, err)
	add := func(title, team, phase, cost string) store.Record {
		t.Helper()
		values := map[string]json.RawMessage{"team": json.RawMessage(team)}
		if phase != "" {
			values["phase"] = json.RawMessage(phase)
		}
		if cost != "" {
			values["cost"] = json.RawMessage(cost)
		}
		item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: typeID, Title: title, Values: values}, "")
		must(t, err)
		return item
	}
	add("重复分组甲", `"alpha"`, `"known"`, "2")
	add("重复分组乙", `"alpha"`, `"known"`, "7")
	missingKey := add("空值分组", `"alpha"`, "", "5")
	add("字符串分组", `"beta"`, `"null"`, "")
	var columns []store.PanoramaViewColumn
	for _, field := range fields {
		columns = append(columns, store.PanoramaViewColumn{ID: field.ID, Name: field.Name,
			Mappings: []store.PanoramaViewColumnMapping{{ProjectID: project.ID, TypeID: typeID, FieldID: field.ID}}})
	}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), store.PanoramaViewInput{
		Name: "项目透视", SpaceID: space.ID, Visibility: "private", Columns: columns,
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: typeID}},
	})
	must(t, err)
	query := store.PanoramaMetricQueryInput{
		Dimensions: []store.PanoramaMetricDimension{{Kind: "column", ColumnID: "team"}, {Kind: "column", ColumnID: "phase"}},
		Measures: []store.PanoramaMetricMeasure{
			{ID: "count", Operation: "count"}, {ID: "cost", Operation: "sum", ColumnID: "cost"},
		},
	}
	chart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(owner), view.ID, store.MetricChartInput{
		Name: "交付两维透视", Query: query,
		Display: store.MetricChartDisplay{Type: "pivot", MeasureIDs: []string{"count"}, TopN: 1,
			Sort:  &store.MetricChartSort{MeasureID: "count", Direction: "desc"},
			Pivot: &store.MetricChartPivot{RowDimensions: []int{0}, ColumnDimensions: []int{1}}},
	})
	must(t, err)
	flat, err := queryPanoramaMetrics(repo, ctx, owner, view.ID, query)
	must(t, err)
	result, err := queryPanoramaMetricChart(repo, ctx, owner, view.ID, chart.ID)
	must(t, err)
	pivot := result.Pivot
	if flat.Pivot != nil || !reflect.DeepEqual(result.Buckets, flat.Buckets) || result.ChartRevision != chart.Revision ||
		pivot == nil || len(pivot.Rows) != 2 || len(pivot.Columns) != 3 || len(pivot.Cells) != 3 {
		t.Fatalf("saved chart did not preserve the sparse SQL result: %+v, pivot=%+v", result, pivot)
	}
	remaining := map[string]int64{`["alpha","known"]`: 2, `["alpha",null]`: 1, `["beta","null"]`: 1}
	var nilKeys []*string
	for _, cell := range pivot.Cells {
		keys := []*string{pivot.Rows[cell.Row][0], pivot.Columns[cell.Column][0]}
		raw, err := json.Marshal(keys)
		must(t, err)
		key := string(raw)
		want, exists := remaining[key]
		value := cell.Values["count"]
		if !exists || cell.RowCount != want || len(cell.Values) != 1 || value == nil || *value != strconv.FormatInt(want, 10) {
			t.Fatalf("unexpected pivot cell %s: %+v", key, cell)
		}
		delete(remaining, key)
		if keys[1] == nil {
			nilKeys = keys
		}
	}
	if len(remaining) != 0 || nilKeys == nil {
		t.Fatalf("pivot missed typed groups: %v", remaining)
	}
	drilldown, err := drilldownPanoramaMetricChart(repo, ctx, owner, view.ID, chart.ID, metricsfixture.PanoramaMetricDrilldownInput{
		Keys: nilKeys, MeasureID: "count", ViewRevision: result.ViewRevision, ChartRevision: result.ChartRevision,
	})
	must(t, err)
	if len(drilldown.Items) != 1 || drilldown.Items[0].Record.ID != missingKey.ID {
		t.Fatalf("null pivot tuple did not drill down to its original bucket: %+v", drilldown)
	}
}
