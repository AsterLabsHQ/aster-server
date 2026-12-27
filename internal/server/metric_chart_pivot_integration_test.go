package server_test

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMetricChartPivotFromSQLKeepsSparseGroupsAndDrilldown(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	must(t, schema.SeedDemo(ctx, db))
	definitions := newDefinitionTestService(db, newIdentityTestService(db))
	workItems := newWorkItemTestService(db)
	views := newViewsTestService(db)
	metrics := metricsfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	definitionOwner := definitionActorForAPITest(t, owner)
	workItemOwner := workItemActorForAPITest(t, owner)
	viewsOwner := viewsActorForAPITest(t, owner)
	caller := metricsfixture.MemberSubjectCaller(viewsOwner.Subject)
	space, err := definitions.CreateSpace(ctx, definitionOwner, "指标透视验证")
	must(t, err)
	const typeID = "delivery"
	var fields []configmodel.ProjectField
	var bindings []configmodel.ProjectFieldBinding
	for _, field := range []struct{ id, kind string }{{"team", "text"}, {"phase", "text"}, {"cost", "number"}} {
		fields = append(fields, configmodel.ProjectField{ID: field.id, Key: field.id, Name: field.id, Kind: field.kind})
		bindings = append(bindings, configmodel.ProjectFieldBinding{FieldID: field.id})
	}
	definition := configmodel.ProjectDefinition{
		Types:  []configmodel.ProjectWorkItemType{{ID: typeID, Key: typeID, Name: "交付", FieldBindings: bindings}},
		Fields: fields,
	}
	project, err := createDefinedProject(ctx, definitions, definitionOwner, configmodel.CreateProjectInput{
		Name: "指标透视数据", SpaceID: space.ID,
	}, definition)
	must(t, err)
	add := func(title, team, phase, cost string) workitemmodel.Record {
		t.Helper()
		values := map[string]json.RawMessage{"team": json.RawMessage(team)}
		if phase != "" {
			values["phase"] = json.RawMessage(phase)
		}
		if cost != "" {
			values["cost"] = json.RawMessage(cost)
		}
		item, err := workItems.CreateWorkItem(ctx, workItemOwner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title, Values: values}, "")
		must(t, err)
		return item
	}
	add("重复分组甲", `"alpha"`, `"known"`, "2")
	add("重复分组乙", `"alpha"`, `"known"`, "7")
	missingKey := add("空值分组", `"alpha"`, "", "5")
	add("字符串分组", `"beta"`, `"null"`, "")
	var columns []viewsmodel.PanoramaViewColumn
	for _, field := range fields {
		columns = append(columns, viewsmodel.PanoramaViewColumn{ID: field.ID, Name: field.Name,
			Mappings: []viewsmodel.PanoramaViewColumnMapping{{ProjectID: project.ID, TypeID: typeID, FieldID: field.ID}}})
	}
	view, err := views.CreatePanoramaView(ctx, viewsOwner, viewsmodel.PanoramaViewInput{
		Name: "项目透视", SpaceID: space.ID, Visibility: "private", Columns: columns,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: typeID}},
	})
	must(t, err)
	query := viewsmodel.PanoramaMetricQueryInput{
		Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "team"}, {Kind: "column", ColumnID: "phase"}},
		Measures: []viewsmodel.PanoramaMetricMeasure{
			{ID: "count", Operation: "count"}, {ID: "cost", Operation: "sum", ColumnID: "cost"},
		},
	}
	chart, err := views.CreatePanoramaMetricChart(ctx, viewsOwner, view.ID, viewsmodel.MetricChartInput{
		Name: "交付两维透视", Query: query,
		Display: viewsmodel.MetricChartDisplay{Type: "pivot", MeasureIDs: []string{"count"}, TopN: 1,
			Sort:  &viewsmodel.MetricChartSort{MeasureID: "count", Direction: "desc"},
			Pivot: &viewsmodel.MetricChartPivot{RowDimensions: []int{0}, ColumnDimensions: []int{1}}},
	})
	must(t, err)
	flat, err := metrics.QueryPanoramaMetrics(ctx, caller, view.ID, query)
	must(t, err)
	result, err := metrics.QueryPanoramaMetricChart(ctx, caller, view.ID, chart.ID)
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
	drilldown, err := metrics.DrilldownPanoramaMetricChart(ctx, caller, view.ID, chart.ID, metricsfixture.PanoramaMetricDrilldownInput{
		Keys: nilKeys, MeasureID: "count", ViewRevision: result.ViewRevision, ChartRevision: result.ChartRevision,
	})
	must(t, err)
	if len(drilldown.Items) != 1 || drilldown.Items[0].Record.ID != missingKey.ID {
		t.Fatalf("null pivot tuple did not drill down to its original bucket: %+v", drilldown)
	}
}
