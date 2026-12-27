package configengine

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestTemplateImportRewritesDetailMetricChartReferences(t *testing.T) {
	source := projectImportPlanFixture(t)
	source.Fields = append(source.Fields, ProjectField{ID: "score", Key: "score", Name: "交付得分", Kind: "number"})
	source.Types[1].FieldBindings = []ProjectFieldBinding{{FieldID: "score"}}
	constant, sortDimension := "2", 0
	source.Types[0].DetailMetricCharts = []ProjectDetailMetricChart{
		{Key: "outgoing", Name: "交付得分", Source: ProjectDetailMetricSource{Kind: "relation", RelationID: "delivers", Direction: "forward"},
			Query: PanoramaMetricQueryInput{Dimensions: []PanoramaMetricDimension{{Kind: "column", ColumnID: "score"}},
				Filter: &RecordQueryFilter{Any: []RecordQueryFilter{{FieldID: "score", Operator: "gte", Value: json.RawMessage(`2`)}}},
				Measures: []PanoramaMetricMeasure{
					{ID: "total", Operation: "sum", ColumnID: "score", Filter: &RecordQueryFilter{FieldID: "score", Operator: "is_set"}},
					{ID: "adjusted", Operation: "formula", Formula: &PanoramaMetricFormula{Operator: "multiply",
						Left: PanoramaMetricFormulaOperand{MeasureID: "total"}, Right: PanoramaMetricFormulaOperand{Value: &constant}}},
				},
			},
			Display: MetricChartDisplay{Type: "bar", Sort: &MetricChartSort{Dimension: &sortDimension, Direction: "asc"}},
		},
		{Key: "children", Name: "直接子项", Source: ProjectDetailMetricSource{Kind: "hierarchy_children", TypeID: "deliverable"},
			Query:   PanoramaMetricQueryInput{Measures: []PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
			Display: MetricChartDisplay{Type: "indicator"}},
	}
	mustPlan(t, normalizeProjectDefinition(&source))
	mustPlan(t, validateProjectPublication(source))
	anchor := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: "request"}
	peer := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: "deliverable"}
	field := ProjectTemplateImportReference{Kind: projectDefinitionField, ID: "score"}
	relation := ProjectTemplateImportReference{Kind: projectDefinitionRelation, ID: "delivers"}
	renames := []ProjectTemplateImportRename{
		{ProjectTemplateImportReference: peer, TargetKey: "approved-output", TargetName: "获批交付物"},
		{ProjectTemplateImportReference: field, TargetKey: "output-score", TargetName: "材料评分"},
		{ProjectTemplateImportReference: relation, TargetName: "实施交付"},
	}
	_, imported, items, err := planDefinitionImport(source, ProjectDefinition{Revision: 1}, []ProjectTemplateImportReference{anchor}, renames)
	mustPlan(t, err)
	indexed := indexProjectImportPlanItems(items)
	for _, ref := range []ProjectTemplateImportReference{peer, field, relation} {
		if item := indexed[ref]; item.Selected || item.Action != "add" || item.TargetID == ref.ID || !slices.Contains(indexed[anchor].Dependencies, ref) {
			t.Fatalf("missing remapped chart dependency %v: %+v", ref, items)
		}
	}
	kind := indexBy(imported.Types, func(kind ProjectWorkItemType) string { return kind.ID })[indexed[anchor].TargetID]
	if len(kind.DetailMetricCharts) != 2 {
		t.Fatalf("template import lost detail charts: %+v", kind)
	}
	chart, children := kind.DetailMetricCharts[0], kind.DetailMetricCharts[1]
	mappedField := indexed[field].TargetID
	if chart.Key != "outgoing" || chart.Source.RelationID != indexed[relation].TargetID || chart.Source.Direction != "forward" ||
		len(chart.Query.Dimensions) != 1 || chart.Query.Dimensions[0].ColumnID != mappedField || chart.Query.Filter.Any[0].FieldID != mappedField ||
		chart.Query.Measures[0].ColumnID != mappedField || chart.Query.Measures[0].Filter.FieldID != mappedField ||
		chart.Query.Measures[1].Formula.Left.MeasureID != "total" || *chart.Display.Sort.Dimension != 0 ||
		children.Key != "children" || children.Source.TypeID != indexed[peer].TargetID {
		t.Fatalf("unexpected rewired charts: %+v / %+v", chart, children)
	}
	mustPlan(t, validateProjectPublication(imported))
	*chart.Query.Measures[1].Formula.Right.Value = "9"
	*chart.Display.Sort.Dimension = 1
	if original := source.Types[0].DetailMetricCharts[0]; len(original.Query.Dimensions) != 1 || original.Query.Dimensions[0].ColumnID != "score" ||
		*original.Query.Measures[1].Formula.Right.Value != "2" || *original.Display.Sort.Dimension != 0 {
		t.Fatalf("template copy modified source chart definitions: %+v", original)
	}
}
