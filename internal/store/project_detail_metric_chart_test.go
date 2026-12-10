package store

import (
	"errors"
	"testing"

	"ones.local/backend/internal/definitionkit/configengine"
)

func TestProjectDetailMetricChartDefinition(t *testing.T) {
	const anchorID, childID, fieldID = "parent", "task", "effort"
	anchor := ProjectWorkItemType{ID: anchorID, WorkflowIDs: []string{"parent-flow"}}
	definition := ProjectDefinition{
		Types:     []ProjectWorkItemType{anchor, {ID: childID, IsTask: true, FieldBindings: []ProjectFieldBinding{{FieldID: fieldID}}}},
		Fields:    []ProjectField{{ID: fieldID, Kind: "number"}},
		Relations: []Relation{{ID: "children", SourceTypeID: anchorID, TargetTypeID: childID, Hierarchy: true}},
		Workflows: []ProjectWorkflow{{ID: "parent-flow", NodeFlow: &ProjectNodeFlow{Nodes: []ProjectWorkflowNode{
			{ID: "review", Completion: "all"}, {ID: "automatic", Completion: automaticNodeCompletion},
		}}}},
	}
	base := ProjectDetailMetricChart{
		Key: "child-effort", Name: " 子任务投入 ",
		Source: ProjectDetailMetricSource{Kind: projectDetailMetricHierarchyChildren, TypeID: childID},
		Query: PanoramaMetricQueryInput{Object: "work_item", Measures: []PanoramaMetricMeasure{
			{ID: "effort-total", Operation: "sum", ColumnID: fieldID},
		}},
		Display: MetricChartDisplay{Type: "table"},
	}
	charts, err := configengine.NormalizeProjectDetailMetricCharts([]ProjectDetailMetricChart{base})
	if err != nil {
		t.Fatal(err)
	}
	if charts[0].Name != "子任务投入" || charts[0].Query.Object != "" || len(charts[0].Display.MeasureIDs) != 1 {
		t.Fatalf("detail metric chart is not canonical: %+v", charts[0])
	}
	assertCode := func(t *testing.T, err error, want string) {
		t.Helper()
		if want == "" && err == nil {
			return
		}
		var domain *Error
		if !errors.As(err, &domain) || domain.Code != want {
			t.Fatalf("expected %q, got %v", want, err)
		}
	}
	for _, fixture := range []struct {
		name   string
		source ProjectDetailMetricSource
		code   string
	}{
		{"explicit child type", base.Source, ""},
		{"implicit field binding rejected", ProjectDetailMetricSource{Kind: projectDetailMetricHierarchyChildren}, "invalid_project_detail_metric_field"},
		{"unknown child type", ProjectDetailMetricSource{Kind: projectDetailMetricHierarchyChildren, TypeID: "unknown"}, "invalid_project_detail_metric_source"},
		{"relation to source type", ProjectDetailMetricSource{Kind: projectDetailMetricRelation, RelationID: "children", Direction: "forward"}, ""},
		{"relation direction mismatch", ProjectDetailMetricSource{Kind: projectDetailMetricRelation, RelationID: "children", Direction: "reverse"}, "invalid_project_detail_metric_source"},
		{"bound manual node", ProjectDetailMetricSource{Kind: projectDetailMetricNodeSubtasks, WorkflowID: "parent-flow", NodeID: "review", TypeID: childID}, ""},
		{"automatic node", ProjectDetailMetricSource{Kind: projectDetailMetricNodeSubtasks, WorkflowID: "parent-flow", NodeID: "automatic", TypeID: childID}, "invalid_project_detail_metric_source"},
		{"nontask filter", ProjectDetailMetricSource{Kind: projectDetailMetricNodeSubtasks, WorkflowID: "parent-flow", NodeID: "review", TypeID: anchorID}, "invalid_project_detail_metric_source"},
		{"unbound measure", ProjectDetailMetricSource{Kind: projectDetailMetricHierarchyChildren, TypeID: anchorID}, "invalid_project_detail_metric_field"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			chart := charts[0]
			chart.Source = fixture.source
			assertCode(t, configengine.ValidatePublishedProjectDetailMetricChart(definition, anchor, chart), fixture.code)
		})
	}
	_, err = configengine.NormalizeProjectDetailMetricCharts([]ProjectDetailMetricChart{base, base})
	assertCode(t, err, "invalid_project_detail_metric_chart")
	base.Query = PanoramaMetricQueryInput{Object: "subtask", Measures: []PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}
	_, err = configengine.NormalizeProjectDetailMetricCharts([]ProjectDetailMetricChart{base})
	assertCode(t, err, "invalid_project_detail_metric_chart")
	base.Query.Object = ""
	base.Source = ProjectDetailMetricSource{Kind: projectDetailMetricHierarchyChildren}
	definition.Relations = nil
	assertCode(t, configengine.ValidatePublishedProjectDetailMetricChart(definition, anchor, base), "")
}
